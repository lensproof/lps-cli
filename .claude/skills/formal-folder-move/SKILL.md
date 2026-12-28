---
name: formal-folder-move
description: Use when changing how lps moves its Idempotency-Keys out of the cache folder of an lps before v0.7.0: internal/journal/takeover.go, merge, entry.before or lockCopies in internal/journal/copies.go, Journal.update in internal/journal/journal.go, or cmd.journal and stateDir in internal/cli/cli.go. Model-checks the TLA+ model FolderMove and its mutants.
---

# Folder move model

A TLA+ model, checked with TLC. TLC tries every order of the modeled steps within small bounds.
It follows the entry of one file from the old folder to the state folder, while one run of lps v0.6.0 and two runs of this lps overlap. Any run can be killed, the power can go, an entry can be damaged, and a day can pass.

Model: [`FolderMove.tla`](../../../docs/formal-verification/models/FolderMove/FolderMove.tla). Its header maps every step to a function.
Shared rules: [`docs/formal-verification/README.md`](../../../docs/formal-verification/README.md).

## When to use

Run it before and after you change one of these files:

- `internal/cli/cli.go` (only `cmd.journal`, `noJournal` and `stateDir` matter here)
- `internal/journal/copies.go`
- `internal/journal/journal.go`
- `internal/journal/takeover.go`

Use it also to answer "can X happen?". Write the question as an invariant in a scratch configuration.

## Coverage and sync

[`coverage.txt`](../../../docs/formal-verification/models/FolderMove/coverage.txt) lists the files and holds a digest of them. The digest is
from when the model was last read against the code.

```bash
scripts/formal-verify.sh --drift FolderMove   # no Java, under a second
```

`STALE` means that a covered file changed since then, committed or not. The output names the files and the
commit. A `PASS` beside `STALE` describes the old code. Only after you have read the change against the
model's steps, record the new digest and commit it with the change:

```bash
scripts/formal-verify.sh --sync FolderMove
```

## Run

```bash
scripts/formal-verify.sh FolderMove                      # five to seven minutes
scripts/formal-verify.sh --run docs/formal-verification/models/FolderMove/FolderMove.tla \
  docs/formal-verification/models/FolderMove/FolderMove.cfg    # only the code as it is, about a minute
```

| Report line | Meaning |
|---|---|
| `PASS FolderMove` | The model of the code keeps every property. |
| `CAUGHT` | A mutant breaks its property, as it must. |
| `FAIL`, `MISSED` | A problem. Read the path before you change anything. |

## The bug this model found

`Journal.take` in lps v0.7.0 kept the newer of two sent entries whole and dropped the other, with what only that one knew.
The file could then be billed again without a question. It needed v0.6.0 and v0.7.0 on the same file at the same time. There were
three ways:

1. The entry that stayed belonged to a send in flight, with another key. That send was refused, so its key counted as
   never billed, and nothing named the key that was billed.
2. Both entries had the same key, and only the old lps was billed for it. The send of the new lps was refused, and the
   key counted as never billed. A day later it was sent again.
3. Both had the same key, first sent on different days. The later day stayed, so an old key counted as a fresh one. This
   also needed a power cut that brought back the old entry.

`merge` in `internal/journal/copies.go` now keeps what both entries know, and `Journal.update` puts the next of the `Others` in
place of an entry that a refusal leaves with no send. `mutant-merge-forgets-send` and `mutant-other-stays-behind` bring the
bug back. `internal/journal/merge_test.go` has a test for each way.

lps v0.7.1 left one case open. The newest send never arrived or was refused, and lps could not record that, because the run was killed
or the lock was not free. The next run sent that key again without a question, and it was billed beside the older one.
`Journal.acquire` now asks (`twoKeys` in `internal/journal/journal.go`). `mutant-two-keys-not-asked` brings that back.

## Properties

| Property | Rule | Harm if it breaks |
|---|---|---|
| `BilledFileIsKnown` | Once a file was billed, an entry in one of the folders says that it may be (not only one of its `Others`), or a damaged one stops every run. | A later run takes the file for unsent, and it is billed again. |
| `NewRunFindsKey` | A run makes a key without `--new-key` only when no entry said "may be billed" as it started. | A second signature is billed, and nobody asked for it. |
| `KeyIsChargedOnce` | This lps is never billed for a key that was billed before. | The user pays twice, and nothing told them. |
| `NoSecondBill` | A run without `--new-key` that starts after the file was billed is not billed, unless that key was given up since. | The file is billed again under another key, and nothing asked. |
| `LastSentIsKept` | The key that the API admitted last can be found. | The newest signature is billed and cannot be fetched again. |
| `MoveIsComplete` | A run takes its key only with everything moved. | It can choose an older key than the last one. |
| `OldCopyKeepsKey` | An old `lps copy` that had found its key sends that key. | A second copy is billed, and nobody asked for it. |

`LastSentIsKept` and `MoveIsComplete` are promised only when no old run overlaps a new one.

## Behavior constants

Each constant is one guard in the code. It is `TRUE` in the configuration that describes the code.

