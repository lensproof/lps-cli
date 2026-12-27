---
name: formal-signing-key
description: Use when changing how lps picks, sends, retries or records an Idempotency-Key: internal/journal, sendBilled and runSign in internal/cli/sign.go, or the retry loop in internal/api/client.go. Model-checks the TLA+ model SigningKey and its mutants.
---

# Signing key model

A TLA+ model, checked with TLC. TLC tries every order of the modeled steps within small bounds.
It follows the Idempotency-Key of one file through two overlapping runs of `lps sign`, with `--new-key`, a kill at any step, lost answers, and a computer that sleeps for a day.

Model: [`SigningKey.tla`](../../../docs/formal-verification/models/SigningKey/SigningKey.tla). Its header maps every step to a function.
Shared rules: [`docs/formal-verification/README.md`](../../../docs/formal-verification/README.md).

## When to use

Run it before and after you change one of these files:

- `internal/api/client.go`
- `internal/cli/sign.go`
- `internal/journal/copies.go`
- `internal/journal/journal.go`

Use it also to answer "can X happen?". Write the question as an invariant in a scratch configuration.

## Coverage and sync

[`coverage.txt`](../../../docs/formal-verification/models/SigningKey/coverage.txt) lists the files and holds a digest of them. The digest is
from when the model was last read against the code.

```bash
scripts/formal-verify.sh --drift SigningKey   # no Java, under a second
```

`STALE` means that a covered file changed since then, committed or not. The output names the files and the
commit. A `PASS` beside `STALE` describes the old code. Only after you have read the change against the
model's steps, record the new digest and commit it with the change:

```bash
scripts/formal-verify.sh --sync SigningKey
```

## Run

```bash
scripts/formal-verify.sh SigningKey                      # about 25 s
FORMAL_WORKERS=1 scripts/formal-verify.sh SigningKey     # slower, with the shortest paths
```

| Report line | Meaning |
|---|---|
| `PASS SigningKey` | The model of the code keeps every property. |
| `CAUGHT` | A mutant breaks its property, as it must. |
| `FAIL`, `MISSED` | A problem. Read the path before you change anything. |

## Properties

| Property | Rule | Harm if it breaks |
|---|---|---|
| `KeyIsChargedOnce` | One key is billed once. | The user pays twice for a file, and nothing told them. |
| `BilledKeyIsKnown` | The journal says of a billed key that it may be billed. | A later run takes the key for unused and sends it when the API has forgotten it. |
| `NewestKeyIsKept` | The entry holds the key that was made last. | The newest signature is billed and cannot be fetched again. |
| `KeysAreAsked` | A second key is made only for `--new-key`. | Two signatures for one request. |

## Behavior constants

Each constant is one guard in the code. It is `TRUE` in the configuration that describes the code.

| Constant | Guard | Mutants without it |
|---|---|---|
| `OutcomeNamesKey` | An outcome is recorded only on the key it is about. | `outcome-on-another-key` |
| `JournalIsLocked` | No other run reads or writes the entry between a read and its write. | `journal-unlocked`, `newest-key-overwritten`, `two-first-keys` |
| `RetryChecksAge` | The key's age is checked after the wait before a retry. | `retry-with-old-key` |
| `AgeCountsFromLease` | That age counts from when the run got the key, also when only another run has sent it. | `retry-forgets-other-runs` |
| `FirstSendChecksAge` | The key's age is checked after the usage check, before the first send. | `first-send-with-old-key`, `old-key-reused` |
| `PendingBeforeSend` | The send is in the journal before the first byte goes out. | `pending-not-recorded` |
| `LostSendIsKept` | A send that may have been billed is recorded as one. | `lost-send-forgotten` |
| `OldKeyIsRefused` | A key past the reuse window is not sent again. | `old-key-reused` |
| `WorkspaceAskedFirst` | A key that may be billed is sent again only for an approved workspace. | `starter-rerun-billed` |
| `StarterNotRetried` | The same for an automatic retry. | `starter-retry-billed` |
| `MintNeverReplaces` | Two runs that start together share the first one's key. | `two-first-keys` |

## Read a result

Read every result with the pstack `/statechart` skill. Give it `SigningKey.tla` and the configuration you ran. For a broken
property it tells the shortest path in plain steps. For a pass it draws how the states follow each other.
The chart of the user's flow is in [`statecharts/sign-a-file/`](../../../docs/formal-verification/statecharts/sign-a-file/).

Check each step of a path against the code. If a step cannot happen there, the model is wrong. If every step can,
write a Go test that fails, as `AGENTS.md` asks. Tests of the same rules are in `internal/journal/journal_test.go`, `internal/cli/sign_test.go`, `internal/api/client_test.go` and `cmd/lps/e2e_test.go`.

## When the code changes

1. Run the model first, before you edit it.
2. Make the model describe the new code. A changed step edits its action. A removed guard sets its constant to
   `FALSE` in `SigningKey.cfg`. If that equals a mutant, the change brings that bug back, so do not land it.
3. If `SigningKey.cfg` fails, decide which side is wrong. Fix the code, or fix the model and say why in the commit.
4. For each bug you fix here, add a guard constant and a `mutant-` configuration that turns it off.
5. Never weaken a property or delete a mutant to get a pass.
6. Run `--sync`.

To see the check work, try this in a scratch copy: In `sendBilled`, stop checking the key's age before a retry. `--drift` prints `STALE`. Set `RetryChecksAge` to
`FALSE` in `SigningKey.cfg`, and the run prints `FAIL` on `KeyIsChargedOnce`.

After many changes that did not run this, use `/pstack:maintain-formal-verification-skill`.

## Limits

A pass holds for the modeled steps and bounds. It does not replace the Go tests.

- Two runs, three starts, two keys, two sends for each run, one kill and one day.
- A tick is a day. The hour between the journal's 23 and the API's 24 is spare time that the model does not use.
- The computer is assumed not to sleep for a day in the milliseconds between the last age check and the send. `mutant-limit-sleep-before-send` shows what happens if it does.
- Not modeled: `--idempotency-key` (it has no journal entry), a damaged entry, an entry pruned after 30 days, a starter workspace that is approved between two runs, `409 idempotency_key_in_use` (it follows the path of a refusal), a lock that cannot be had in time, and a run whose `--timeout` ends before it has a key (it records nothing).
- Not modeled: the move of the entries from the cache folder of an lps before v0.7.0 (`internal/journal/takeover.go`). Its tests are in `internal/journal/takeover_test.go`.
