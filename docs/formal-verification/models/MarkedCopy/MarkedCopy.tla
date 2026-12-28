------------------------------ MODULE MarkedCopy ------------------------------
(***************************************************************************)
(* lps copy of one photo, for each person in Labels. A run finds the       *)
(* photo's key, finds or makes the copy's journal entry, sends, keeps the  *)
(* trace record, the index and the label, and only then writes the photo.  *)
(* Two runs can overlap, a run can die at any step, an answer can be lost, *)
(* and the disk can refuse any write.                                      *)
(*                                                                         *)
(* Code map (function names, because line numbers go stale):               *)
(*   ent[l]            the journal entry of the copy for l: its key, sent  *)
(*                     = "no", "maybe" (pending or exposed), done = Once   *)
(*                     and DeliveredAt, rest = Others                      *)
(*   made[c]           copy c as the API made it: for whom, with which     *)
(*                     photo key, and which of its parts are on disk       *)
(*   index             the photo keys that Store.Lookup finds for the file *)
(*   photoLock         Store.Lock on the file's SHA-256                    *)
(*   FindsPhoto        runCopy: Store.Lock, findPhotoKey, and the early    *)
(*                     unlock when the key is on disk                      *)
(*   FindsCopy, SavesCopy                                                  *)
(*                     Journal.FindCopy, hasLabel, Journal.AcquireCopy     *)
(*                     under the lock on copies                            *)
(*   Refused, Answered, AnswerLost                                         *)
(*                     sendBilled. Ages and retries are in SigningKey      *)
(*   KeepsRecord, KeepsIndex, KeepsLabel                                   *)
(*                     keepRecord: keepTrace, Store.SetIndex, keepLabel    *)
(*   WritesPhoto       pendingOutput.commit                                *)
(*   NotesDelivery     Journal.DeliveredCopy                               *)
(*   DiskFails         the branches that call Journal.Outcome(true)        *)
(*   JournalForgets    Journal.prune, 30 days after a delivery             *)
(* The store lock that keeps lps records rotate out is in RecordsRotation. *)
(***************************************************************************)
EXTENDS Integers, FiniteSets, Sequences

CONSTANTS
  Runs, Labels, MaxStarts, MaxKeys, MaxCopies, MaxCrashes,
  Workspaces,
  \* Behavior constants: TRUE is the shipping code. Each mutant sets one FALSE.
  PhotoIsLocked,       \* a second copy of a new photo waits for the first one's photo key
  CopiesAreLocked,     \* finding a copy's entry and marking it pending is one step
  RecordBeforePhoto,   \* the record, the index and the label are kept before the photo is written
  LabelIsChecked,      \* a person who has a kept copy is not given another unasked
  FailureKeepsKey,     \* a copy that was billed and not written keeps its key for the rerun
  WorkspaceAskedFirst  \* a key that may be billed is sent again only for an approved workspace

VARIABLES ent, minted, made, copies, index, charges, replayed, asks, ws, run, photoLock, starts, crashes
vars == <<ent, minted, made, copies, index, charges, replayed, asks, ws, run, photoLock, starts, crashes>>

NoEntry == [key |-> 0, sent |-> "no", done |-> FALSE, rest |-> <<>>]
NoCopy == [for |-> "", pk |-> 0, record |-> FALSE, label |-> FALSE, photo |-> FALSE]
Off == [pc |-> "off", for |-> "", new |-> FALSE, pk |-> 0, key |-> 0, exposed |-> FALSE, copy |-> 0]
Keys == 1..MaxKeys

Init ==
  /\ ent = [l \in Labels |-> NoEntry] /\ minted = 0 /\ made = [c \in 1..MaxCopies |-> NoCopy] /\ copies = 0
  /\ index = {} /\ charges = [k \in Keys |-> 0] /\ replayed = {} /\ asks = [l \in Labels |-> 0]
  /\ ws \in Workspaces /\ run = [r \in Runs |-> Off] /\ photoLock = 0 /\ starts = 0 /\ crashes = 0

Set(r, new) == run' = [run EXCEPT ![r] = new]
Go(r, step) == Set(r, [run[r] EXCEPT !.pc = step])
End(r) == Set(r, Off) /\ photoLock' = IF photoLock = r THEN 0 ELSE photoLock
Me(r) == run[r].for

YouAsk(r) ==
  /\ run[r].pc = "off" /\ starts < MaxStarts /\ starts' = starts + 1
  /\ \E l \in Labels, new \in BOOLEAN :
       /\ new => asks[l] > 0
       /\ asks' = [asks EXCEPT ![l] = IF new \/ @ = 0 THEN @ + 1 ELSE @]
       /\ Set(r, [Off EXCEPT !.pc = "photo", !.for = l, !.new = new])
  /\ UNCHANGED <<ent, minted, made, copies, index, charges, replayed, ws, photoLock, crashes>>

FindsPhoto(r) ==
  /\ run[r].pc = "photo" /\ (PhotoIsLocked => photoLock = 0)
  /\ IF Cardinality(index) > 1 THEN End(r) \* photo_key_conflict
     ELSE LET pk == IF index = {} THEN 0 ELSE CHOOSE k \in index : TRUE IN
          /\ Set(r, [run[r] EXCEPT !.pc = "find", !.pk = pk])
          /\ photoLock' = IF PhotoIsLocked /\ pk = 0 THEN r ELSE photoLock
  /\ UNCHANGED <<ent, minted, made, copies, index, charges, replayed, asks, ws, starts, crashes>>

HasLabel(l) == \E c \in 1..copies : made[c].for = l /\ made[c].label
\* The key the run will send, or 0 when it is refused.
Choice(r) ==
  LET e == ent[Me(r)] IN
  CASE run[r].new -> minted + 1
    [] LabelIsChecked /\ e.sent = "no" /\ HasLabel(Me(r)) -> 0
    [] e.done -> 0
    [] e.key = 0 -> minted + 1
    [] OTHER -> e.key
\* Found.kept, for a copy with one entry: the last send, and the newest one that made a copy. The code keeps more, and TwoEntries has the whole rule.
Kept(e) ==
  LET all == <<[e EXCEPT !.rest = <<>>]>> \o e.rest
      done == SelectSeq(all, LAMBDA o : o.done)
  IN SelectSeq(all, LAMBDA o : o.sent = "maybe" /\ (o.key = e.key \/ (done # <<>> /\ o.key = done[1].key)))
Saves(r, key, exposed) ==
  /\ key \in Keys /\ minted' = IF key > minted THEN key ELSE minted
  /\ ent' = [ent EXCEPT ![Me(r)] = [key |-> key, sent |-> "maybe", done |-> FALSE,
                                     rest |-> IF run[r].new THEN Kept(@) ELSE IF key = @.key THEN @.rest ELSE <<>>]]
  /\ Set(r, [run[r] EXCEPT !.pc = IF exposed THEN "ask" ELSE "send", !.key = key, !.exposed = exposed])
FindsCopy(r) ==
  LET key == Choice(r) exposed == key = ent[Me(r)].key /\ ent[Me(r)].sent = "maybe" IN
  /\ run[r].pc = "find"
  /\ CASE key = 0 -> End(r) /\ UNCHANGED <<ent, minted>>
       [] key # 0 /\ CopiesAreLocked -> Saves(r, key, exposed) /\ UNCHANGED photoLock
       [] OTHER -> /\ Set(r, [run[r] EXCEPT !.pc = "save", !.key = key, !.exposed = exposed])
                   /\ UNCHANGED <<ent, minted, photoLock>>
  /\ UNCHANGED <<made, copies, index, charges, replayed, asks, ws, starts, crashes>>
SavesCopy(r) == \* only without CopiesAreLocked. The key was read before, and two runs can both make one.
  /\ run[r].pc = "save"
  /\ Saves(r, IF run[r].key > minted \/ run[r].exposed THEN run[r].key ELSE minted + 1, run[r].exposed)
  /\ UNCHANGED <<made, copies, index, charges, replayed, asks, ws, photoLock, starts, crashes>>

AsksWorkspace(r) ==
  /\ run[r].pc = "ask"
  /\ IF ws = "approved" \/ ~WorkspaceAskedFirst THEN Go(r, "send") /\ UNCHANGED photoLock ELSE End(r)
  /\ UNCHANGED <<ent, minted, made, copies, index, charges, replayed, asks, ws, starts, crashes>>

\* Journal.update, for Outcome and DeliveredCopy, on the entry that still holds the run's key. After a refusal the send
\* before it counts again.
Outcome(r, sent, done) ==
  LET k == run[r].key
      Change(o) == IF o.key = k THEN [o EXCEPT !.sent = sent, !.done = done] ELSE o
      e == Change(ent[Me(r)])
      rest == SelectSeq([i \in DOMAIN e.rest |-> Change(e.rest[i])], LAMBDA o : o.sent = "maybe")
  IN ent' = [ent EXCEPT ![Me(r)] = IF e.sent = "no" /\ rest # <<>> THEN [Head(rest) EXCEPT !.rest = Tail(rest)]
                                   ELSE [e EXCEPT !.rest = rest]]
Admits(k) ==
  /\ ~(ws = "approved" /\ k \in replayed)
  /\ IF ws = "approved" /\ charges[k] > 0 THEN replayed' = replayed \cup {k} /\ UNCHANGED charges
     ELSE charges' = [charges EXCEPT ![k] = @ + 1] /\ UNCHANGED replayed
Refused(r) ==
  /\ run[r].pc = "send" /\ End(r) /\ Outcome(r, IF run[r].exposed THEN "maybe" ELSE "no", FALSE)
  /\ UNCHANGED <<minted, made, copies, index, charges, replayed, asks, ws, starts, crashes>>
AnswerLost(r) ==
  /\ run[r].pc = "send" /\ End(r) /\ Outcome(r, "maybe", FALSE)
  /\ (Admits(run[r].key) \/ UNCHANGED <<charges, replayed>>)
  /\ UNCHANGED <<minted, made, copies, index, asks, ws, starts, crashes>>
\* Each answer is another copy, also a replay. Without a photo key in the request the API makes one.
Answered(r) ==
  /\ run[r].pc = "send" /\ copies < MaxCopies /\ Admits(run[r].key) /\ copies' = copies + 1
  /\ made' = [made EXCEPT ![copies + 1] = [NoCopy EXCEPT !.for = Me(r), !.pk = IF run[r].pk = 0 THEN copies + 1 ELSE run[r].pk]]
  /\ Set(r, [run[r] EXCEPT !.pc = IF RecordBeforePhoto THEN "record" ELSE "early", !.copy = copies + 1])
  /\ UNCHANGED <<ent, minted, index, asks, ws, photoLock, starts, crashes>>

Part(r, from, to, part) ==
  /\ run[r].pc = from /\ made' = [made EXCEPT ![run[r].copy] = [@ EXCEPT ![part] = TRUE]] /\ Go(r, to)
  /\ UNCHANGED <<ent, minted, copies, index, charges, replayed, asks, ws, photoLock, starts, crashes>>
KeepsRecord(r) == Part(r, "record", "index", "record")
KeepsIndex(r) ==
  /\ run[r].pc = "index" /\ index' = index \cup {made[run[r].copy].pk} /\ Go(r, "label")
  /\ UNCHANGED <<ent, minted, made, copies, charges, replayed, asks, ws, photoLock, starts, crashes>>
KeepsLabel(r) == Part(r, "label", "photo file", "label")
WritesPhoto(r) == Part(r, "photo file", "note", "photo") \/ Part(r, "early", "record", "photo")
NotesDelivery(r) ==
  /\ run[r].pc = "note" /\ End(r) /\ Outcome(r, "maybe", TRUE)
  /\ UNCHANGED <<minted, made, copies, index, charges, replayed, asks, ws, starts, crashes>>
DiskFails(r) ==
  /\ run[r].pc \in {"record", "index", "label", "photo file"} /\ End(r)
  /\ IF FailureKeepsKey THEN Outcome(r, "maybe", FALSE) ELSE Outcome(r, "no", FALSE)
  /\ UNCHANGED <<minted, made, copies, index, charges, replayed, asks, ws, starts, crashes>>
Killed(r) ==
  /\ run[r].pc # "off" /\ crashes < MaxCrashes /\ crashes' = crashes + 1 /\ End(r)
  /\ UNCHANGED <<ent, minted, made, copies, index, charges, replayed, asks, ws, starts>>
JournalForgets ==
  /\ \A r \in Runs : run[r].pc = "off"
  /\ \E l \in Labels : ent[l].done /\ ent' = [ent EXCEPT ![l] = NoEntry]
  /\ UNCHANGED <<minted, made, copies, index, charges, replayed, asks, ws, run, photoLock, starts, crashes>>

Next == JournalForgets \/ \E r \in Runs :
  \/ YouAsk(r) \/ FindsPhoto(r) \/ FindsCopy(r) \/ SavesCopy(r) \/ AsksWorkspace(r) \/ Refused(r) \/ AnswerLost(r)
  \/ Answered(r) \/ KeepsRecord(r) \/ KeepsIndex(r) \/ KeepsLabel(r) \/ WritesPhoto(r) \/ NotesDelivery(r)
  \/ DiskFails(r) \/ Killed(r)
Spec == Init /\ [][Next]_vars

(* ---- what the user is promised ---- *)
\* A photo that was written can be traced to its person. Harm: a leaked copy names nobody.
WrittenCopyIsTraceable == \A c \in 1..copies : made[c].photo => made[c].record /\ made[c].label /\ made[c].pk \in index
\* A key is billed once, and a second one is made only for --new-copy. Harm: a double charge.
KeyIsChargedOnce == \A k \in Keys : charges[k] <= 1
RECURSIVE Sum(_, _)
Sum(f, S) == IF S = {} THEN 0 ELSE LET x == CHOOSE x \in S : TRUE IN f[x] + Sum(f, S \ {x})
CopiesAreAsked == Sum(charges, Keys) <= Sum(asks, Labels)
\* One file has one photo key. Harm: every later copy of the photo is refused with photo_key_conflict.
OnePhotoKey == Cardinality(index) <= 1
=============================================================================