| Constant | Guard | Mutants without it |
|---|---|---|
| `MoveComesFirst` | A run finishes the move before it takes a key. | `key-before-move` |
| `FailedMoveStops` | When the move fails, nothing is sent. | `failed-move-passed-over` |
| `EntryIsClaimed` | An entry gets the name `.taken` before it is copied, and only that name is removed. | `removed-by-its-own-name` |
| `ClaimIsKept` | What a stopped run has claimed is moved before the next one is claimed. | `claim-overwritten` |
| `MovesUntilEmpty` | The old folder is read again until nothing is left. | `one-pass` |
| `SyncedBeforeRemoved` | The state folder is on the disk before the old entry is removed. | `removed-before-sync` |
| `SentOneCounts` | An entry that was never sent gives way to one that was. | `newer-entry-counts` |
| `NewerOneCounts` | Of two that were sent, the older gives way. | `older-entry-counts` |
| `MergeKeepsSends` | The entry that counts keeps the others, and the first send of a key that both have. | `merge-forgets-send` |
| `OtherComesBack` | A refusal that leaves the entry with no send puts the next of the others in its place. | `other-stays-behind` |
| `TwoKeysAsk` | When the newest send may not have arrived and another key may be billed, lps asks. | `two-keys-not-asked` |
| `DamagedStops` | A damaged entry never gives way, and never replaces one. | `damaged-gives-way` |
| `HereIsLocked` | No other run writes in the state folder during the move. | `state-folder-not-locked` |
| `WasIsLocked` | No old `lps copy` chooses a key during the move. | `old-folder-not-locked` |
| `OnlyEmptyRemoved` | The old folder is removed only when it is empty. | `folder-removed-with-entry` |

## Read a result

Read every result with the pstack `/statechart` skill. Give it `FolderMove.tla` and the configuration you ran. For a broken
property it tells the shortest path in plain steps. The model has far more states than a chart can show, so for a pass
there is no picture.

Check each step of a path against the code. If a step cannot happen there, the model is wrong. If every step can,
write a Go test that fails, as `AGENTS.md` asks. Tests of the same rules are in `internal/journal/takeover_test.go` and
`internal/cli/state_dir_test.go`.

## When the code changes

1. Run the model first, before you edit it.
2. Make the model describe the new code. A changed step edits its action. A removed guard sets its constant to
   `FALSE` in `FolderMove.cfg`. If that equals a mutant, the change brings that bug back, so do not land it.
3. If `FolderMove.cfg` fails, decide which side is wrong. Fix the code, or fix the model and say why in the commit.
4. For each bug you fix here, add a guard constant and a `mutant-` configuration that turns it off.
5. Never weaken a property or delete a mutant to get a pass.
6. Run `--sync`.

To see the check work, try this in a scratch copy: in `takeAll`, remove the entry without the rename to `.taken`. `--drift`
prints `STALE`. Set `EntryIsClaimed` to `FALSE` in `FolderMove.cfg`, and the run prints `FAIL` on `BilledFileIsKnown`.

After many changes that did not run this, use `/pstack:maintain-formal-verification-skill`.

## Limits

A pass holds for the modeled steps and bounds. It does not replace the Go tests.

- One file, one start of the old lps, two starts of this one, three keys, one day, and one mishap: a kill, a power cut or
  a damaged entry.
- An old lps that takes a key after the move cannot see the state folder, so it can bill a file again.
  `mutant-limit-old-lps-after-move` shows it. The release notes of v0.7.0 say to update every lps on a computer.
- lps v0.7.0 is not in the model. It reads an entry that has `Others`, but drops them when it writes that entry, so a file
  can be billed again.
- `Records` waits for the lock. `Journal.update` waits ten seconds. After that it writes an outcome that says "may be billed"
  without the lock, and leaves out a refusal.
- The computer is assumed not to sleep for a day in the milliseconds between the last look at the old folder and the
  key. `mutant-limit-sleep-during-move` shows what happens if it does while an old lps writes.
- A power cut can bring back an entry that was moved. If the old lps then sends it and is refused, its entry is the
  newer one, and it goes before a key that was made since. `LastSentIsKept` leaves that out.
- The question of `twoKeys` leaves the choice to the user. `--idempotency-key` with a key that was never billed is a new, billed
  request, and it does not change the entry, so the next run asks again. That flag is not in the model.
- After ten seconds without the lock, `Journal.update` reads, changes and writes the entry all the same. A move that ends
  between that read and that write loses the `Others`, and the next run then sends the newest key without a question.
- When the answer came and the file could not be written, the entry says only "may be billed". With two keys, lps then
  asks, although a replay of the newest one is free.
- An old `lps copy` without `--photo-key-from` and this one with it, or the other way round, have two entries for one copy.
  So do an old and a new one with two different records keys. `FindCopy` does not merge them, and the model has one entry.
  Each entry lists in `Beside` the other sent keys of the photo that lps saw when it first sent its own. `FindCopy` asks when
  neither entry lists the other, and `acquire` does not ask about a listed key in `Others` (`unasked`). Tests are in `internal/journal/beside_test.go`.
- When the newest key was delivered, lps sends it again for its free replay. The model does not keep what lps knows of a
  delivery, so there any billed key can be sent or asked about.
- A lost answer counts as billed. Each run sends once. `SigningKey` has the retries, the starter workspaces, and requests
  that never arrived.
- An old copy that makes a key gives its entry a random name, so in the code the two entries of a copy meet in `FindCopy` and
  not in `take`. Both use `merge`, and the model has one step for them.
- Not modeled: `.approved` markers, entries pruned after 30 days, two names for one folder, a folder that others can
  write, `LPS_STATE_DIR` (nothing is moved then), and an old copy that waits for the lock file while it is removed. Tests are in
  `internal/journal/takeover_test.go`.
