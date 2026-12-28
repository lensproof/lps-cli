#!/usr/bin/env bash
# Model-check the lps-cli TLA+ state-machine models with TLC.
#
# Usage:
#   scripts/formal-verify.sh                 # check every model and every mutant
#   scripts/formal-verify.sh SigningKey   # check one model directory (name under models/)
#   scripts/formal-verify.sh --list          # list models and mutants
#   scripts/formal-verify.sh --drift [MODEL...]   # only the STALE check: no Java, no TLC
#   scripts/formal-verify.sh --sync MODEL...      # record the covered-code digest, after you
#                                                  # confirm the model describes the code
#   scripts/formal-verify.sh --run SPEC.tla CFG   # one scratch check, e.g. <Model>Scratch.tla
#                                                  # (EXTENDS <Model>); the default run skips it
#   FORMAL_WORKERS=1 scripts/formal-verify.sh ...  # one worker: slower, but TLC's trace is the shortest
#
# Layout (docs/formal-verification/models/<Model>/):
#   <Model>.tla                  the specification
#   <Model>.cfg                  the faithful configuration: TLC must find NO violation
#   <Model>.fix-<name>.cfg       a proposed fix for an open finding: must also pass
#   <Model>.env-<name>.cfg       the shipping code under environment assumptions that
#                                conflict with <Model>.cfg's: must also pass
#   <Model>.mutant-<bug>.cfg     re-introduces a past or plausible bug: TLC MUST report a
#                                violation (proves the property has teeth)
#   <Model>.finding-<name>.cfg   an open finding against shipping code: TLC reports a
#                                violation until the code (and model) are fixed; then
#                                fold its property and environment into <Model>.cfg (or an
#                                env- file when they conflict), keep the old code as a
#                                mutant, and delete this file
#
# Output: PASS / FAIL for configs that must hold, CAUGHT / MISSED for mutants, and
# FINDING (or MISSED) for open findings, and STALE when the covered files no longer match the
# covered-code digest in models/<Model>/coverage.txt (the file list, then a sha256: line). Exit 1 on FAIL or MISSED, 3 when the only problem
# is a STALE model.
# The TLC jar is downloaded once to $LENS_TLA_CACHE (default ~/.cache/lens-formal, shared with
# the other Lens repos) and
# verified against a pinned SHA-256 before use. Requires Java 11+ ($JAVA, PATH, or Homebrew
# openjdk) and runs under macOS's bash 3.2.
set -euo pipefail

TLA_VERSION="1.8.0"
TLA_SHA256="e1f11b75c4b5bc4478ba0ac5cb6ae28e40a01b0016bc33e0aa97da22dfdbcd7f"
TLA_URL="https://github.com/tlaplus/tlaplus/releases/download/v${TLA_VERSION}/tla2tools.jar"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MODELS_DIR="$ROOT/docs/formal-verification/models"
CACHE_DIR="${LENS_TLA_CACHE:-$HOME/.cache/lens-formal}"
JAR="$CACHE_DIR/tla2tools-${TLA_VERSION}.jar"

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
  else shasum -a 256 "$1" | awk '{print $1}'; fi
}

sha256_stdin() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum | awk '{print $1}'
  else shasum -a 256 | awk '{print $1}'; fi
}

# macOS ships a /usr/bin/java stub that exits non-zero without a JDK, so probe by running it.
find_java() {
  local j
  for j in "${JAVA:-}" java /opt/homebrew/opt/openjdk*/bin/java /usr/local/opt/openjdk*/bin/java; do
    [[ -n "$j" ]] && "$j" -version >/dev/null 2>&1 && { echo "$j"; return 0; }
  done
  return 1
}

ensure_jar() {
  JAVA_BIN="$(find_java)" || { echo "error: no working Java 11+ (set JAVA, or brew install openjdk)" >&2; exit 1; }
  if [[ -f "$JAR" && "$(sha256_of "$JAR")" == "$TLA_SHA256" ]]; then return; fi
  mkdir -p "$CACHE_DIR"
  echo "Downloading tla2tools ${TLA_VERSION} ..." >&2
  curl -fsSL -o "$JAR.tmp" "$TLA_URL"
  if [[ "$(sha256_of "$JAR.tmp")" != "$TLA_SHA256" ]]; then
    rm -f "$JAR.tmp"
    echo "error: tla2tools.jar checksum mismatch; refusing to run it" >&2
    exit 1
  fi
  mv "$JAR.tmp" "$JAR"
}

list_models() {
  find "$MODELS_DIR" -mindepth 1 -maxdepth 1 -type d -exec basename {} \; | sort
}

