------------------------------ MODULE FolderMove ------------------------------
(***************************************************************************)
(* The move of one file's journal entry from the cache folder of an lps    *)
(* before v0.7.0 to the state folder. Every new run finishes the move      *)
(* before it takes a key. One old run and two new ones can overlap, a run  *)
(* can be killed at any step, the power can go, an entry can be damaged,   *)
(* and a day can pass while a run waits.                                   *)
(*                                                                         *)
(* A tick is a day, as in SigningKey: a key first sent in an earlier tick  *)
(* is one that the API has forgotten and that no journal reuses.           *)
(*                                                                         *)
(* Code map (function names, because line numbers go stale):               *)
(*   was.old, was.claim  <id>.json and <id>.json.taken in the old folder   *)
(*   here              <id>.json in the state folder                       *)
(*   entry             type entry: key, exp = ExposedAt, pend = PendingAt, *)
(*                     touch = TouchedAt, bad = parse fails, rest = Others *)
(*   lockHere, lockWas copies.lock in each folder (journal.lockCopies)     *)
(*   Looks, Locks, LooksAgain                                              *)
(*                     Journal.takeOver (internal/journal/takeover.go)     *)
(*   Claims, Removes   Journal.takeAll: the rename, and the sync with the  *)
(*                     removal                                             *)
(*   Takes             Journal.take, and merge, with and before in         *)
(*                     copies.go                                           *)
(*   MoveFails         a MoveError, or --timeout, in cmd.journal           *)
(*                     (internal/cli/cli.go)                               *)
(*   GetsKey           Journal.Acquire, or FindCopy with AcquireCopy, both *)
(*                     under the lock, and the question of twoKeys         *)
(*   Sends, Records    sendBilled, and Journal.update with the Others that *)
(*                     come back after a refusal. SigningKey has the rest  *)
(*                     in full, with the retries                           *)
(*   Old...            the same functions in lps v0.6.0, where sign takes  *)
(*                     no lock and copy takes the one of the old folder    *)
(***************************************************************************)
EXTENDS Integers, Sequences, FiniteSets, TLC

CONSTANTS
  New, Old,            \* the processes of this lps that can overlap, and the one of lps v0.6.0
  MaxNewStarts, MaxOldStarts, MaxKeys, MaxTicks,
  MaxFaults,           \* kills, power cuts and damaged entries, together
  Commands,            \* "sign", "copy"
  SleepsAnywhere,      \* the computer can also sleep for a day between the last look at the old folder and the key
  \* Behavior constants: TRUE is the shipping code. Each mutant sets one FALSE.
  MoveComesFirst,      \* a run finishes the move before it takes a key
  FailedMoveStops,     \* when the move fails, nothing is sent
  EntryIsClaimed,      \* an entry gets another name before it is copied, and only that name is removed
  ClaimIsKept,         \* what a stopped run has claimed is moved before the next one is claimed
  MovesUntilEmpty,     \* the old folder is read again until nothing is left
  SyncedBeforeRemoved, \* the state folder is on the disk before the old entry is removed
  SentOneCounts,       \* of two entries, one that was never sent gives way
  NewerOneCounts,      \* of two that were sent, the older gives way
  MergeKeepsSends,     \* the entry that counts keeps the others, and the first send of a key that two entries have
  OtherComesBack,      \* a refusal that leaves the entry with no send puts the next of the others in its place
  TwoKeysAsk,          \* when the newest send may not have arrived and another key may be billed, nothing is sent
  DamagedStops,        \* a damaged entry never gives way, and never replaces one
  HereIsLocked,        \* no other run writes in the state folder during the move
  WasIsLocked,         \* no old lps copy chooses a key during the move
  OnlyEmptyRemoved     \* the old folder is removed only when it is empty

VARIABLES was, here, wasDisk, hereDisk, clutter, command, minted, givenUp, clock, now, srv, last, twice,
          run, lockHere, lockWas, news, olds, faults, again, overlap
folders == <<was, here, wasDisk, hereDisk, clutter>>
locks == <<lockHere, lockWas>>
bounds == <<news, olds, faults>>
api == <<srv, last, again, twice>>
keys == <<minted, givenUp>>
vars == <<folders, command, keys, clock, now, api, run, locks, bounds, overlap>>

Never == -1
Keys == 1..MaxKeys
Runs == New \cup {Old}
MaxClock == 1 + 2 * (MaxNewStarts + MaxOldStarts)
None == [key |-> 0, exp |-> Never, pend |-> Never, touch |-> 0, bad |-> FALSE, rest |-> <<>>]
Times == {Never} \cup 0..MaxTicks
Others == [key : Keys, exp : Times, pend : Times, touch : 0..MaxClock, bad : {FALSE}, rest : {<<>>}]
IsEntry(e) ==
  /\ [e EXCEPT !.rest = <<>>] \in [key : 0..MaxKeys, exp : Times, pend : Times, touch : 0..MaxClock, bad : BOOLEAN, rest : {<<>>}]
  /\ Len(e.rest) < MaxKeys /\ \A i \in DOMAIN e.rest : e.rest[i] \in Others
\* No lps v0.6.0 writes others.
IsFolder(w) == w.there \in BOOLEAN /\ IsEntry(w.old) /\ IsEntry(w.claim) /\ w.old.rest = <<>> /\ w.claim.rest = <<>>
Off == [pc |-> "off", key |-> 0, since |-> Never, seen |-> None, out |-> "none", asks |-> FALSE, saw |-> FALSE,
        found |-> 0, made |-> FALSE, paid |-> {}]
Steps == {"off", "look", "lock", "claim", "take", "replace", "remove", "look again", "remove folder", "key", "send", "record",
          "old find", "old read", "old link", "old replace", "old save", "old outcome", "old write"}

TypeOK ==
  /\ IsFolder(was) /\ IsEntry(here) /\ (\A w \in wasDisk : IsFolder(w)) /\ \A e \in hereDisk : IsEntry(e)
  /\ clutter \in BOOLEAN /\ command \in Commands /\ minted \in 0..MaxKeys /\ givenUp \in 0..MaxKeys /\ clock \in 0..MaxClock /\ now \in 0..MaxTicks
  /\ srv \in [Keys -> [n : 0..(MaxNewStarts + MaxOldStarts + 1), at : Times]]
  /\ run \in [Runs -> [pc : Steps, key : 0..MaxKeys, since : Times, seen : {run[r].seen : r \in Runs},
                       out : {"none", "clean", "unsure"}, asks : BOOLEAN, saw : BOOLEAN, found : 0..MaxKeys,
                       made : BOOLEAN, paid : SUBSET Keys]]
  /\ lockHere \in {0} \cup Runs /\ lockWas \in {0} \cup Runs
  /\ news \in 0..MaxNewStarts /\ olds \in 0..MaxOldStarts /\ faults \in 0..MaxFaults
  /\ last \in 0..MaxKeys /\ again \in BOOLEAN /\ twice \in BOOLEAN /\ overlap \in BOOLEAN

Is(e) == e.key # 0
\* entry.sent. A delivery sets exp too.
Sent(e) == Is(e) /\ ~e.bad /\ (e.exp # Never \/ e.pend # Never)
Settled(e) == [e EXCEPT !.exp = IF e.pend # Never /\ (e.exp = Never \/ e.pend < e.exp) THEN e.pend ELSE e.exp,
                        !.pend = Never]
\* With --new-key the user gives up every key made before. The code still keeps the send that the new key replaces, for the
\* case that the API refuses the new one. SigningKey and TwoEntries have that.
Wanted(k) == srv[k].n > 0 /\ k > givenUp
Aged(t) == t # Never /\ now - t >= 1
\* entry.before
Before(a, b) ==
  IF Sent(a) # Sent(b) THEN (IF SentOneCounts THEN Sent(a) ELSE a.touch > b.touch)
  ELSE NewerOneCounts /\ a.touch > b.touch
\* entry.with: e stays, and the other one has the same key.
Earliest(ts) == IF ts \ {Never} = {} THEN Never ELSE CHOOSE t \in ts \ {Never} : \A o \in ts \ {Never} : t <= o
With(e, other) == IF MergeKeepsSends /\ Sent(other) THEN [e EXCEPT !.exp = Earliest({e.exp, e.pend, other.exp, other.pend})] ELSE e
\* merge: one entry for each key, the one that counts first, and of the others those that were sent. An entry from the
\* old folder has no others.
Merged(from, to) ==
  LET all == <<[to EXCEPT !.rest = <<>>]>> \o to.rest
      one == IF \E i \in DOMAIN all : all[i].key = from.key
             THEN [i \in DOMAIN all |-> IF all[i].key # from.key THEN all[i]
                                       ELSE IF Before(from, all[i]) THEN With(from, all[i]) ELSE With(all[i], from)]
             ELSE Append(all, from)
      inOrder == SortSeq(one, Before)
  IN [inOrder[1] EXCEPT !.rest = IF MergeKeepsSends THEN SelectSeq(Tail(inOrder), Sent) ELSE <<>>]

\* The old folder is empty, or it has the file's entry: refused before it was billed, or billed with a lost answer.
Init ==
  /\ \E e \in {None, [None EXCEPT !.key = 1, !.touch = 1], [None EXCEPT !.key = 1, !.touch = 1, !.exp = 0]} :
       /\ was = [there |-> TRUE, old |-> e, claim |-> None]
       /\ last = (IF Sent(e) THEN 1 ELSE 0) /\ minted = e.key /\ givenUp = 0
       /\ srv = [k \in Keys |-> IF k = 1 /\ Sent(e) THEN [n |-> 1, at |-> 0] ELSE [n |-> 0, at |-> Never]]
  /\ here = None /\ wasDisk = {was} /\ hereDisk = {None} /\ clutter \in BOOLEAN /\ command \in Commands
  /\ clock = 1 /\ now = 0 /\ run = [r \in Runs |-> Off] /\ lockHere = 0 /\ lockWas = 0
  /\ news = 0 /\ olds = 0 /\ faults = 0 /\ again = FALSE /\ twice = FALSE /\ overlap = FALSE

Set(r, new) == run' = [run EXCEPT ![r] = new]
Go(r, step) == Set(r, [run[r] EXCEPT !.pc = step])
End(r) == Set(r, Off)
Free(lock, r) == IF lock = r THEN 0 ELSE lock
\* A change that is not on the disk yet. When the power goes, any state since the last sync can come back.
Was(w) == was' = w /\ wasDisk' = wasDisk \cup {w}
Here(e) == here' = e /\ hereDisk' = hereDisk \cup {e}
\* writeRaw ends with a sync of the folder.
WasSynced(w) == was' = w /\ wasDisk' = {w}
HereSynced(e) == here' = e /\ hereDisk' = {e}

(* ---- a run of this lps: the move ---- *)
NewStarts(r) ==
  /\ run[r].pc = "off" /\ news < MaxNewStarts /\ news' = news + 1
  /\ \E asks \in BOOLEAN :
       Set(r, [Off EXCEPT !.pc = IF MoveComesFirst THEN "look" ELSE "key", !.asks = asks,
                          !.saw = Sent(was.old) \/ Sent(was.claim) \/ Sent(here),
                          !.paid = IF asks THEN {} ELSE {k \in Keys : Wanted(k)}])
  /\ overlap' = (overlap \/ run[Old].pc # "off")
  /\ UNCHANGED <<folders, command, keys, clock, now, api, locks, olds, faults>>
Looks(r) ==
  /\ run[r].pc = "look" /\ Go(r, IF was.there THEN "lock" ELSE "key")
  /\ UNCHANGED <<folders, command, keys, clock, now, api, locks, bounds, overlap>>
\* Both locks, one after the other. Nobody who waits for one of them holds the other.
Locks(r) ==
  /\ run[r].pc = "lock" /\ (HereIsLocked => lockHere = 0)
  /\ IF ~was.there THEN Go(r, "key") /\ UNCHANGED locks \* another run has moved it all
     ELSE /\ WasIsLocked => lockWas = 0
          /\ Go(r, "claim")
          /\ lockHere' = (IF HereIsLocked THEN r ELSE lockHere) /\ lockWas' = (IF WasIsLocked THEN r ELSE lockWas)
  /\ UNCHANGED <<folders, command, keys, clock, now, api, bounds, overlap>>
Claims(r) == \* reads the folder. An entry that an old lps writes before the rename is the one that is claimed
  /\ run[r].pc = "claim"
  /\ IF ~Is(was.old) /\ ~Is(was.claim) THEN Go(r, "look again") /\ UNCHANGED <<was, wasDisk>>
     ELSE /\ Go(r, "take")
          /\ IF Is(was.old) /\ EntryIsClaimed /\ (ClaimIsKept => ~Is(was.claim))
             THEN Was([was EXCEPT !.claim = was.old, !.old = None]) ELSE UNCHANGED <<was, wasDisk>>
  /\ UNCHANGED <<here, hereDisk, clutter, command, keys, clock, now, api, locks, bounds, overlap>>
From == IF EntryIsClaimed THEN was.claim ELSE was.old
Unlocks(r) == lockHere' = Free(lockHere, r) /\ lockWas' = Free(lockWas, r)
\* The end of a run that may send nothing.
Fails(r) == (IF FailedMoveStops THEN End(r) ELSE Go(r, "key")) /\ Unlocks(r)
Takes(r) == \* a link, or a copy when the folders are on two disks
  LET one == Merged(From, here)
      Stays == UNCHANGED <<here, hereDisk>>
  IN
  /\ run[r].pc = "take"
  /\ IF ~Is(From) \/ From = here THEN Go(r, "remove") /\ Stays /\ UNCHANGED locks
     ELSE IF ~Is(here) THEN Go(r, "remove") /\ Here(From) /\ UNCHANGED locks
     ELSE IF DamagedStops /\ (From.bad \/ here.bad) THEN Fails(r) /\ Stays
     ELSE /\ UNCHANGED locks
          /\ IF one = here THEN Go(r, "remove") /\ Stays
             ELSE IF HereIsLocked THEN Go(r, "remove") /\ HereSynced(one)
             ELSE Set(r, [run[r] EXCEPT !.pc = "replace", !.seen = one]) /\ Stays
  /\ UNCHANGED <<was, wasDisk, clutter, command, keys, clock, now, api, bounds, overlap>>
Replaces(r) == \* only for the mutant without the lock: another run can write between the read and the rename
  /\ run[r].pc = "replace" /\ HereSynced(run[r].seen) /\ Set(r, [run[r] EXCEPT !.pc = "remove", !.seen = None])
  /\ UNCHANGED <<was, wasDisk, clutter, command, keys, clock, now, api, locks, bounds, overlap>>
Removes(r) == \* after a sync of the state folder
  /\ run[r].pc = "remove" /\ Go(r, IF MovesUntilEmpty THEN "claim" ELSE "look again")
  /\ here' = here /\ hereDisk' = (IF SyncedBeforeRemoved THEN {here} ELSE hereDisk)
  /\ Was(IF EntryIsClaimed THEN [was EXCEPT !.claim = None] ELSE [was EXCEPT !.old = None])
  /\ UNCHANGED <<clutter, command, keys, clock, now, api, locks, bounds, overlap>>
RemovesFolder(r) == Go(r, "key") /\ Unlocks(r) /\ Was([there |-> FALSE, old |-> None, claim |-> None])
\* While anything else is in the old folder, it stays.
LooksAgain(r) ==
  /\ run[r].pc = "look again"
  /\ IF clutter \/ Is(was.old) \/ Is(was.claim) THEN Go(r, "key") /\ Unlocks(r) /\ UNCHANGED <<was, wasDisk>>
     ELSE IF OnlyEmptyRemoved THEN RemovesFolder(r) ELSE Go(r, "remove folder") /\ UNCHANGED <<was, wasDisk, locks>>
  /\ UNCHANGED <<here, hereDisk, clutter, command, keys, clock, now, api, bounds, overlap>>
RemovesIt(r) == \* only for the mutant that also removes what an old lps has written since
  /\ run[r].pc = "remove folder" /\ RemovesFolder(r)
  /\ UNCHANGED <<here, hereDisk, clutter, command, keys, clock, now, api, bounds, overlap>>
Moving == {"look", "lock", "claim", "take", "remove", "look again"}
MoveFails(r) ==
  /\ run[r].pc \in Moving /\ Fails(r)
  /\ UNCHANGED <<folders, command, keys, clock, now, api, bounds, overlap>>

(* ---- a run of this lps: the key and the send ---- *)
Pending(k) == [None EXCEPT !.key = k, !.pend = now, !.touch = clock + 1]
Mints(r) ==
  /\ minted < MaxKeys /\ minted' = minted + 1 /\ givenUp' = (IF run[r].asks THEN minted ELSE givenUp) /\ clock' = clock + 1 /\ HereSynced(Pending(minted + 1))
  /\ Set(r, [run[r] EXCEPT !.pc = "send", !.key = minted + 1, !.since = now, !.made = TRUE])
GetsKey(r) ==
  LET e == Settled(here) IN
  /\ run[r].pc = "key" /\ lockHere = 0
  /\ IF run[r].asks \/ ~Is(here) THEN Mints(r)
     ELSE IF here.bad \/ Aged(e.exp) THEN End(r) /\ UNCHANGED <<here, hereDisk, keys, clock>>
     \* A key that was delivered is sent again. The model does not keep what lps knows of that, so any billed key may be.
     ELSE \/ TwoKeysAsk /\ Sent(here) /\ here.rest # <<>> /\ End(r) /\ UNCHANGED <<here, hereDisk, keys, clock>>
          \/ /\ TwoKeysAsk /\ Sent(here) /\ here.rest # <<>> => srv[e.key].n > 0
             /\ HereSynced([e EXCEPT !.pend = now, !.touch = clock + 1]) /\ clock' = clock + 1 /\ UNCHANGED keys
             /\ Set(r, [run[r] EXCEPT !.pc = "send", !.key = e.key, !.since = IF e.exp # Never THEN e.exp ELSE now])
  /\ UNCHANGED <<was, wasDisk, clutter, command, now, api, locks, bounds, overlap>>
\* The API bills a key when it does not know it, or has forgotten it. Otherwise the answer is a free replay.
Admits(r) ==
  LET k == run[r].key IN
  /\ last' = k
  /\ IF srv[k].n > 0 /\ ~Aged(srv[k].at) THEN UNCHANGED <<srv, again, twice>>
     ELSE
       /\ srv' = [srv EXCEPT ![k] = [n |-> @.n + 1, at |-> now]]
       /\ again' = (again \/ (r # Old /\ srv[k].n > 0))
       /\ twice' = (twice \/ \E paid \in run[r].paid : paid > givenUp)
Sends(r) ==
  LET next(out) == Set(r, [Off EXCEPT !.pc = IF r = Old THEN "old outcome" ELSE "record", !.key = run[r].key, !.out = out]) IN
  /\ run[r].pc = "send"
  /\ \/ next("clean") /\ UNCHANGED api                                  \* refused before admission
     \/ (r # Old => ~Aged(run[r].since)) /\ next("unsure") /\ Admits(r) \* delivered, or the answer is lost
  /\ UNCHANGED <<folders, command, keys, clock, now, locks, bounds, overlap>>
Change(e, out) == [(IF out = "clean" THEN [e EXCEPT !.pend = Never] ELSE Settled(e)) EXCEPT !.touch = clock + 1]
\* Journal.update: the entry of key k, which can be one of the others.
Updated(e, k, out) ==
  LET changed == IF e.key = k THEN Change(e, out)
                 ELSE [e EXCEPT !.rest = SelectSeq([i \in DOMAIN e.rest |-> IF e.rest[i].key = k THEN Change(e.rest[i], out) ELSE e.rest[i]], Sent)]
  IN IF ~Sent(changed) /\ changed.rest # <<>> /\ OtherComesBack
     THEN [Head(changed.rest) EXCEPT !.rest = Tail(changed.rest)] ELSE changed
HasKey(e, k) == ~e.bad /\ (e.key = k \/ \E i \in DOMAIN e.rest : e.rest[i].key = k)
Records(r) ==
  /\ run[r].pc = "record" /\ lockHere = 0 /\ End(r)
  /\ IF HasKey(here, run[r].key) THEN HereSynced(Updated(here, run[r].key, run[r].out)) /\ clock' = clock + 1
     ELSE UNCHANGED <<here, hereDisk, clock>>
  /\ UNCHANGED <<was, wasDisk, clutter, command, keys, now, api, locks, bounds, overlap>>

(* ---- a run of lps v0.6.0 ---- *)
OldStarts ==
  /\ run[Old].pc = "off" /\ olds < MaxOldStarts /\ olds' = olds + 1
  /\ \E asks \in BOOLEAN : Set(Old, [Off EXCEPT !.pc = IF command = "copy" THEN "old find" ELSE "old read", !.asks = asks])
  /\ IF was.there THEN UNCHANGED <<was, wasDisk>> ELSE Was([was EXCEPT !.there = TRUE])
  /\ overlap' = (overlap \/ \E r \in New : run[r].pc # "off")
  /\ UNCHANGED <<here, hereDisk, clutter, command, keys, clock, now, api, locks, news, faults>>
OldEnds == End(Old) /\ lockWas' = Free(lockWas, Old)
\* FindCopy: the lock, and which entry is this copy's. AcquireCopy then reads that entry again.
OldFinds ==
  /\ run[Old].pc = "old find" /\ lockWas = 0
  /\ IF ~was.there THEN End(Old) /\ UNCHANGED lockWas
     ELSE lockWas' = Old /\ Set(Old, [run[Old] EXCEPT !.pc = "old read", !.found = was.old.key])
  /\ UNCHANGED <<folders, command, keys, clock, now, api, lockHere, bounds, overlap>>
OldReads ==
  LET e == Settled(was.old) IN
  /\ run[Old].pc = "old read"
  /\ IF ~was.there THEN OldEnds /\ UNCHANGED clock
     ELSE IF run[Old].asks THEN Go(Old, "old replace") /\ UNCHANGED <<lockWas, clock>>
     ELSE IF ~Is(was.old) THEN Go(Old, "old link") /\ UNCHANGED <<lockWas, clock>>
     ELSE IF was.old.bad \/ Aged(e.exp) THEN OldEnds /\ UNCHANGED clock
     ELSE /\ clock' = clock + 1 /\ UNCHANGED lockWas
          /\ Set(Old, [run[Old] EXCEPT !.pc = "old save", !.key = e.key,
                                       !.seen = [e EXCEPT !.pend = now, !.touch = clock + 1]])
  /\ UNCHANGED <<folders, command, keys, now, api, lockHere, bounds, overlap>>
OldMints ==
  /\ minted < MaxKeys /\ minted' = minted + 1 /\ givenUp' = (IF run[Old].asks THEN minted ELSE givenUp) /\ clock' = clock + 1 /\ lockWas' = Free(lockWas, Old)
  /\ WasSynced([was EXCEPT !.old = Pending(minted + 1)])
  /\ Set(Old, [run[Old] EXCEPT !.pc = "send", !.key = minted + 1, !.made = TRUE])
OldLinks == \* fails when an entry is there. Without the folder it writes nothing and sends nothing
  /\ run[Old].pc = "old link"
  /\ IF ~was.there THEN OldEnds /\ UNCHANGED <<was, wasDisk, keys, clock>>
     ELSE IF Is(was.old) THEN Go(Old, "old read") /\ UNCHANGED <<was, wasDisk, keys, clock, lockWas>>
     ELSE OldMints
  /\ UNCHANGED <<here, hereDisk, clutter, command, now, api, lockHere, bounds, overlap>>
OldReplaces ==
  /\ run[Old].pc = "old replace"
  /\ IF was.there THEN OldMints ELSE OldEnds /\ UNCHANGED <<was, wasDisk, keys, clock>>
  /\ UNCHANGED <<here, hereDisk, clutter, command, now, api, lockHere, bounds, overlap>>
OldSaves ==
  /\ run[Old].pc = "old save"
  /\ IF ~was.there THEN OldEnds /\ UNCHANGED <<was, wasDisk>>
     ELSE /\ WasSynced([was EXCEPT !.old = run[Old].seen]) /\ lockWas' = Free(lockWas, Old)
          /\ Set(Old, [run[Old] EXCEPT !.pc = "send", !.seen = None])
  /\ UNCHANGED <<here, hereDisk, clutter, command, keys, clock, now, api, lockHere, bounds, overlap>>
OldReadsOutcome ==
  /\ run[Old].pc = "old outcome" /\ (command = "copy" => lockWas = 0)
  /\ IF ~Is(was.old) \/ was.old.bad THEN End(Old) /\ UNCHANGED lockWas
     ELSE /\ Set(Old, [run[Old] EXCEPT !.pc = "old write", !.seen = was.old])
          /\ lockWas' = IF command = "copy" THEN Old ELSE lockWas
  /\ UNCHANGED <<folders, command, keys, clock, now, api, lockHere, bounds, overlap>>
OldWritesOutcome ==
  /\ run[Old].pc = "old write" /\ OldEnds
  /\ IF was.there THEN WasSynced([was EXCEPT !.old = Change(run[Old].seen, run[Old].out)]) /\ clock' = clock + 1
     ELSE UNCHANGED <<was, wasDisk, clock>>
  /\ UNCHANGED <<here, hereDisk, clutter, command, keys, now, api, lockHere, bounds, overlap>>

(* ---- the environment ---- *)
Killed(r) ==
  /\ run[r].pc # "off" /\ faults < MaxFaults /\ faults' = faults + 1 /\ End(r) /\ Unlocks(r)
  /\ UNCHANGED <<folders, command, keys, clock, now, api, news, olds, overlap>>
PowerGoes ==
  /\ faults < MaxFaults /\ faults' = faults + 1 /\ run' = [r \in Runs |-> Off] /\ lockHere' = 0 /\ lockWas' = 0
  /\ was' \in wasDisk /\ here' \in hereDisk /\ wasDisk' = {was'} /\ hereDisk' = {here'}
  /\ last' = (IF was' = was THEN last ELSE 0) \* an entry that was moved can be back
  /\ UNCHANGED <<clutter, command, keys, clock, now, srv, again, twice, news, olds, overlap>>
Bad(e) == [None EXCEPT !.key = e.key, !.bad = TRUE]
Damaged ==
  /\ faults < MaxFaults /\ faults' = faults + 1
  /\ \/ Is(was.old) /\ WasSynced([was EXCEPT !.old = Bad(was.old)]) /\ UNCHANGED <<here, hereDisk>>
     \/ Is(here) /\ HereSynced(Bad(here)) /\ UNCHANGED <<was, wasDisk>>
  /\ UNCHANGED <<clutter, command, keys, clock, now, api, run, locks, news, olds, overlap>>
\* The steps from the first look into the old folder to the key take milliseconds. The waits for a lock and the API do not.
DayPasses ==
  /\ now < MaxTicks /\ now' = now + 1
  /\ SleepsAnywhere \/ \A r \in New : run[r].pc \in {"off", "look", "lock", "send", "record"}
  /\ wasDisk' = {was} /\ hereDisk' = {here} \* the system has long written everything
  /\ UNCHANGED <<was, here, clutter, command, keys, clock, api, run, locks, bounds, overlap>>

Next ==
  \/ DayPasses \/ PowerGoes \/ Damaged \/ OldStarts \/ OldFinds \/ OldReads \/ OldLinks \/ OldReplaces \/ OldSaves
  \/ OldReadsOutcome \/ OldWritesOutcome \/ Sends(Old) \/ Killed(Old)
  \/ \E r \in New :
       \/ NewStarts(r) \/ Looks(r) \/ Locks(r) \/ Claims(r) \/ Takes(r) \/ Replaces(r)
       \/ Removes(r) \/ LooksAgain(r) \/ RemovesIt(r) \/ MoveFails(r) \/ GetsKey(r) \/ Sends(r)
       \/ Records(r) \/ Killed(r)
Spec == Init /\ [][Next]_vars

(* ---- fewer states, the same behavior ---- *)
\* Only the order of the touch times counts, and what is on the disk counts only while the power can still go.
Touches ==
  LET In(w) == {w.old.touch, w.claim.touch}
      Of(e) == {e.touch} \cup {e.rest[i].touch : i \in DOMAIN e.rest}
  IN
  In(was) \cup Of(here) \cup (UNION {Of(run[r].seen) : r \in Runs}) \cup {0}
  \cup (IF faults < MaxFaults THEN (UNION {In(w) : w \in wasDisk}) \cup UNION {Of(e) : e \in hereDisk} ELSE {})
Relevant ==
  LET ts == Touches
      N(t) == Cardinality({o \in ts : o < t})
      E(e) == [e EXCEPT !.touch = N(@), !.rest = IF @ = <<>> THEN @ ELSE [i \in DOMAIN @ |-> [@[i] EXCEPT !.touch = N(@)]]]
      W(w) == [w EXCEPT !.old = E(w.old), !.claim = E(w.claim)]
  IN <<W(was), E(here), IF faults < MaxFaults THEN <<{W(w) : w \in wasDisk}, {E(e) : e \in hereDisk}>> ELSE <<>>,
       clutter, IF olds < MaxOldStarts \/ run[Old].pc # "off" THEN command ELSE "", keys, now, api, [r \in Runs |-> [run[r] EXCEPT !.seen = E(run[r].seen)]], locks, bounds, overlap>>
NewRunsAreAlike == Permutations(New)

(* ---- what the user is promised ---- *)
Places == {was.old, was.claim, here}
\* Once a file was billed, an entry in one of the folders says so, or a damaged one stops every run. One of the others
\* does not count, because a run does not look at them.
\* Harm: a later run takes the file for unsent.
BilledFileIsKnown == (\E k \in Keys : Wanted(k)) => \E e \in Places : Sent(e) \/ e.bad
\* A new run makes a key without --new-key only when no entry said "may be billed" as it started.
\* Harm: a second signature is billed, and nobody asked for it.
NewRunFindsKey == \A r \in New : run[r].made => run[r].asks \/ ~run[r].saw
\* No new run is billed for a key that was billed before. Harm: the user pays twice, and nothing told them.
KeyIsChargedOnce == ~again
\* A run without --new-key that starts after the file was billed is not billed, unless it was given up since.
\* Harm: the file is billed a second time, under another key, and nothing asked.
NoSecondBill == ~twice
\* When no old run overlaps a new one and no power cut brought back an entry that was moved, the key that the API admitted last can be found, whether it was billed or
\* replayed. Harm: the newest signature is billed and cannot be fetched again.
LastSentIsKept == ~overlap /\ last > givenUp => \E e \in Places : e.bad \/ (Sent(e) /\ e.key >= last)
\* When no old run overlaps it, a run takes its key only with everything moved.
\* Harm: it can choose an older key than the one that was sent last.
MoveIsComplete == ~overlap => \A r \in New : run[r].pc = "send" => ~Is(was.old) /\ ~Is(was.claim)
\* An old copy that had found its key sends that key. Harm: a second copy is billed, and nobody asked for it.
OldCopyKeepsKey == run[Old].made => run[Old].asks \/ run[Old].found = 0
\* Not promised, for mutant-limit-old-lps-after-move: an old run makes a key without --new-key only for a file that
\* was not billed. It cannot see the state folder.
OldRunFindsKey == run[Old].made /\ ~run[Old].asks => \A k \in Keys : Wanted(k) => k = run[Old].key
=============================================================================
