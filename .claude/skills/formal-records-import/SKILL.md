---
name: formal-records-import
description: Use when changing lps records import or how a record finds its photo: internal/cli/import.go, internal/cli/half.go, keepTrace and keepLabel in internal/cli/copy.go, or Store.Add and the photos lock. Model-checks the TLA+ model RecordsImport and its mutants.
---

# Records import model

A TLA+ model, checked with TLC. TLC tries every order of the modeled steps within small bounds.
It follows one copy that two runs import at once, from files that can disagree on the picture and on the person, with a stop at any step and a rerun.

Model: [`RecordsImport.tla`](../../../docs/formal-verification/models/RecordsImport/RecordsImport.tla). Its header maps every step to a function.
Shared rules: [`docs/formal-verification/README.md`](../../../docs/formal-verification/README.md).

## When to use

Run it before and after you change one of these files:

- `internal/cli/copy.go`
- `internal/cli/half.go`
- `internal/cli/import.go`
- `internal/records/store.go`

Use it also to answer "can X happen?". Write the question as an invariant in a scratch configuration.

## Coverage and sync

[`coverage.txt`](../../../docs/formal-verification/models/RecordsImport/coverage.txt) lists the files and holds a digest of them. The digest is
from when the model was last read against the code.

```bash
scripts/formal-verify.sh --drift RecordsImport   # no Java, under a second
```

`STALE` means that a covered file changed since then, committed or not. The output names the files and the
commit. A `PASS` beside `STALE` describes the old code. Only after you have read the change against the
model's steps, record the new digest and commit it with the change:

```bash
scripts/formal-verify.sh --sync RecordsImport
```

## Run

```bash
scripts/formal-verify.sh RecordsImport                      # about 15 s
FORMAL_WORKERS=1 scripts/formal-verify.sh RecordsImport     # slower, with the shortest paths
```

| Report line | Meaning |
|---|---|
| `PASS RecordsImport` | The model of the code keeps every property. |
| `CAUGHT` | A mutant breaks its property, as it must. |
| `FAIL`, `MISSED` | A problem. Read the path before you change anything. |

## Properties

| Property | Rule | Harm if it breaks |
|---|---|---|
| `CopyHasItsOwnPicture` | A copy is kept only beside its own picture. | A trace compares a leak with the wrong picture, and can name a person for a photo that is not theirs. |
| `PersonStays` | Who a copy is for never changes. | A made-up file renames the person whom a trace names. |
| `LabelHasRecord` | A label is kept only with its record. | `lps records list` names a copy that nothing can trace. |
| `SaysWhatIsKept` | Import says the person that is kept. | The user believes that the copy is for somebody else. |

## Behavior constants

Each constant is one guard in the code. It is `TRUE` in the configuration that describes the code.

| Constant | Guard | Mutants without it |
|---|---|---|
| `PhotosAreLocked` | Choosing the photo id and writing under it is one step to other runs. | `photos-not-locked` |
| `HalvesAreCompared` | A photo that is kept with another picture does not take the copy. | `pictures-not-compared` |
| `FilesAreNeverReplaced` | A file that is here stays. | `file-replaced` |
| `RecordBeforeLabel` | A label is written only after its record. | `label-before-record` |
| `LabelIsReadBack` | A run says the label that is on disk, not the one it wanted. | `label-not-read-back` |

## Read a result

Read every result with the pstack `/statechart` skill. Give it `RecordsImport.tla` and the configuration you ran. For a broken
property it tells the shortest path in plain steps. For a pass it draws how the states follow each other.

Check each step of a path against the code. If a step cannot happen there, the model is wrong. If every step can,
write a Go test that fails, as `AGENTS.md` asks. Tests of the same rules are in `internal/cli/import_test.go` and `cmd/lps/import_e2e_test.go`.

## When the code changes

1. Run the model first, before you edit it.
2. Make the model describe the new code. A changed step edits its action. A removed guard sets its constant to
   `FALSE` in `RecordsImport.cfg`. If that equals a mutant, the change brings that bug back, so do not land it.
3. If `RecordsImport.cfg` fails, decide which side is wrong. Fix the code, or fix the model and say why in the commit.
4. For each bug you fix here, add a guard constant and a `mutant-` configuration that turns it off.
5. Never weaken a property or delete a mutant to get a pass.
6. Run `--sync`.

To see the check work, try this in a scratch copy: In `keepTrace`, do not take the photos lock. `--drift` prints `STALE`. Set `PhotosAreLocked` to
`FALSE` in `RecordsImport.cfg`, and the run prints `FAIL` on `CopyHasItsOwnPicture`.

After many changes that did not run this, use `/pstack:maintain-formal-verification-skill`.

## Limits

A pass holds for the modeled steps and bounds. It does not replace the Go tests.

- Two runs, three starts, two pictures, two people, two photo ids and one stop.
- A run waits 10 seconds for the photos lock and then goes on without it (`photosWait`), because a copy can be billed already. `mutant-limit-lock-times-out` shows what a suspended run can then cause.
- Not modeled: exports (their photos, copies and labels are kept in the same order, by the same calls), plain records, and a records key that opens only some files.
