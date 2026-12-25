#!/usr/bin/env bash
# The one verification gate. CI and local runs both call this, so they cannot drift.
# Set LPS_BACKEND_FORMATS to the server's format registry to run the drift test, and
# LPS_BACKEND_SEALING to a folder holding its seal.mjs and sealed-records.mjs to run the
# sealing drift tests, and LPS_REQUIRE_DRIFT=1 to fail (not skip) when either is missing.
set -euo pipefail
cd "$(dirname "$0")/.."

echo "== gofmt"
unformatted="$(gofmt -l .)"
if [ -n "$unformatted" ]; then
  echo "gofmt needed:" >&2; echo "$unformatted" >&2; exit 1
fi

echo "== go vet"
go vet ./...

echo "== staticcheck"
go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 ./...

echo "== govulncheck"
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

echo "== tests (race, includes the built-binary e2e in cmd/lps)"
log="$(mktemp)"
go test -race -count=1 -cover -v ./... 2>&1 | tee "$log"
# `ok` with zero executed tests is not proof.
executed="$(grep -c -- '--- PASS' "$log" || true)"
skipped="$(grep -c -- '--- SKIP' "$log" || true)"
if [ "$executed" -lt 1 ]; then echo "no tests executed" >&2; exit 1; fi

echo "== fuzz (short run per target; FUZZTIME overrides the 5s default)"
# go test accepts one -fuzz target per package per run, so loop over every target. A crasher
# is written to testdata/fuzz/<Target>/ and fails the gate; commit it as a regression seed.
fuzztime="${FUZZTIME:-5s}"
fuzz_targets=0
for pkg in $(go list ./...); do
  for target in $(go test -list '^Fuzz' "$pkg" | grep '^Fuzz' || true); do
    echo "-- $pkg $target"
    go test -run='^$' -fuzz="^${target}\$" -fuzztime="$fuzztime" "$pkg"
    fuzz_targets=$((fuzz_targets + 1))
  done
done
if [ "$fuzz_targets" -lt 1 ]; then echo "no fuzz targets ran" >&2; exit 1; fi

echo "== build"
bin="$(mktemp -d)/lps"
go build -trimpath -ldflags "-s -w" -o "$bin" ./cmd/lps

echo "== key prompt gives the terminal back (real pty)"
# lps login refuses with no_keychain before it prompts when there is no keychain, as on a CI
# runner. On Linux, scripts/linux-check.sh runs this with a real keyring in a container.
pty_note=""
# The same test lps makes (internal/keyring pick): security on macOS; on Linux, secret-tool
# and a session bus.
has_keychain=no
case "$(uname)" in
  Darwin) command -v security >/dev/null && has_keychain=yes ;;
  Linux)
    if command -v secret-tool >/dev/null && { [ -n "${DBUS_SESSION_BUS_ADDRESS:-}" ] || [ -S "${XDG_RUNTIME_DIR:-/nonexistent}/bus" ]; }; then
      has_keychain=yes
    fi ;;
esac
if [ "$has_keychain" = yes ]; then
  env -u LENS_PROOF_SIGN_API_KEY LPS_API_ORIGIN=http://127.0.0.1:1 LPS_STATE_DIR="$(mktemp -d)" \
    python3 -I scripts/tty-check.py "$bin"
else
  echo "SKIP: no keychain here, so lps login never prompts; scripts/linux-check.sh covers Linux"
  pty_note=" (pty prompt check skipped: no keychain)"
fi

echo "check passed: $executed tests passed, $skipped skipped$pty_note"
