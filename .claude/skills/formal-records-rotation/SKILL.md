---
name: formal-records-rotation
description: Use when changing lps records rotate, Journal.Reseal, or the store lock that copy, import, delete and rotate take (ShareStore, HoldStore, shareStore, holdStore). Model-checks the TLA+ model RecordsRotation and its mutants.
---

# Records store and key rotation model

A TLA+ model, checked with TLC. TLC tries every order of the modeled steps within small bounds.
It follows the sealed files of the records folder, and one unfinished copy in the journal, from the old records key to the new one, while `lps copy` wants to keep new records and rotate is stopped and run again.
A stopped run can also be followed by a rotation to a third key.

Model: [`RecordsRotation.tla`](../../../docs/formal-verification/models/RecordsRotation/RecordsRotation.tla). Its header maps every step to a function.
Shared rules: [`docs/formal-verification/README.md`](../../../docs/formal-verification/README.md).

## When to use

Run it before and after you change one of these files:

- `internal/cli/copy.go`
- `internal/cli/records.go`
- `internal/cli/rotate.go`
- `internal/journal/copies.go`
- `internal/records/rotate.go`
- `internal/records/store.go`

Use it also to answer "can X happen?". Write the question as an invariant in a scratch configuration.

## Coverage and sync

[`coverage.txt`](../../../docs/formal-verification/models/RecordsRotation/coverage.txt) lists the files and holds a digest of them. The digest is
from when the model was last read against the code.

```bash
scripts/formal-verify.sh --drift RecordsRotation   # no Java, under a second
```

`STALE` means that a covered file changed since then, committed or not. The output names the files and the
commit. A `PASS` beside `STALE` describes the old code. Only after you have read the change against the
model's steps, record the new digest and commit it with the change:

```bash
scripts/formal-verify.sh --sync RecordsRotation
```

## Run

```bash
scripts/formal-verify.sh RecordsRotation                      # about a minute with 2 workers
FORMAL_WORKERS=1 scripts/formal-verify.sh RecordsRotation     # slower, with the shortest paths
```

| Report line | Meaning |
|---|---|
| `PASS RecordsRotation` | The model of the code keeps every property. |
| `CAUGHT` | A mutant breaks its property, as it must. |
| `FAIL`, `MISSED` | A problem. Read the path before you change anything. |

## Properties

| Property | Rule | Harm if it breaks |
|---|---|---|
| `EveryFileIsWhole` | Each file opens with one of the keys, whenever rotate stops. | A record is lost for good. |
| `BilledCopyIsKept` | A billed copy is kept, and its record opens. | The user pays for a copy they never get. |
| `NewKeyOpensAll` | After rotate says that all moved, the key it moved to opens every record. | A leak of that photo is not traced with the new key. |
| `NewKeyOpensEntry` | The same for the entry of an unfinished copy. | lps cannot tell whether that copy was billed. |
| `DoneIsTrue` | Rotate says that all moved only when no file was left. | The user drops the only key that opens a file. |
| `RerunSucceeds` | A rerun after a stop gets to the end. | The records stay on two keys. |

## Behavior constants

Each constant is one guard in the code. It is `TRUE` in the configuration that describes the code.

| Constant | Guard | Mutants without it |
|---|---|---|
| `RotateHoldsStore` | Rotate waits for the copies that run, and keeps new ones out. | `rotate-does-not-wait` |
| `CopySharesStore` | A copy keeps rotate out until its record is kept and read back. | `copy-does-not-share` |
| `CopyChecksFirst` | A copy that could not join what is kept is refused before it is billed. | `copy-checks-late` |
| `FilesAreReplacedWhole` | A file is replaced by a rename, and only once the new one reads back. | `file-written-in-place` |
| `RerunSkipsMoved` | A file that is on the new key already counts as done, not as a failure. | `rerun-stumbles` |
| `JournalMovesToo` | Rotate also moves the entries of unfinished copies. | `journal-left-behind` |
| `SkippedIsSaid` | Rotate does not say that all is done when a file was left. | `skipped-not-said` |
| `ReplacedKeyIsRefused` | A copy with a key that rotate has replaced is refused before it is billed. | `old-key-after-rotate` |
| `ThirdKeyStillNotes` | A file on a third key does not stop the note that the old key was replaced. | `third-key-stops-note` |
| `NewToThirdAsHinted` | No guard in the code: `new` to `third` is run only after `old` to `third` said that it left files. | `limit-new-to-third-unasked` |

## Read a result

Read every result with the pstack `/statechart` skill. Give it `RecordsRotation.tla` and the configuration you ran. For a broken
property it tells the shortest path in plain steps. For a pass it draws how the states follow each other.
The chart of the user's flow is in [`statecharts/move-to-a-new-key/`](../../../docs/formal-verification/statecharts/move-to-a-new-key/).

Check each step of a path against the code. If a step cannot happen there, the model is wrong. If every step can,
write a Go test that fails, as `AGENTS.md` asks. Tests of the same rules are in `internal/records/rotate_test.go`, `internal/cli/rotate_test.go` and `cmd/lps/rotate_e2e_test.go`.

## When the code changes

1. Run the model first, before you edit it.
2. Make the model describe the new code. A changed step edits its action. A removed guard sets its constant to
   `FALSE` in `RecordsRotation.cfg`. If that equals a mutant, the change brings that bug back, so do not land it.
3. If `RecordsRotation.cfg` fails, decide which side is wrong. Fix the code, or fix the model and say why in the commit.
4. For each bug you fix here, add a guard constant and a `mutant-` configuration that turns it off.
5. Never weaken a property or delete a mutant to get a pass.
6. Run `--sync`.

To see the check work, try this in a scratch copy: In `recordsRotate`, do not take the store lock. `--drift` prints `STALE`. Set `RotateHoldsStore` to
`FALSE` in `RecordsRotation.cfg`, and the run prints `FAIL` on `BilledCopyIsKept`.

After many changes that did not run this, use `/pstack:maintain-formal-verification-skill`.

## Limits

A pass holds for the modeled steps and bounds. It does not replace the Go tests.

- Two copies one after another, two photos, two labels, one damaged label, two stops and three keys.
- The third key is modeled the way `lps` leads there: `old` to `new` stops, `old` to `third` leaves what is on `new` and says so, then `new` to `third` moves it.
- A limit, `mutant-limit-new-to-third-unasked`: `new` to `third` right after a stopped `old` to `new`. If the stopped run had moved every file and not yet noted `old`, nothing notes it, and a later copy with `old` is not refused. The journal entry of an unfinished copy can also stay on `old`, and `lps copy` then asks before it bills.
- Commands that only read (`trace`, `records list`, `records export`, `records save`) take no lock. They can see a photo on the new key and its label still on the old one, and say so. That is not modeled.
- Not modeled: a rotation back to a key that was replaced before (`TestCopyRefusesAKeyThatARotationReplaced`), and `lps records import`, which still takes a replaced key because old exports open only with it. It says so, and its records are on that key until rotate runs again (`TestImportSaysThatItsRecordsKeyWasReplaced`).
- Not modeled: `lps records delete` (it takes the same lock as rotate), plain records, and records saved with Lens Proof, which stay on the old key. The move of the journal from the cache folder of an lps before v0.7.0 happens before the entries are sealed again, and has its own model, `FolderMove` (`/formal-folder-move`).
