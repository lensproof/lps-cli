---------------------------- MODULE RecordsRotation ----------------------------
(***************************************************************************)
(* lps records rotate moves every sealed file from the old records key to  *)
(* the new one, while lps copy wants to keep new records in the same       *)
(* folder. Rotate can die or meet a full disk between any two files, and   *)
(* is then run again, or the user goes on to a third key: old to third     *)
(* leaves what the stopped run moved to new, says so, and new to third     *)
(* moves that.                                                             *)
(*                                                                         *)
(* Code map (function names, because line numbers go stale):               *)
(*   file[f]           what is on disk: the key that opens it, "none"      *)
(*                     before it is written, "half" for a torn file        *)
(*   entry             the key of an unfinished copy's journal entry       *)
(*   sharers, holder   Store.ShareStore and Store.HoldStore (flock "store")*)
(*   CopyStarts        runCopy: recordsKey, before the lock                *)
(*   CopyShares, CopyChecks                                                *)
(*                     cmd.shareStore; refuseReplaced, findPhotoKey and    *)
(*                     checkKept, which refuse before the send             *)
(*   CopyIsBilled, CopyKeeps, CopyReadsBack                                *)
(*                     sendBilled; keepTrace and keepLabel, which never    *)
(*                     replace a file; readBack                            *)
(*   RotateStarts, RotateHolds                                             *)
(*                     cmd.recordsRotate, cmd.holdStore, and the start of  *)
(*                     Store.Rotate, which drops the note of the new key   *)
(*   RotateReads, RotateWrites                                             *)
(*                     Store.rotatePhoto: openSealed, reseal (replaceFile) *)
(*   RotateNotes       the end of Store.Rotate, which Store.ReplacedBy     *)
(*                     reads: noted, the keys noted as replaced            *)
(*   RotateMovesEntry  Journal.Reseal                                      *)
(*   YouSwitchKeys     the user sets LPS_RECORDS_KEY to the new key file,  *)
(*                     as rotate says when it ends                         *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS
  MaxCopies, MaxStops,
  \* Behavior constants: TRUE is the shipping code. Each mutant sets one FALSE.
  RotateHoldsStore,    \* rotate waits for the copies that run, and keeps new ones out
  CopySharesStore,     \* a copy keeps rotate out until its record is kept and read back
  CopyChecksFirst,     \* a copy that could not join what is kept is refused before it is billed
  FilesAreReplacedWhole, \* a file is replaced by a rename, and only once the new one reads back
  RerunSkipsMoved,     \* a file that is on the new key already counts as done, not as a failure
  JournalMovesToo,     \* rotate also moves the entries of unfinished copies
  SkippedIsSaid,       \* rotate does not say that all is done when a file was left
  ReplacedKeyIsRefused,\* a copy with a key that rotate has replaced is refused before it is billed
  ThirdKeyStillNotes,  \* a file on a third key does not stop the note that the old key was replaced
  NewToThirdAsHinted   \* new to third is run only after old to third said that it left files

Files == {"photo 1", "label 1", "photo 2", "label 2"}
Damaged == {"label 1"} \* the file that may not open
VARIABLES file, damaged, entry, using, sharing, holding, copy, rotate, stops, said, noted
vars == <<file, damaged, entry, using, sharing, holding, copy, rotate, stops, said, noted>>

NoCopy == [pc |-> "off", key |-> "old", wants |-> 1, wrote |-> {}]
\* The rotations: what --key-file and --to-key name.
Moves == {"old new", "old third", "new third"}
From == IF rotate.move = "new third" THEN "new" ELSE "old"
To == IF rotate.move = "old new" THEN "new" ELSE "third"
NoRotate == [pc |-> "off", move |-> "none", at |-> "", left |-> FALSE, other |-> FALSE, seen |-> {}]
Init ==
  /\ file = [f \in Files |-> IF f \in {"photo 1", "label 1"} THEN "old" ELSE "none"]
  /\ damaged \in {{}, Damaged} /\ entry \in {"none", "old"} /\ using = "old"
  /\ sharing = FALSE /\ holding = FALSE /\ copy = [n \in 1..MaxCopies |-> NoCopy] /\ rotate = NoRotate /\ stops = 0 /\ said = FALSE /\ noted = {}

SetC(n, new) == copy' = [copy EXCEPT ![n] = new]
\* Copies run one after another here. Two at once are in MarkedCopy.
Alone(n) == \A m \in 1..MaxCopies : m # n => copy[m].pc \in {"off", "done", "refused", "lost"}
CopyStarts(n) ==
  /\ copy[n].pc = "off" /\ Alone(n)
  /\ \E w \in {1, 2} : SetC(n, [NoCopy EXCEPT !.pc = "wait", !.key = using, !.wants = w])
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, rotate, stops, said, noted>>
CopyShares(n) ==
  /\ copy[n].pc = "wait" /\ (CopySharesStore => ~holding) /\ sharing' = CopySharesStore
  /\ SetC(n, [copy[n] EXCEPT !.pc = "check"])
  /\ UNCHANGED <<file, damaged, entry, using, holding, rotate, stops, said, noted>>
Photo(n) == IF copy[n].wants = 1 THEN "photo 1" ELSE "photo 2"
Label(n) == "label 2" \* the new copy's own label
Ends(n, how) == SetC(n, [copy[n] EXCEPT !.pc = how]) /\ sharing' = FALSE
CopyChecks(n) ==
  /\ copy[n].pc = "check"
  /\ IF \/ ReplacedKeyIsRefused /\ copy[n].key \in noted
        \/ CopyChecksFirst /\ file[Photo(n)] \notin {"none", copy[n].key}
     THEN Ends(n, "refused")
     ELSE SetC(n, [copy[n] EXCEPT !.pc = "send"]) /\ UNCHANGED sharing
  /\ UNCHANGED <<file, damaged, entry, using, holding, rotate, stops, said, noted>>
CopyIsBilled(n) ==
  /\ copy[n].pc = "send" /\ SetC(n, [copy[n] EXCEPT !.pc = "keep photo"])
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, rotate, stops, said, noted>>
CopyKeeps(n) ==
  \E s \in {<<"keep photo", Photo(n), "keep label">>, <<"keep label", Label(n), "read back">>} :
    /\ copy[n].pc = s[1]
    /\ file' = IF file[s[2]] = "none" THEN [file EXCEPT ![s[2]] = copy[n].key] ELSE file
    /\ SetC(n, [copy[n] EXCEPT !.pc = s[3], !.wrote = IF file[s[2]] = "none" THEN @ \cup {s[2]} ELSE @])
    /\ UNCHANGED <<damaged, entry, using, sharing, holding, rotate, stops, said, noted>>
CopyReadsBack(n) ==
  /\ copy[n].pc = "read back" /\ Ends(n, IF file[Photo(n)] = copy[n].key THEN "done" ELSE "lost")
  /\ UNCHANGED <<file, damaged, entry, using, holding, rotate, stops, said, noted>>

\* The same command again, or the next one: old to new first, then old to third, and then, as the
\* message of that run says about the files it left, new to third. Without NewToThirdAsHinted the
\* user goes from new to third unasked, and nothing may ever note the old key.
MayRun(m) ==
  \/ m = rotate.move
  \/ (rotate.move = "none" /\ m = "old new")
  \/ (rotate.move = "old new" /\ m = "old third")
  \/ /\ m = "new third"
     /\ \/ (rotate.move = "old third" /\ rotate.pc = "done" /\ rotate.other)
        \/ (~NewToThirdAsHinted /\ rotate.move \in {"old new", "old third"})
RotateStarts ==
  /\ (rotate.pc \in {"off", "stopped"} \/ (rotate.pc = "done" /\ ~said))
  /\ \E m \in Moves : MayRun(m) /\ rotate' = [NoRotate EXCEPT !.pc = "wait", !.move = m]
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, copy, stops, said, noted>>
RotateHolds ==
  /\ rotate.pc = "wait" /\ (RotateHoldsStore => ~sharing) /\ holding' = RotateHoldsStore
  /\ rotate' = [rotate EXCEPT !.pc = "next"] /\ noted' = noted \ {To}
  /\ UNCHANGED <<file, damaged, entry, using, sharing, copy, stops, said>>
Todo == {f \in Files : file[f] # "none"} \ rotate.seen
RotateReads ==
  /\ rotate.pc = "next" /\ \E f \in Todo :
       rotate' = IF f \in damaged \/ file[f] = "half" \/ (file[f] = To /\ ~RerunSkipsMoved)
                 THEN [rotate EXCEPT !.seen = @ \cup {f}, !.left = TRUE]
                 ELSE IF file[f] = From THEN [rotate EXCEPT !.pc = "replace", !.at = f]
                 ELSE [rotate EXCEPT !.seen = @ \cup {f}, !.other = @ \/ file[f] # To]
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, copy, stops, said, noted>>
RotateTears == \* only without FilesAreReplacedWhole: the old file is gone before the new one is whole
  /\ ~FilesAreReplacedWhole /\ rotate.pc = "replace" /\ file[rotate.at] = From /\ file' = [file EXCEPT ![rotate.at] = "half"]
  /\ UNCHANGED <<damaged, entry, using, sharing, holding, copy, rotate, stops, said, noted>>
RotateWrites ==
  /\ rotate.pc = "replace" /\ (FilesAreReplacedWhole \/ file[rotate.at] = "half")
  /\ file' = [file EXCEPT ![rotate.at] = To]
  /\ rotate' = [rotate EXCEPT !.pc = "next", !.seen = @ \cup {rotate.at}]
  /\ UNCHANGED <<damaged, entry, using, sharing, holding, copy, stops, said, noted>>
RotateNotes == \* only when no file that may be on the old key was left. A later stop does not take it back.
  /\ rotate.pc = "next" /\ Todo = {} /\ rotate' = [rotate EXCEPT !.pc = "move entry"]
  /\ noted' = IF ~rotate.left /\ (ThirdKeyStillNotes \/ ~rotate.other) THEN noted \cup {From} ELSE noted
  /\ UNCHANGED <<file, damaged, entry, using, sharing, holding, copy, stops, said>>
RotateMovesEntry ==
  /\ rotate.pc = "move entry" /\ rotate' = [rotate EXCEPT !.pc = "say"]
  /\ entry' = IF JournalMovesToo /\ entry = From THEN To ELSE entry
  /\ UNCHANGED <<file, damaged, using, sharing, holding, copy, stops, said, noted>>
RotateSays ==
  /\ rotate.pc = "say" /\ holding' = FALSE
  /\ said' = (~(rotate.left \/ rotate.other) \/ ~SkippedIsSaid) /\ rotate' = [rotate EXCEPT !.pc = "done"]
  /\ UNCHANGED <<file, damaged, entry, using, sharing, copy, stops, noted>>
RotateStops == \* a kill, Ctrl-C, --timeout, or a disk that refuses the write
  /\ rotate.pc \in {"next", "replace", "move entry", "say"} /\ stops < MaxStops /\ stops' = stops + 1
  /\ rotate' = [NoRotate EXCEPT !.pc = "stopped", !.move = rotate.move] /\ holding' = FALSE
  /\ UNCHANGED <<file, damaged, entry, using, sharing, copy, said, noted>>
YouSwitchKeys ==
  /\ said /\ using = "old" /\ using' = To
  /\ UNCHANGED <<file, damaged, entry, sharing, holding, copy, rotate, stops, said, noted>>

Next == RotateStarts \/ RotateHolds \/ RotateReads \/ RotateTears \/ RotateWrites \/ RotateNotes \/ RotateMovesEntry \/ RotateSays
        \/ RotateStops \/ YouSwitchKeys
        \/ \E n \in 1..MaxCopies : CopyStarts(n) \/ CopyShares(n) \/ CopyChecks(n) \/ CopyIsBilled(n) \/ CopyKeeps(n) \/ CopyReadsBack(n)
Spec == Init /\ [][Next]_vars

(* ---- what the user is promised ---- *)
\* Each file opens with one of the keys, whenever rotate stops. Harm: a record is lost for good.
EveryFileIsWhole == \A f \in Files : file[f] # "half"
\* A copy that was billed is kept, and its record opens. Harm: the user pays for a copy they never get.
BilledCopyIsKept == \A n \in 1..MaxCopies : copy[n].pc # "lost"
\* After "done" and a switch to the key that rotate moved to, every record opens with it. Harm: a
\* leak of that photo cannot be traced, and the user threw nothing away.
NewKeyOpensAll == using # "old" => \A f \in Files \ damaged : file[f] \in {"none", using}
\* The same for the entries of unfinished copies. Harm: lps cannot tell whether such a copy was billed.
NewKeyOpensEntry == using # "old" => entry \in {"none", using}
\* Rotate says that all is done only when it is. Harm: the user drops the only key that opens a file.
DoneIsTrue == said => \A f \in damaged : file[f] = "none"
\* A rerun gets to the end. A second run finds the files that the first one moved.
RerunSucceeds == rotate.pc = "done" /\ damaged = {} /\ (\A f \in Files : file[f] \in {"none", From, To}) => said
=============================================================================
