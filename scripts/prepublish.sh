#!/usr/bin/env bash
# Run before anything goes to the public repository: a push publishes it, and the history with it.
# Checks the documents that are tracked, and every commit not yet on origin/main.
set -euo pipefail
cd "$(dirname "$0")/.."
bad=0
report() { if [ -n "$2" ]; then echo "prepublish: $1" >&2; echo "$2" >&2; bad=1; fi; }

# A new public document is a decision, so it has to be added here.
flows='sign-a-file|make-a-marked-copy|move-to-a-new-key|trace-a-picture'
allowed='^(AGENTS|CLAUDE|README|RELEASING|SECURITY|TROUBLESHOOTING)\.md$|^skills/lps/SKILL\.md$'
allowed+='|^\.claude/skills/(formal-(signing-key|marked-copy|records-rotation|records-import|folder-move|two-entries)|verify-lps)/SKILL\.md$'
allowed+="|^\.claude/skills/verify-lps/features/(README|sign-a-file|make-a-marked-copy|trace-a-picture)\.md\$"
allowed+="|^docs/formal-verification/(README|statecharts/(README|($flows)/report))\.md\$"
report "documents not on the public list" "$(git ls-files '*.md' | grep -vE "$allowed" || true)"

range=origin/main..HEAD
# Everything git says is read before it is filtered, so that a git that fails stops the script.
count="$(git rev-list --count $range)"
emails="$(git log --format='%h %ae %ce' $range)"
messages="$(git log --format='%B' $range)"
# -m shows what a merge commit added, against each parent.
patches="$(git log -p -m --no-color --no-ext-diff --text --format= $range -- . ':!scripts/prepublish.sh')"
report "commits without the GitHub noreply address" \
  "$(printf '%s\n' "$emails" | grep -v '^$' | grep -vE '^[0-9a-f]+ [^ ]+@users\.noreply\.github\.com [^ ]+@users\.noreply\.github\.com$' || true)"

# Every message and added line in every new commit, not only what is left at the end. Messages
# are read on their own, so a bullet is not taken for a removed line.
added="$(printf '%s\n' "$messages"; printf '%s\n' "$patches" | grep -E '^\+' | grep -vE '^\+\+\+ ' || true)"
report "a private key in the new commits" \
  "$(printf '%s\n' "$added" | grep -nE -- '-----BEGIN [A-Z ]*PRIVATE KEY-----' || true)"
# The patterns name no person, since this file is public too.
report "a home folder path, an organization id or an API key in the new commits" \
  "$(printf '%s\n' "$added" | grep -nE '/(Users|home)/[A-Za-z0-9._-]+/|org_01[0-9A-HJKMNP-TV-Z]{24}|lps_(live|test)_[A-Za-z0-9]{8,}_[A-Za-z0-9_-]{20,}' || true)"
report "an email address in the new commits" \
  "$(printf '%s\n' "$added" | grep -oE '[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}' | grep -vE '@users\.noreply\.github\.com$|^noreply@anthropic\.com$|@lensproof\.app$|@example\.(com|org)$' | sort -u || true)"

scripts/scan.sh >/dev/null 2>&1 || report "scripts/scan.sh failed" "run it to see why"
if [ "$bad" -ne 0 ]; then exit 1; fi
echo "prepublish passed: $count new commits, $(git ls-files '*.md' | wc -l | tr -d ' ') documents"
