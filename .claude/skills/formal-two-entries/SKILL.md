---
name: formal-two-entries
description: Use when changing how lps copy treats one copy that has several journal entries (made with and without --photo-key-from, with two records keys, or with --plain-record): FindCopy, AcquireCopy, unasked or Beside in internal/journal/copies.go, acquire and twoKeys in internal/journal/journal.go, or hasLabel in internal/cli/copy.go. Model-checks the TLA+ model TwoEntries and its mutants.
---

# Two entries of one copy

A TLA+ model, checked with TLC. TLC tries every order of the modeled steps within small bounds.
It follows two commands for one photo that have an entry each. One run of lps v0.6.0, which sees only the old folder, overlaps
with runs of this lps. A send can be refused, get lost on the way, lose its answer, or be killed.

Model: [`TwoEntries.tla`](../../../docs/formal-verification/models/TwoEntries/TwoEntries.tla). Its header maps every step to a function.
Shared rules: [`docs/formal-verification/README.md`](../../../docs/formal-verification/README.md).

## When to use

Run it before and after you change one of these files:

- `internal/cli/copy.go` (only the order of `FindCopy`, `hasLabel` and `AcquireCopy` matters here)
- `internal/journal/copies.go`
- `internal/journal/journal.go`

Use it also to answer "can X happen?". Write the question as an invariant in a scratch configuration.

## Coverage and sync

[`coverage.txt`](../../../docs/formal-verification/models/TwoEntries/coverage.txt) lists the files and holds a digest of them. The digest is
from when the model was last read against the code.

```bash
scripts/formal-verify.sh --drift TwoEntries   # no Java, under a second
```

`STALE` means that a covered file changed since then, committed or not. The output names the files and the
commit. A `PASS` beside `STALE` describes the old code. Only after you have read the change against the
model's steps, record the new digest and commit it with the change:

```bash
scripts/formal-verify.sh --sync TwoEntries
```

## Run

```bash
scripts/formal-verify.sh TwoEntries                      # about ten minutes
scripts/formal-verify.sh --run docs/formal-verification/models/TwoEntries/TwoEntries.tla \
  docs/formal-verification/models/TwoEntries/TwoEntries.cfg    # one configuration
```

| Report line | Meaning |
|---|---|
| `PASS TwoEntries` | With and without `--photo-key-from`, the model of the code keeps every property. |
| `PASS TwoEntries/env-...` | The same with two records keys, with `--plain-record`, with a copy for someone else, and with two runs of this lps at a time. |
| `CAUGHT` | A mutant breaks its property, as it must. |
| `FAIL`, `MISSED` | A problem. Read the path before you change anything. |

## The bug this model found

In lps v0.7.3, `--new-copy` replaced the entry of its own command, and lps forgot the key that was in it. The other command did
not know:

1. An old lps makes the copy with `--photo-key-from`. At the same time this lps makes it without. Neither sees the other's
   entry. The first request never arrives. The second is billed, and its answer is lost.
2. `lps copy --new-copy` runs without `--photo-key-from`. Its new key takes the place of the billed one, and its list has the
   key of step 1.
3. The command with `--photo-key-from` runs again. The only other entry lists its key, so lps does not ask. The API does not
   know that key and bills it.

Now `--new-copy` puts the replaced keys that still count in `Others` of the new entry (`Found.kept`): the last send, the ones
before it for as long as every later one waits for its answer, the newest one that made a copy, and each one that nobody was asked
about beside another send. The rest is dropped, so an entry does not grow with every copy. When the API refuses the new copy,
`Journal.update` brings the last send back, and a rerun is about that one. `mutant-new-copy-forgets` is the old behavior. The Go tests are `TestNewCopyDoesNotForgetAKeyThatNobodyWasAskedAbout` and
`TestARefusedNewCopyChangesNothing`.

The first version of that rule kept only the last send. Two runs with `--new-copy` that overlapped, and that the API refused
both, then left nothing of the billed send before them. The model did not show it, because one run of this lps was in it, and because
a refused `--new-copy` still counted as an agreement to pay. `env-two-runs` and `mutant-waiting-key-forgotten` have both.

`TestAnySequenceOfCopiesKeepsThePromises` in `internal/journal/sequences_test.go` checks the same properties on the code, with
random sequences, rotations and pauses of a day. After a change to `copies.go`, run more of them. A failure prints its steps:

```bash
LPS_SEQUENCES=1-10000 go test ./internal/journal -run AnySequence -parallel 32
```

## Properties

| Property | Rule | Harm if it breaks |
|---|---|---|
| `NoSecondBill` | A run without `--new-copy` that starts after a copy for this person was billed is not billed for another key, unless the user agreed to pay for both with a `--new-copy` that the API did not refuse. | The copy is billed twice, and nothing asked. |
| `FreeRerunIsKept` | lps asks about two keys only when neither was first sent in sight of the other. | A free rerun is refused, and the user pays again for a copy that they have paid for. |
| `MadeCopyIsNamed` | When an entry says that the same copy is there, and lps has not asked about it, lps names it, and does not ask or send an older key. A later `--new-copy` does not change that. | The user pays for a copy that they have. |