# run_tlc <model-dir> <cfg> [spec.tla] -> prints log path; returns TLC exit code
run_tlc() {
  local dir="$1" cfg="$2" spec="${3:-$(basename "$1").tla}"
  local work log
  work="$(mktemp -d "${TMPDIR:-/tmp}/lps-tlc.XXXXXX")"
  log="$work/tlc.log"
  set +e
  (cd "$dir" && "$JAVA_BIN" -XX:+UseParallelGC -cp "$JAR" tlc2.TLC \
      -workers "${FORMAL_WORKERS:-auto}" -cleanup -noGenerateSpecTE -metadir "$work/states" \
      -config "$cfg" "$spec" >"$log" 2>&1)
  local rc=$?
  set -e
  # Only the log is read after a run. The state files can reach hundreds of megabytes each.
  rm -rf "$work/states"
  echo "$log"
  return $rc
}

summary_line() {
  # distinct states + first violation line, if any
  local log="$1" states violation
  states="$(grep -Eo '[0-9,]+ distinct states found' "$log" | tail -1 || true)"
  violation="$(grep -E '^Error: (Invariant|Temporal|Action|Deadlock|The behavior)|is violated|was violated|Deadlock reached' "$log" | head -1 || true)"
  printf '%s%s' "${states:-no state count}" "${violation:+ | $violation}"
}

coverage_of() {
  local f="$MODELS_DIR/$1/coverage.txt"
  [[ -f "$f" ]] && echo "$f" || true
}

covered_files() {
  { grep -vE '^[[:space:]]*(#|$)|^sha256:' "$1" || true; } | awk '{print $1}'
}

recorded_digest() {
  sed -n 's/^sha256:\([0-9a-f]\{64\}\)[[:space:]]*$/\1/p' "$1" | head -1
}

file_hash() {
  if [[ -f "$ROOT/$1" ]]; then sha256_of "$ROOT/$1"; else echo missing; fi
}

confirming_commit() {
  git -C "$ROOT" log -1 --format=%h -S"$2" -- "$1" 2>/dev/null || true
}

current_digest() {
  local f
  covered_files "$1" | while IFS= read -r f; do printf '%s  %s\n' "$(file_hash "$f")" "$f"; done | sha256_stdin
}

