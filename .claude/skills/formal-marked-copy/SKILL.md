---
name: formal-marked-copy
description: Use when changing lps copy: runCopy, findPhotoKey, hasLabel or keepRecord in internal/cli/copy.go, FindCopy and AcquireCopy in internal/journal/copies.go, or the file lock in internal/records/store.go. Model-checks the TLA+ model MarkedCopy and its mutants.
---

# Marked copy model

A TLA+ model, checked with TLC. TLC tries every order of the modeled steps within small bounds.
It follows copies of one photo for two people through two overlapping runs, from the photo key to the written file, with `--new-copy`, a kill at any step, lost answers and a disk that refuses a write.

Model: [`MarkedCopy.tla`](../../../docs/formal-verification/models/MarkedCopy/MarkedCopy.tla). Its header maps every step to a function.
Shared rules: [`docs/formal-verification/README.md`](../../../docs/formal-verification/README.md).

## When to use

Run it before and after you change one of these files:

- `internal/cli/copy.go`
- `internal/cli/sign.go`
- `internal/journal/copies.go`
- `internal/journal/journal.go`
- `internal/records/store.go`

Use it also to answer "can X happen?". Write the question as an invariant in a scratch configuration.

## Coverage and sync

[`coverage.txt`](../../../docs/formal-verification/models/MarkedCopy/coverage.txt) lists the files and holds a digest of them. The digest is
from when the model was last read against the code.

```bash
scripts/formal-verify.sh --drift MarkedCopy   # no Java, under a second
```

`STALE` means that a covered file changed since then, committed or not. The output names the files and the
commit. A `PASS` beside `STALE` describes the old code. Only after you have read the change against the
model's steps, record the new digest and commit it with the change:

```bash
scripts/formal-verify.sh --sync MarkedCopy
```

## Run

```bash
scripts/formal-verify.sh MarkedCopy                      # about 30 s
FORMAL_WORKERS=1 scripts/formal-verify.sh MarkedCopy     # slower, with the shortest paths
```

| Report line | Meaning |
|---|---|
| `PASS MarkedCopy` | The model of the code keeps every property. |
| `CAUGHT` | A mutant breaks its property, as it must. |
| `FAIL`, `MISSED` | A problem. Read the path before you change anything. |

## Properties

| Property | Rule | Harm if it breaks |
|---|---|---|
| `WrittenCopyIsTraceable` | A photo is written only after its record, its index and its label are kept. | A leaked copy names nobody. |
| `KeyIsChargedOnce` | One key is billed once. | A double charge. |
| `CopiesAreAsked` | There are no more charges than copies asked for. | A copy that nobody asked for is billed. |
| `OnePhotoKey` | One file has one photo key. | Every later copy of the photo is refused with `photo_key_conflict`. |

## Behavior constants

Each constant is one guard in the code. It is `TRUE` in the configuration that describes the code.

| Constant | Guard | Mutants without it |
|---|---|---|
| `PhotoIsLocked` | A second copy of a new photo waits for the first one's photo key. | `photo-not-locked`, `copies-not-locked` |
| `CopiesAreLocked` | Finding a copy's entry and marking it pending is one step. | `copies-not-locked` |
| `RecordBeforePhoto` | The record, the index and the label are kept before the photo is written. | `photo-before-record` |
| `LabelIsChecked` | A person who has a kept copy is not given another unasked. | `label-not-checked` |
| `FailureKeepsKey` | A copy that was billed and not written keeps its key for the rerun. | `failure-drops-key` |
| `WorkspaceAskedFirst` | A key that may be billed is sent again only for an approved workspace. | `starter-rerun-billed` |

## Read a result

Read every result with the pstack `/statechart` skill. Give it `MarkedCopy.tla` and the configuration you ran. For a broken
property it tells the shortest path in plain steps. For a pass it draws how the states follow each other.
The chart of the user's flow is in [`statecharts/make-a-marked-copy/`](../../../docs/formal-verification/statecharts/make-a-marked-copy/).

Check each step of a path against the code. If a step cannot happen there, the model is wrong. If every step can,
write a Go test that fails, as `AGENTS.md` asks. Tests of the same rules are in `internal/cli/copy_test.go`, `internal/journal/copies_test.go` and `cmd/lps/copy_e2e_test.go`.

## When the code changes

1. Run the model first, before you edit it.
2. Make the model describe the new code. A changed step edits its action. A removed guard sets its constant to
   `FALSE` in `MarkedCopy.cfg`. If that equals a mutant, the change brings that bug back, so do not land it.
3. If `MarkedCopy.cfg` fails, decide which side is wrong. Fix the code, or fix the model and say why in the commit.
4. For each bug you fix here, add a guard constant and a `mutant-` configuration that turns it off.
5. Never weaken a property or delete a mutant to get a pass.
6. Run `--sync`.

To see the check work, try this in a scratch copy: In `runCopy`, call `pending.commit` before `keepRecord`. `--drift` prints `STALE`. Set `RecordBeforePhoto` to
`FALSE` in `MarkedCopy.cfg`, and the run prints `FAIL` on `WrittenCopyIsTraceable`.

After many changes that did not run this, use `/pstack:maintain-formal-verification-skill`.

## Limits

A pass holds for the modeled steps and bounds. It does not replace the Go tests.

- Two runs, two people, three starts, three keys, three copies and one kill.
- Ages and automatic retries are in the `formal-signing-key` model. The lock against `lps records rotate` is in `formal-records-rotation`.
- The journal forgets only deliveries here. After 30 days it also forgets a send whose answer was lost, and the same command is then billed as a new copy.
- The refusal of a copy that was delivered (`Once` in the journal) is modeled, but no property here fails without it: on the same day the API's free replay covers it.
- Not modeled: `--photo-key-from`, `--plain-record`, another records key, and records of two organizations. When these give one copy two entries, `Beside` in the journal says which other keys lps saw, and asked about if it had to. Tests are in `internal/journal/beside_test.go`. The move of the journal from the cache folder of an lps before v0.7.0 has its own model, `FolderMove` (`/formal-folder-move`).
