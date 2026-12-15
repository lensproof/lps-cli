#!/usr/bin/env bash
# Runs inside the container (see scripts/linux-check.sh). Prints one PASS/FAIL line per item and
# exits non-zero if any item failed. Everything talks to a fake API on 127.0.0.1; no real key,
# no production host.
set -uo pipefail
cd /src

export PORT=18765
export ORIGIN="http://127.0.0.1:$PORT"
HEX="$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
TAIL="$(head -c 32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n')"
export DUMMY="lps_live_${HEX}_${TAIL}"
if ! [[ "$DUMMY" =~ ^lps_live_[0-9a-f]{16}_[A-Za-z0-9_-]{43}$ ]]; then echo "bad dummy key shape"; exit 1; fi

export LOGS=/tmp/lps-linux-logs
mkdir -p "$LOGS"; : >"$LOGS/results"
source scripts/linux/lib.sh

go build -trimpath -o /tmp/lps ./cmd/lps || { echo "FAIL  build"; exit 1; }
export LPS=/tmp/lps
python3 scripts/linux/fake_api.py "$PORT" &
FAKE=$!
trap 'kill $FAKE 2>/dev/null' EXIT
for _ in $(seq 50); do (exec 3<>"/dev/tcp/127.0.0.1/$PORT") 2>/dev/null && break; sleep 0.1; done

# 1. unit and e2e tests on Linux, with the race detector.
if go test -race -count=1 ./... >"$LOGS/1-go-test.log" 2>&1; then result "1 go test -race -count=1 ./..." 0
else result "1 go test -race -count=1 ./..." 1 "see $LOGS/1-go-test.log"; tail -20 "$LOGS/1-go-test.log"; fi

# Items 2 to 4 need a real Secret Service: a D-Bus session and an unlocked gnome-keyring.
dbus-run-session -- bash scripts/linux/session.sh


# 5. no keychain: secret-tool hidden from PATH, and then secret-tool present but no D-Bus.
state_before="$( (find "$HOME" "${XDG_STATE_HOME:-$HOME/.local/state}" -type f 2>/dev/null; true) | sort | grep -v '/\.cache/' | grep -v '/keyrings/')"
nokc="$LOGS/5-nokeychain.log"
bare="$(mktemp -d)"; ln -s "$LPS" "$bare/lps"
printf '%s\n' "$DUMMY" | PATH="$bare" LPS_API_ORIGIN="$ORIGIN" "$bare/lps" login --json --with-key >"$nokc" 2>&1; code5=$?
state_after="$( (find "$HOME" "${XDG_STATE_HOME:-$HOME/.local/state}" -type f 2>/dev/null; true) | sort | grep -v '/\.cache/' | grep -v '/keyrings/')"
p5=0; why5=""
[ "$code5" -eq 2 ] && grep -q no_keychain "$nokc" || { p5=1; why5="exit $code5: $(head -c 200 "$nokc");"; }
[ "$state_before" = "$state_after" ] || { p5=1; why5="$why5 files changed under HOME;"; }
grep -rqF "$DUMMY" "$HOME" 2>/dev/null && { p5=1; why5="$why5 key found in a file under HOME;"; }
result "5a no secret-tool: login refuses with no_keychain (exit 2), no plaintext file" "$p5" "$why5"

env -u DBUS_SESSION_BUS_ADDRESS bash -c 'printf "%s\n" "$0" | LPS_API_ORIGIN="$1" timeout 30 "$2" login --json --with-key' "$DUMMY" "$ORIGIN" "$LPS" >"$LOGS/5-nodbus.log" 2>&1; code5b=$?
p5b=0; why5b=""
{ [ "$code5b" -eq 2 ] && grep -q no_keychain "$LOGS/5-nodbus.log"; } || { p5b=1; why5b="exit $code5b: $(head -c 300 "$LOGS/5-nodbus.log");"; }
grep -rqF "$DUMMY" "$HOME" 2>/dev/null && { p5b=1; why5b="$why5b key found in a file under HOME;"; }
result "5b secret-tool but no D-Bus session: login refuses with no_keychain (exit 2), no plaintext file" "$p5b" "$why5b"

echo
if grep -q '^FAIL' "$LOGS/results"; then echo "SOME FAILED (logs in the container: $LOGS)"; exit 1; fi
echo "ALL PASS"
