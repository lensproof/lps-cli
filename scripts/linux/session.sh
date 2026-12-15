#!/usr/bin/env bash
# Items 2 to 4. Runs under dbus-run-session, started by inside.sh, which exports the shared variables.
set -uo pipefail
cd /src
source scripts/linux/lib.sh
export LPS_API_ORIGIN="$ORIGIN"
# The daemon answers a moment after it starts, and under colima it sometimes never answers
# (2 of 4 runs on 2026-12-15, before any lps code ran). Wait for a store that really works,
# and restart the daemon if one does not come within 10 seconds.
ready=0
for attempt in 1 2 3; do
  pkill -u "$(id -u)" gnome-keyring-d 2>/dev/null; sleep 0.5
  echo -n pw | gnome-keyring-daemon --unlock --components=secrets >/dev/null
  echo -n pw | gnome-keyring-daemon --start --components=secrets >/dev/null
  for _ in $(seq 20); do
    if echo -n probe | secret-tool store --label=lps-probe service lps-probe origin ready 2>/dev/null; then ready=1; break 2; fi
    sleep 0.5
  done
  echo "keyring daemon not answering, restart $attempt" >&2
done
secret-tool clear service lps-probe origin ready 2>/dev/null
[ "$ready" -eq 1 ] || { result "2-4 keyring daemon never became ready" 1 "gnome-keyring-daemon"; exit 1; }

# 2. the real keyring through internal/keyring.
if go test -tags realkeyring -count=1 -v -run TestRealSecretToolRoundTrip ./internal/keyring >"$LOGS/2-keyring.log" 2>&1; then
  result "2 real keyring: Set/Get/overwrite/Delete/repeat Delete, not-found" 0
else result "2 real keyring: Set/Get/overwrite/Delete/repeat Delete, not-found" 1 "see $LOGS/2-keyring.log"; tail -20 "$LOGS/2-keyring.log"; fi

# 3. built binary against the fake API.
e2e=0; why=""
step() { # label, want-exit, then the command's stdout+stderr land in $LOGS/3-<label>.log
  local label="$1" want="$2"; shift 2
  "$@" >"$LOGS/3-$label.log" 2>&1; local got=$?
  if [ "$got" -ne "$want" ]; then e2e=1; why="$why $label exit $got want $want;"; fi
}
step login 0 bash -c 'printf "%s\n" "$0" | '"$LPS"' login --with-key' "$DUMMY"
step status 0 "$LPS" status
grep -qi 'keyring\|keychain' "$LOGS/3-status.log" || { e2e=1; why="$why status does not name the keyring;"; }
"$LPS" status --json >"$LOGS/3-status-json.log" 2>&1
grep -q '"source": *"keychain"' "$LOGS/3-status-json.log" || { e2e=1; why="$why status source is not keychain;"; }
step logout1 0 "$LPS" logout
step logout2 0 "$LPS" logout
step status-after 3 "$LPS" status
if grep -rqF "$DUMMY" "$LOGS"/3-*.log; then e2e=1; why="$why key appears in output;"; fi
result "3 e2e vs fake API: login, status, logout x2, status exit 3, key never printed" "$e2e" "$why"

# 4. the hidden prompt under a real pty.
"$LPS" logout >/dev/null 2>&1
python3 scripts/linux/pty_login.py type "$LPS" "$DUMMY" >"$LOGS/4-type.log" 2>&1
python3 scripts/linux/pty_login.py ctrlc "$LPS" "$DUMMY" >"$LOGS/4-ctrlc.log" 2>&1
"$LPS" logout >/dev/null 2>&1
p4=0; why4=""
grep -q 'echo_during_prompt=False typed_text_echoed=False echo_after=True exit=0 secret_in_output=False' "$LOGS/4-type.log" \
  || { p4=1; why4="$why4 typed run: $(head -1 "$LOGS/4-type.log");"; }
grep -q 'echo_during_prompt=False typed_text_echoed=False echo_after=True exit=2 secret_in_output=False' "$LOGS/4-ctrlc.log" \
  || { p4=1; why4="$why4 ctrl-c run: $(head -1 "$LOGS/4-ctrlc.log");"; }
result "4a pty prompt: no echo while typing, echo restored, save works; Ctrl-C restores echo, exit 2" "$p4" "$why4"
cat "$LOGS/4-type.log" "$LOGS/4-ctrlc.log" | sed 's/^/        /'
"$LPS" login --json </dev/null >"$LOGS/4-nottty.log" 2>&1; code=$?
if [ "$code" -eq 2 ] && grep -q needs_terminal "$LOGS/4-nottty.log"; then result "4b no tty, no --with-key: needs_terminal exit 2" 0
else result "4b no tty, no --with-key: needs_terminal exit 2" 1 "exit $code: $(head -c 200 "$LOGS/4-nottty.log")"; fi