drift_note() {
  local m="$1" skill rel covered recorded confirm f old commits
  local changed=()
  skill="$(coverage_of "$m")"
  if [[ -z "$skill" ]]; then
    stale=$((stale+1))
    echo "STALE   $m: docs/formal-verification/models/$m/coverage.txt is missing."
    return 0
  fi
  rel="${skill#"$ROOT"/}"
  covered="$(covered_files "$skill")"
  recorded="$(recorded_digest "$skill")"
  [[ -n "$covered" && -n "$recorded" && "$recorded" == "$(current_digest "$skill")" ]] && return 0
  stale=$((stale+1))
  if [[ -z "$covered" ]]; then
    echo "STALE   $m: $rel lists no covered files."
  elif [[ -z "$recorded" ]]; then
    echo "STALE   $m: $rel records no covered-code digest."
  else
    confirm="$(confirming_commit "$rel" "$recorded")"
    if [[ -n "$confirm" ]]; then
      while IFS= read -r f; do
        if git -C "$ROOT" cat-file -e "$confirm:$f" 2>/dev/null; then
          old="$(git -C "$ROOT" show "$confirm:$f" | sha256_stdin)"
        else
          old=missing
        fi
        [[ "$old" == "$(file_hash "$f")" ]] || changed+=("$f")
      done < <(covered_files "$skill")
      if [[ ${#changed[@]} -gt 0 ]]; then
        commits="$(git -C "$ROOT" log --oneline "$confirm..HEAD" -- "${changed[@]}" 2>/dev/null | wc -l | tr -d ' ')"
        echo "STALE   $m: covered code changed since $confirm, where the model was last confirmed"
        echo "        ($commits commit(s) since then, plus any uncommitted edits). Changed: ${changed[*]}"
      else
        echo "STALE   $m: the covered file list in $rel changed since $confirm."
      fi
    else
      echo "STALE   $m: the covered files do not match the digest in $rel, which is not committed yet."
    fi
  fi
  echo "        Do not trust a PASS below until the model describes that code. Check the model in"
  echo "        docs/formal-verification/models/$m/, update it if the behavior changed, then run"
  echo "        scripts/formal-verify.sh --sync $m"
}

sync_digest() {
  local m="$1" skill old new tmp
  skill="$(coverage_of "$m")"
  [[ -n "$skill" ]] || { echo "error: docs/formal-verification/models/$m/coverage.txt is missing" >&2; exit 2; }
  old="$(recorded_digest "$skill")"
  [[ -n "$old" ]] || { echo "error: ${skill#"$ROOT"/} has no sha256: digest line" >&2; exit 2; }
  [[ -n "$(covered_files "$skill")" ]] || { echo "error: ${skill#"$ROOT"/} lists no covered files" >&2; exit 2; }
  new="$(current_digest "$skill")"
  tmp="$(mktemp)"
  sed "s/^sha256:$old/sha256:$new/" "$skill" > "$tmp"
  cat "$tmp" > "$skill"
  rm -f "$tmp"
  echo "synced  $m: sha256:${old:0:12} -> sha256:${new:0:12}"
}

model_args() {
  if [[ $# -gt 0 ]]; then printf '%s\n' "$@"; else list_models; fi
}

main() {
  if [[ "${1:-}" == "--list" ]]; then
    for m in $(list_models); do
      echo "$m"
      for c in "$MODELS_DIR/$m/$m".*.cfg; do [[ -e "$c" ]] && echo "  $(basename "$c")"; done
    done
    exit 0
  fi

  if [[ "${1:-}" == "--drift" ]]; then
    shift
    stale=0
    local m
    while IFS= read -r m; do drift_note "$m"; done < <(model_args "$@")
    if [[ $stale -gt 0 ]]; then exit 3; fi
    echo "formal-verify: no model is STALE"
    exit 0
  fi

  if [[ "${1:-}" == "--sync" ]]; then
    shift
    [[ $# -gt 0 ]] || { echo "usage: $0 --sync MODEL..." >&2; exit 2; }
    local m
    for m in "$@"; do sync_digest "$m"; done
    exit 0
  fi

  if [[ "${1:-}" == "--run" ]]; then
    [[ $# -eq 3 ]] || { echo "usage: $0 --run SPEC.tla CFG" >&2; exit 2; }
    ensure_jar
    local spec_dir log rc
    spec_dir="$(cd "$(dirname "$2")" && pwd)"
    if log="$(run_tlc "$spec_dir" "$(cd "$(dirname "$3")" && pwd)/$(basename "$3")" "$(basename "$2")")"; then rc=0; else rc=$?; fi
    # A config or parse error also exits non-zero. Call it VIOLATED only when TLC says so, so a
    # broken scratch configuration never passes for a vacuity check.
    local verdict="PASS   "
    if [[ $rc -ne 0 ]]; then
      if grep -qE 'is violated|was violated|Deadlock reached' "$log"; then
        verdict="VIOLATED"
      else
        verdict="ERROR   "
      fi
    fi
    echo "$verdict $(basename "$3") ($(summary_line "$log"))"
    [[ "$verdict" == ERROR* ]] && { grep -m1 -A1 '^Error:' "$log" | sed 's/^/        /' || true; }
    echo "        full TLC output: $log"
    exit $rc
  fi

  ensure_jar
  local models
  if [[ $# -gt 0 ]]; then
    models=("$@")
  else
    models=()
    while IFS= read -r m; do models+=("$m"); done < <(list_models)
  fi

  local failures=0
  stale=0
  for m in "${models[@]}"; do
    local dir="$MODELS_DIR/$m"
    [[ -f "$dir/$m.tla" && -f "$dir/$m.cfg" ]] || { echo "FAIL    $m: missing $m.tla or $m.cfg"; failures=$((failures+1)); continue; }

    drift_note "$m"
    local cfg label log rc
    for cfg in "$dir/$m.cfg" "$dir/$m".*.cfg; do
      [[ -e "$cfg" ]] || continue
      label="$m"
      [[ "$cfg" != "$dir/$m.cfg" ]] && label="$m/$(basename "$cfg" .cfg | sed "s/^$m\.//")"
      if log="$(run_tlc "$dir" "$cfg")"; then rc=0; else rc=$?; fi
      case "$(basename "$cfg")" in
        *.mutant-*|*.finding-*)
          if [[ $rc -ne 0 ]] && grep -qE 'is violated|was violated|Deadlock reached' "$log"; then
            case "$cfg" in
              *.finding-*) echo "FINDING $label ($(summary_line "$log"))" ;;
              *)           echo "CAUGHT  $label ($(summary_line "$log"))" ;;
            esac
          else
            echo "MISSED  $label: expected a violation, TLC found none (exit $rc)"
            echo "        full TLC output: $log"
            failures=$((failures+1))
          fi
          ;;
        *)
          if [[ $rc -eq 0 ]]; then
            echo "PASS    $label ($(summary_line "$log"))"
          else
            echo "FAIL    $label ($(summary_line "$log"))"
            echo "        full TLC output: $log"
            sed -n '/^Error:/,/^[0-9,]* states generated/p' "$log" | head -400 | sed 's/^/        /' || true
            failures=$((failures+1))
          fi
          ;;
      esac
    done
  done

  if [[ $failures -gt 0 ]]; then echo "formal-verify: $failures problem(s)"; exit 1; fi
  if [[ $stale -gt 0 ]]; then
    echo "formal-verify: $stale STALE model(s). Their PASS lines describe the code the model was last"
    echo "confirmed against, not the changed code. Bring each model in line (see its skill), then trust the result."
    exit 3
  fi
  echo "formal-verify: all models pass, all mutants are caught, open findings reproduce"
}

main "$@"
