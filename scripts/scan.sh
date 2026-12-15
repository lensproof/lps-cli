#!/usr/bin/env bash
# Secret, vulnerability, and misconfiguration scan of the working tree. CI runs the same
# command with the Trivy version pinned in .trivy-version.
set -euo pipefail
cd "$(dirname "$0")/.."
trivy fs --scanners vuln,secret,misconfig --severity HIGH,CRITICAL --exit-code 1 --skip-dirs .git .
