---------------------------- MODULE RecordsRotation ----------------------------
(***************************************************************************)
(* lps records rotate moves every sealed file from the old records key to  *)
(* the new one, while lps copy wants to keep new records in the same       *)
(* folder. Rotate can die or meet a full disk between any two files, and   *)
(* is then run again.                                                      *)
(*                                                                         *)
(* Code map (function names, because line numbers go stale):               *)
(*   file[f]           what is on disk: the key that opens it, "none"      *)
(*                     before it is written, "half" for a torn file        *)
(*   entry             the key of an unfinished copy's journal entry       *)
(*   sharers, holder   Store.ShareStore and Store.HoldStore (flock "store")*)
(*   CopyStarts        runCopy: recordsKey, before the lock                *)
(*   CopyShares, CopyChecks                                                *)
(*                     cmd.shareStore; findPhotoKey and checkKept, which   *)
(*                     refuse before the send                              *)
(*   CopyIsBilled, CopyKeeps, CopyReadsBack                                *)
(*                     sendBilled; keepTrace and keepLabel, which never    *)
(*                     replace a file; readBack                            *)
(*   RotateStarts, RotateHolds                                             *)
(*                     cmd.recordsRotate, cmd.holdStore                    *)
(*   RotateReads, RotateWrites                                             *)
(*                     Store.rotatePhoto: openSealed, reseal (replaceFile) *)
(*   RotateMovesEntry  Journal.Reseal                                      *)
(*   YouSwitchKeys     the user sets LPS_RECORDS_KEY to the new key file,  *)
(*                     as rotate says when it ends                         *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS
  MaxCopies, MaxStops,
  OldKeyStaysInUse,    \* a copy can be started, or be waiting, with the old key after rotate has ended
  \* Behavior constants: TRUE is the shipping code. Each mutant sets one FALSE.
  RotateHoldsStore,    \* rotate waits for the copies that run, and keeps new ones out
  CopySharesStore,     \* a copy keeps rotate out until its record is kept and read back
  CopyChecksFirst,     \* a copy that could not join what is kept is refused before it is billed
  FilesAreReplacedWhole, \* a file is replaced by a rename, and only once the new one reads back
  RerunSkipsMoved,     \* a file that is on the new key already counts as done, not as a failure
  JournalMovesToo,     \* rotate also moves the entries of unfinished copies
  SkippedIsSaid        \* rotate does not say that all is done when a file was left

Files == {"photo 1", "label 1", "photo 2", "label 2"}
Damaged == {"label 1"} \* the file that may not open
VARIABLES file, damaged, entry, using, sharing, holding, copy, rotate, stops, said
vars == <<file, damaged, entry, using, sharing, holding, copy, rotate, stops, said>>

NoCopy == [pc |-> "off", key |-> "old", wants |-> 1, wrote |-> {}]
NoRotate == [pc |-> "off", at |-> "", left |-> FALSE, seen |-> {}]
Init ==
  /\ file = [f \in Files |-> IF f \in {"photo 1", "label 1"} THEN "old" ELSE "none"]
  /\ damaged \in {{}, Damaged} /\ entry \in {"none", "old"} /\ using = "old"
  /\ sharing = FALSE /\ holding = FALSE /\ copy = [n \in 1..MaxCopies |-> NoCopy] /\ rotate = NoRotate /\ stops = 0 /\ said = FALSE

SetC(n, new) == copy' = [copy EXCEPT ![n] = new]
\* Copies run one after another here. Two at once are in MarkedCopy.
Alone(n) == \A m \in 1..MaxCopies : m # n => copy[m].pc \in {"off", "done", "refused", "lost"}
CopyStarts(n) ==
  /\ copy[n].pc = "off" /\ Alone(n)
  /\ OldKeyStaysInUse \/ rotate.pc = "off"
  /\ \E w \in {1, 2} : SetC(n, [NoCopy EXCEPT !.pc = "wait", !.key = using, !.wants = w])
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, rotate, stops, said>>
CopyShares(n) ==
  /\ copy[n].pc = "wait" /\ (CopySharesStore => ~holding) /\ sharing' = CopySharesStore
  /\ OldKeyStaysInUse \/ ~said \/ copy[n].key = "new"
  /\ SetC(n, [copy[n] EXCEPT !.pc = "check"])
  /\ UNCHANGED <<file, damaged, entry, using, holding, rotate, stops, said>>
Photo(n) == IF copy[n].wants = 1 THEN "photo 1" ELSE "photo 2"
Label(n) == "label 2" \* the new copy's own label
Ends(n, how) == SetC(n, [copy[n] EXCEPT !.pc = how]) /\ sharing' = FALSE
CopyChecks(n) ==
  /\ copy[n].pc = "check"
  /\ IF CopyChecksFirst /\ file[Photo(n)] \notin {"none", copy[n].key} THEN Ends(n, "refused")
     ELSE SetC(n, [copy[n] EXCEPT !.pc = "send"]) /\ UNCHANGED sharing
  /\ UNCHANGED <<file, damaged, entry, using, holding, rotate, stops, said>>
CopyIsBilled(n) ==
  /\ copy[n].pc = "send" /\ SetC(n, [copy[n] EXCEPT !.pc = "keep photo"])
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, rotate, stops, said>>
CopyKeeps(n) ==
  \E s \in {<<"keep photo", Photo(n), "keep label">>, <<"keep label", Label(n), "read back">>} :
    /\ copy[n].pc = s[1]
    /\ file' = IF file[s[2]] = "none" THEN [file EXCEPT ![s[2]] = copy[n].key] ELSE file
    /\ SetC(n, [copy[n] EXCEPT !.pc = s[3], !.wrote = IF file[s[2]] = "none" THEN @ \cup {s[2]} ELSE @])
    /\ UNCHANGED <<damaged, entry, using, sharing, holding, rotate, stops, said>>
CopyReadsBack(n) ==
  /\ copy[n].pc = "read back" /\ Ends(n, IF file[Photo(n)] = copy[n].key THEN "done" ELSE "lost")
  /\ UNCHANGED <<file, damaged, entry, using, holding, rotate, stops, said>>

RotateStarts ==
  /\ rotate.pc \in {"off", "stopped"} /\ rotate' = [NoRotate EXCEPT !.pc = "wait"]
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, copy, stops, said>>
RotateHolds ==
  /\ rotate.pc = "wait" /\ (RotateHoldsStore => ~sharing) /\ holding' = RotateHoldsStore
  /\ rotate' = [rotate EXCEPT !.pc = "next"]
  /\ UNCHANGED <<file, damaged, entry, using, sharing, copy, stops, said>>
Todo == {f \in Files : file[f] # "none"} \ rotate.seen
RotateReads ==
  /\ rotate.pc = "next" /\ \E f \in Todo :
       rotate' = IF f \in damaged \/ file[f] = "half" \/ (file[f] = "new" /\ ~RerunSkipsMoved)
                 THEN [rotate EXCEPT !.seen = @ \cup {f}, !.left = TRUE]
                 ELSE IF file[f] = "new" THEN [rotate EXCEPT !.seen = @ \cup {f}]
                 ELSE [rotate EXCEPT !.pc = "replace", !.at = f]
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, copy, stops, said>>
RotateTears == \* only without FilesAreReplacedWhole: the old file is gone before the new one is whole
  /\ ~FilesAreReplacedWhole /\ rotate.pc = "replace" /\ file[rotate.at] = "old" /\ file' = [file EXCEPT ![rotate.at] = "half"]
  /\ UNCHANGED <<damaged, entry, using, sharing, holding, copy, rotate, stops, said>>
RotateWrites ==
  /\ rotate.pc = "replace" /\ (FilesAreReplacedWhole \/ file[rotate.at] = "half")
  /\ file' = [file EXCEPT ![rotate.at] = "new"]
  /\ rotate' = [rotate EXCEPT !.pc = "next", !.seen = @ \cup {rotate.at}]
  /\ UNCHANGED <<damaged, entry, using, sharing, holding, copy, stops, said>>
RotateMovesEntry ==
  /\ rotate.pc = "next" /\ Todo = {} /\ rotate' = [rotate EXCEPT !.pc = "say"]
  /\ entry' = IF JournalMovesToo /\ entry = "old" THEN "new" ELSE entry
  /\ UNCHANGED <<file, damaged, using, sharing, holding, copy, stops, said>>
RotateSays ==
  /\ rotate.pc = "say" /\ holding' = FALSE
  /\ said' = (~rotate.left \/ ~SkippedIsSaid) /\ rotate' = [rotate EXCEPT !.pc = "done"]
  /\ UNCHANGED <<file, damaged, entry, using, sharing, copy, stops>>
RotateStops == \* a kill, Ctrl-C, --timeout, or a disk that refuses the write
  /\ rotate.pc \in {"next", "replace", "say"} /\ stops < MaxStops /\ stops' = stops + 1
  /\ rotate' = [NoRotate EXCEPT !.pc = "stopped"] /\ holding' = FALSE
  /\ UNCHANGED <<file, damaged, entry, using, sharing, copy, said>>
YouSwitchKeys ==
  /\ said /\ using = "old" /\ using' = "new"
  /\ UNCHANGED <<file, damaged, entry, sharing, holding, copy, rotate, stops, said>>

Next == RotateStarts \/ RotateHolds \/ RotateReads \/ RotateTears \/ RotateWrites \/ RotateMovesEntry \/ RotateSays
        \/ RotateStops \/ YouSwitchKeys
        \/ \E n \in 1..MaxCopies : CopyStarts(n) \/ CopyShares(n) \/ CopyChecks(n) \/ CopyIsBilled(n) \/ CopyKeeps(n) \/ CopyReadsBack(n)
Spec == Init /\ [][Next]_vars

(* ---- what the user is promised ---- *)
\* Each file opens with one of the two keys, whenever rotate stops. Harm: a record is lost for good.
EveryFileIsWhole == \A f \in Files : file[f] # "half"
\* A copy that was billed is kept, and its record opens. Harm: the user pays for a copy they never get.
BilledCopyIsKept == \A n \in 1..MaxCopies : copy[n].pc # "lost"
\* After "done" and a switch to the new key, every record opens with it. Harm: a leak of that photo
\* cannot be traced, and the user threw nothing away.
NewKeyOpensAll == using = "new" => \A f \in Files \ damaged : file[f] \in {"none", "new"}
\* The same for the entries of unfinished copies. Harm: lps cannot tell whether such a copy was billed.
NewKeyOpensEntry == using = "new" => entry # "old"
\* Rotate says that all is done only when it is. Harm: the user drops the only key that opens a file.
DoneIsTrue == said => \A f \in damaged : file[f] = "none"
\* A rerun gets to the end. A second run finds the files that the first one moved.
RerunSucceeds == rotate.pc = "done" /\ damaged = {} => said
=============================================================================
