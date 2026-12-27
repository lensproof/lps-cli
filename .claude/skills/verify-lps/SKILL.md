---
name: verify-lps
description: Drive the real lps command line against a stand-in API on this computer and keep the evidence. Use after changing lps sign, copy, trace, the journal or the records store, to prove what a user sees and what the API would charge, also when a run is killed or an answer is lost.
---

# Verify lps

`scripts/verify` builds lps from this checkout and runs it as a user would, against a stand-in API on `127.0.0.1`.
Nothing is billed and nothing leaves the computer. Each instance has its own folder, port, journal, records and keys,
so several can run at once.

The stand-in follows the published key rules: one free replay of a key in an approved workspace, and a charge for every
request in a starter workspace. It does not sign, mark or compare pictures. It proves what lps does with the answers, not
what the API does.

## Launch

From the repository root:

```bash
eval "$(.claude/skills/verify-lps/scripts/verify up)"   # sets VERIFY_DIR. Ready when it returns
```

It needs Go and Python 3. The examples below write `verify` for `.claude/skills/verify-lps/scripts/verify`.

## Doctor

```bash
verify doctor
```

It prints `ok` when the stand-in is the one this run started, it answers, and lps was built from the present code. Run it
first, and again when something looks wrong. After a change to the code, run `verify down` and `verify up`.

## Drive

```bash
verify photo cat                          # makes a small JPEG and prints its path
verify lps sign-1 -- sign "$VERIFY_DIR/work/cat.jpg"
verify ledger                             # what the API saw, and what it charged
```

`verify lps NAME -- ARGS` runs lps with only the variables it needs. It never gets your API key or your records.

| To make this happen | Run |
|---|---|
| The answer is lost after the charge | `verify api next lose` |
| A run is killed while the API works | `verify api next hold`, `verify start NAME -- ARGS`, `verify arrived`, `verify kill NAME` |
| The API refuses or fails | `verify api next 429`, `verify api next 500` |
| A starter workspace | `verify api workspace starter`, right after `up` |

`api next` takes several answers in order, such as `lose lose ok`. The recipes are in [`features/`](features/README.md).

## Evidence

Each run is kept in `$VERIFY_DIR/evidence/NAME.txt`: the command, the exit code, stdout and stderr. `ledger.json` beside
it has every billed request. A proof needs both sides: what lps told the user, and what the ledger says was charged. For
a file or a record, also show it with a second command, such as `lps records list`. Use a new NAME for each run, because
the same one replaces the file.

## Cleanup

```bash
verify down
```

It stops the stand-in by the process id it recorded, after checking that the process is still that stand-in. It removes
everything in `$VERIFY_DIR` except `evidence/`, and prints where that is. Run it after a failed try too.

## Helpers

`scripts/verify` is the only one. Without arguments it prints its commands.

## Limits

- `lps login` is not driven, because it writes to the keychain of the person at the computer.
- `lps records rotate`, `import`, `save` and `delete` are not mapped. `cmd/lps/rotate_e2e_test.go` and
  `cmd/lps/import_e2e_test.go` drive the first two through the built binary.
- `LPS_STATE_DIR` is set for every run, so the move of the journal from its old folder does not happen here. The tests of
  that are in `internal/journal/takeover_test.go` and `internal/cli/state_dir_test.go`.
- A day cannot pass here. The tests of old keys are in `internal/cli/retry_age_test.go`.

When the commands change, bring this up to date with `/pstack:maintain-verification-skill`.
