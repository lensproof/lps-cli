# Formal verification

TLA+ models of the lps state machines in which a bad order of steps costs money or a record. Tests check the orders
that someone thought of. TLC checks every order within the bounds of each model. Each model has one skill, which says
when to run it, what it covers and what it leaves out.

| Model | Skill | Properties |
|---|---|---|
| [`SigningKey`](models/SigningKey/SigningKey.tla) | [`formal-signing-key`](../../.claude/skills/formal-signing-key/SKILL.md) | `KeyIsChargedOnce`, `BilledKeyIsKnown`, `UnsentMeansUnbilled`, `NewestKeyIsKept`, `KeysAreAsked`, `SecondBillIsAsked` |
| [`MarkedCopy`](models/MarkedCopy/MarkedCopy.tla) | [`formal-marked-copy`](../../.claude/skills/formal-marked-copy/SKILL.md) | `WrittenCopyIsTraceable`, `KeyIsChargedOnce`, `CopiesAreAsked`, `OnePhotoKey` |
| [`RecordsRotation`](models/RecordsRotation/RecordsRotation.tla) | [`formal-records-rotation`](../../.claude/skills/formal-records-rotation/SKILL.md) | `EveryFileIsWhole`, `BilledCopyIsKept`, `NewKeyOpensAll`, `NewKeyOpensEntry`, `DoneIsTrue`, `RerunSucceeds` |
| [`RecordsImport`](models/RecordsImport/RecordsImport.tla) | [`formal-records-import`](../../.claude/skills/formal-records-import/SKILL.md) | `CopyHasItsOwnPicture`, `PersonStays`, `LabelHasRecord`, `SaysWhatIsKept` |
| [`FolderMove`](models/FolderMove/FolderMove.tla) | [`formal-folder-move`](../../.claude/skills/formal-folder-move/SKILL.md) | `BilledFileIsKnown`, `NewRunFindsKey`, `KeyIsChargedOnce`, `NoSecondBill`, `LastSentIsKept`, `MoveIsComplete`, `OldCopyKeepsKey` |
| [`TwoEntries`](models/TwoEntries/TwoEntries.tla) | [`formal-two-entries`](../../.claude/skills/formal-two-entries/SKILL.md) | `NoSecondBill`, `FreeRerunIsKept`, `MadeCopyIsNamed` |

`lps trace` and `lps login` have no model. A trace changes nothing on disk, and login has one saved key. `lps records
save` and `delete --remote` have none either: they send whole records in order, and the API keeps the state.
The charts of the user's flows are in [`statecharts/`](statecharts/README.md).

## Run

```bash
scripts/formal-verify.sh                 # every model, one after another
scripts/formal-verify.sh SigningKey      # one model. Several can run at once in separate shells
scripts/formal-verify.sh --drift         # only: did covered code change? No Java
scripts/formal-verify.sh --list
scripts/formal-verify.sh --run SPEC.tla CFG    # one scratch configuration
```

It needs Java 11 or later (`JAVA`, `PATH`, or Homebrew's `openjdk`). It downloads TLC 1.8.0 once to
`~/.cache/lens-formal/` and checks its SHA-256. It is not part of `scripts/check.sh` or CI.

Exit 0: all as expected. Exit 1: a `FAIL` or `MISSED`. Exit 3: only `STALE`. Exit 1 hides exit 3, so read the lines.

## Configurations

| File | What it is | TLC must report |
|---|---|---|
| `<Model>.cfg` | The code as it is | no violation (`PASS`) |
| `<Model>.env-*.cfg` | The same code in another setting | no violation (`PASS`) |
| `<Model>.mutant-*.cfg` | One guard removed | a violation (`CAUGHT`) |
| `<Model>.mutant-limit-*.cfg` | A limit that the code accepts and says why | a violation (`CAUGHT`) |
| `<Model>.finding-*.cfg` | An open defect | a violation (`FINDING`) |

When a finding is fixed, make its guard a constant that is `TRUE` in `<Model>.cfg`, and turn the `finding-` file into a
`mutant-` file. Scratch files (`*Scratch*`) are ignored by git.

## Rules

- One step of a model is one step that other runs cannot get between: a rename, a link, a request, or work under a lock.
- Name functions in a model's code map, not line numbers.
- State a property over what the user pays, keeps or is told.
- A pass counts only if each step can happen. Run TLC with `-coverage 1` after you edit an action. Only `SavesCopy`,
  `RotateTears`, `EarlyLabel`, `Replaces` and `RemovesIt` never happen in the main configurations, because they belong to
  mutants.
- When a path needs unlikely timing, name the assumption as a constant. Do not add a silent guard.
- A finding stays a finding until the code is fixed. Reproduce it with a test or the binary first.

## Findings

| Model | Finding | State |
|---|---|---|
| SigningKey | After the API refused `lps sign --new-key`, the next run sent the new key without a question, beside a file that may have been billed (`mutant-replaced-send-forgotten`) | fixed after v0.7.3 |
| SigningKey | A signature made with `--idempotency-key` was not in the journal, so the next run could be billed for the same file without a question (`mutant-chosen-key-not-recorded`) | fixed after v0.7.3 |
| SigningKey | In the first version of that fix, a key given with `--idempotency-key` took the place of the file's key also when the API refused it or its run was killed. The next run could be billed for it beside a file that was there (`mutant-chosen-key-takes-over`, `mutant-killed-choice-not-asked`). A review found it, and the model did not have the rule yet | never released |
| SigningKey | After a killed run with `--idempotency-key`, a later choice of the same key did not count. The next plain run was billed for a key from `--new-key`, beside the file that the choice had brought (`mutant-last-choice-does-not-count`). A review found it: the model took an agreement to pay as one for good | never released |
| TwoEntries | After an old lps and this one made one copy in two ways at the same time and both were lost, `--new-copy` for one of them made lps forget a key that may be billed. The other command then sent its key without a question. After a refused `--new-copy` it could also hide a copy that was made | fixed after v0.7.3, `new-copy-forgets` |
| TwoEntries | When a copy may have been lost and another entry could be the same copy, the next run sent its key without a question, and the copy could be billed twice | fixed after v0.7.2, `other-entry-not-asked` |
| FolderMove | When an entry held two sent keys and the newer send had never arrived, the next run sent the newer key without a question, and the file could be billed twice | fixed after v0.7.1, `two-keys-not-asked` |
| FolderMove | When the old folder and the state folder both had a sent entry for a file, the older one gave way with what only it knew. A billed key could then count as never billed, when v0.6.0 and v0.7.0 had the same file at the same time | fixed after v0.7.0, `merge-forgets-send` and `other-stays-behind` |
| RecordsRotation | A copy made with the old key after rotate had ended kept its record under the old key (`mutant-old-key-after-rotate`) | fixed 2026-12-28 |
| RecordsRotation | After a rotation stopped half way and went on to a third key, the first key was never noted as replaced. A copy with it was billed and did not trace with the new key (`mutant-third-key-stops-note`) | fixed 2026-12-28 |
| SigningKey | A run recorded how its send ended on the key of another run (`mutant-outcome-on-another-key`) | fixed 2026-12-27 |
| SigningKey | Two runs wrote the entry over each other (`mutant-journal-unlocked`, `mutant-newest-key-overwritten`) | fixed 2026-12-27 |
| SigningKey | After a day of sleep, a retry or a first send went out with a key that the API had forgotten (`mutant-retry-with-old-key`, `mutant-retry-forgets-other-runs`, `mutant-first-send-with-old-key`) | fixed 2026-12-27 |