## Behavior constants

Each constant is one guard in the code. It is `TRUE` in the configurations that describe the code.

| Constant | Guard | Mutants without it |
|---|---|---|
| `UnsentAsks` | A copy that was not sent yet is refused beside an entry that may be the same copy. | `unsent-not-asked` |
| `TwoKeysAsk` | A copy that may be lost is asked about when its own entry has another key. | `own-keys-not-asked` |
| `EntriesAsk` | And when another entry may be the same copy. | `other-entry-not-asked`, which is lps v0.7.2 |
| `UnknownAsks` | An entry that does not open may be the same copy. | `other-records-key-not-asked` |
| `EveryKeyAsks` | All keys of the other entry count. | `only-first-key-asked` |
| `ListIsRead` | A key in `Beside` is not asked about. | `list-not-read` |
| `ListCountsBoth` | Nor is one whose own `Beside` has this key. | `list-one-way` |
| `ListHasAll` | `Beside` has the entries for other people too. | `list-leaves-out-others` |
| `ListHasEveryKey` | `Beside` has every key of an entry. | `list-first-key-only` |
| `MadeOneFirst` | A copy that is there is named before any question. | `question-before-copy` |
| `LastOneStays` | `--new-copy` keeps the send that counted before it. | `last-key-forgotten` |
| `WaitingStay` | And when that one has no answer yet, the ones before it too. | `waiting-key-forgotten`, with two runs at a time |
| `UnaskedStay` | And each one that nobody was asked about beside another send. | `unasked-key-forgotten` |
| `MadeOneStays` | And the newest one that made a copy. | `made-copy-forgotten`, which needs four keys |

`new-copy-forgets` turns off the last four, which is lps v0.7.3.

`AcquireCopy` also renews the list of a key that was only refused so far. No property fails without that, because `hasLabel` stops
such a run first. `TestAKeyThatWasRefusedKnowsWhatWasThereWhenItIsSent` checks it in the journal alone.

## Read a result

Read every result with the pstack `/statechart` skill. Give it `TwoEntries.tla` and the configuration you ran. For a broken
property it tells the shortest path in plain steps. The model has far more states than a chart can show, so for a pass
there is no picture.

Check each step of a path against the code. If a step cannot happen there, the model is wrong. If every step can,
write a Go test that fails, as `AGENTS.md` asks. Tests of the same rules are in `internal/journal/beside_test.go` and
`internal/cli/copy_state_test.go`.

## When the code changes

1. Run the model first, before you edit it.
2. Make the model describe the new code. A changed step edits its action. A removed guard sets its constant to
   `FALSE` in `TwoEntries.cfg`. If that equals a mutant, the change brings that bug back, so do not land it.
3. If a configuration of the code fails, decide which side is wrong. Fix the code, or fix the model and say why in the commit.
4. For each bug you fix here, add a guard constant and a `mutant-` configuration that turns it off.
5. Never weaken a property or delete a mutant to get a pass.
6. Run `--sync`.

To see the check work, try this in a scratch copy: in `FindCopy`, remove the loop over `beside`. `--drift` prints `STALE`. Set
`EntriesAsk` to `FALSE` in `TwoEntries.cfg`, and the run prints `FAIL` on `NoSecondBill`.

After many changes that did not run this, use `/pstack:maintain-formal-verification-skill`.

## Limits

A pass holds for the modeled steps and bounds. It does not replace the Go tests.

- Two commands at a time, three keys, one start of the old lps, and one run of this lps at a time beside it. `env-two-runs` has two, without the old lps and with one command. This lps can start as
  often as it likes until the keys run out. A run that waits for its answer and a run that was killed leave the same entry.
- An old lps that runs again after this one has moved its entries cannot see them, so it can bill a copy again. `FolderMove` has
  that limit too. Two runs that send at the same moment can both be billed.
- Some paths need four keys. After a change to `FindCopy`, `AcquireCopy` or `Journal.update`, also run `TwoEntries.cfg` with
  `MaxKeys = 4`. That takes about ten minutes.
- When a third `--new-copy` starts while the first one still waits and the second one's answer is lost, lps can forget the
  first one's outcome. Its copy and its record are there, and the user asked for each of them.
- The move of the old entries is one step here. `FolderMove` has its steps, and `MarkedCopy` has the records, the files and two runs for one entry.
- Every copy that was made has its record. After `lps records delete`, an entry that does not open can count as one that may be the same copy.
- Entries that lps v0.7.0 to v0.7.2 wrote have no list. lps can ask about them once more.
- Not modeled: the age of a key (`SigningKey` has it), starter workspaces, damaged entries, a rotation that makes one entry of
  two, and entries pruned after 30 days. Tests are in `internal/journal/beside_test.go`, `internal/journal/copies_test.go` and
  `internal/journal/merge_test.go`.
