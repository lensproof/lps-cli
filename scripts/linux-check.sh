#!/usr/bin/env bash
# Proves lps on a real Linux system (Docker): tests under -race, the real Secret Service
# keyring, the built binary against a local fake API, the hidden prompt under a real pty, and
# the no-keychain refusal. Prints one PASS or FAIL line per item; exits non-zero on any FAIL.
# Needs a running Docker daemon (colima start). Never touches the real API.
set -euo pipefail
cd "$(dirname "$0")/.."
docker build -q -f scripts/linux/Dockerfile -t lps-linux-check . >/dev/null
docker run --rm lps-linux-check bash scripts/linux/inside.sh
