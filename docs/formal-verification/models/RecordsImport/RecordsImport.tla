----------------------------- MODULE RecordsImport -----------------------------
(***************************************************************************)
(* lps records import of trace records, by two runs at once, beside what   *)
(* lps copy keeps. Each file holds the same copy, with a picture half and  *)
(* a person. A run looks what is here, chooses the photo id to keep the    *)
(* record under, writes the photo's part, the copy and the label, and      *)
(* reads the label back before it says who the copy is for.                *)
(*                                                                         *)
(* A half is a photo's picture and fingerprint. A made-up record can give  *)
(* the same copy with another picture, and the two are kept side by side.  *)
(*                                                                         *)
(* Code map (function names, because line numbers go stale):               *)
(*   photo[i]          the half in photo.json under photo id i, or "none"  *)
(*   copied[i]         the halves whose copy was put under id i            *)
(*   label[i]          the .label file of the copy under id i, or ""       *)
(*   photosLock        Store.HoldPhotos, taken by holdPhotos in half.go    *)
(*   LooksForIt        importer.trace: Store.List and joiner.joins         *)
(*   ChoosesId         keepTrace: the photo id with this half, or a free   *)
(*                     one                                                 *)
(*   KeepsPhoto, KeepsCopy                                                 *)
(*                     Store.Add, which never replaces a file              *)
(*   KeepsLabel        keepLabel, which never replaces a label             *)
(*   ReadsBack         importer.countLabel                                 *)
(***************************************************************************)
EXTENDS Integers, FiniteSets

CONSTANTS
  Runs, Ids, MaxStarts, MaxStops,
  LockCanTimeOut,      \* a run waits 10 seconds for the photos lock, and then goes on without it
  \* Behavior constants: TRUE is the shipping code. Each mutant sets one FALSE.
  PhotosAreLocked,     \* choosing the photo id and writing under it is one step to other runs
  HalvesAreCompared,   \* a photo that is kept with another picture does not take the copy
  FilesAreNeverReplaced, \* a file that is here stays
  RecordBeforeLabel,   \* a label is written only after its record
  LabelIsReadBack      \* a run says the label that is on disk, not the one it wanted

Halves == {"real", "made up"}
People == {"Dana", "Eli"}
VARIABLES photo, copied, label, run, photosLock, starts, stops, first
vars == <<photo, copied, label, run, photosLock, starts, stops, first>>

Off == [pc |-> "off", half |-> "real", for |-> "Dana", id |-> 0, says |-> ""]
Init ==
  /\ photo = [i \in Ids |-> "none"] /\ copied = [i \in Ids |-> {}] /\ label = [i \in Ids |-> ""]
  /\ run = [r \in Runs |-> Off] /\ photosLock = 0 /\ starts = 0 /\ stops = 0 /\ first = [i \in Ids |-> ""]

Set(r, new) == run' = [run EXCEPT ![r] = new]
Go(r, step) == Set(r, [run[r] EXCEPT !.pc = step])
Give(r) == photosLock' = IF photosLock = r THEN 0 ELSE photosLock

YouImport(r) ==
  /\ run[r].pc \in {"off", "said"} /\ starts < MaxStarts /\ starts' = starts + 1
  /\ \E h \in Halves, p \in People : Set(r, [Off EXCEPT !.pc = "look", !.half = h, !.for = p])
  /\ UNCHANGED <<photo, copied, label, photosLock, stops, first>>
Same(i, h) == IF HalvesAreCompared THEN photo[i] = h ELSE photo[i] # "none"
LooksForIt(r) ==
  LET here == {i \in Ids : Same(i, run[r].half) /\ copied[i] # {}} IN
  /\ run[r].pc = "look"
  /\ IF here = {} THEN Go(r, IF RecordBeforeLabel THEN "lock" ELSE "early label") /\ UNCHANGED photosLock
     ELSE Set(r, [run[r] EXCEPT !.pc = "label", !.id = CHOOSE i \in here : TRUE]) /\ UNCHANGED photosLock
  /\ UNCHANGED <<photo, copied, label, starts, stops, first>>
EarlyLabel(r) == \* only without RecordBeforeLabel
  /\ run[r].pc = "early label" /\ Go(r, "lock")
  /\ label' = [label EXCEPT ![1] = IF @ = "" THEN run[r].for ELSE @] /\ first' = [first EXCEPT ![1] = label'[1]]
  /\ UNCHANGED <<photo, copied, photosLock, starts, stops>>
LocksPhotos(r) ==
  /\ run[r].pc = "lock" /\ Go(r, "choose")
  /\ \/ ~PhotosAreLocked /\ UNCHANGED photosLock
     \/ PhotosAreLocked /\ photosLock = 0 /\ photosLock' = r
     \/ PhotosAreLocked /\ LockCanTimeOut /\ photosLock # 0 /\ UNCHANGED photosLock
  /\ UNCHANGED <<photo, copied, label, starts, stops, first>>
ChoosesId(r) == \* the first id, in the order lps tries them, that is free or has this half
  LET fits == {i \in Ids : photo[i] = "none" \/ Same(i, run[r].half)} IN
  /\ run[r].pc = "choose" /\ fits # {}
  /\ Set(r, [run[r] EXCEPT !.pc = "photo", !.id = CHOOSE i \in fits : \A j \in fits : i <= j])
  /\ UNCHANGED <<photo, copied, label, photosLock, starts, stops, first>>
KeepsPhoto(r) ==
  /\ run[r].pc = "photo" /\ Go(r, "copy")
  /\ photo' = [photo EXCEPT ![run[r].id] = IF @ = "none" \/ ~FilesAreNeverReplaced THEN run[r].half ELSE @]
  /\ UNCHANGED <<copied, label, photosLock, starts, stops, first>>
KeepsCopy(r) ==
  /\ run[r].pc = "copy" /\ Go(r, "label") /\ Give(r)
  /\ copied' = [copied EXCEPT ![run[r].id] = @ \cup {run[r].half}]
  /\ UNCHANGED <<photo, label, starts, stops, first>>
KeepsLabel(r) ==
  /\ run[r].pc = "label" /\ Go(r, "read")
  /\ label' = [label EXCEPT ![run[r].id] = IF @ = "" \/ ~FilesAreNeverReplaced THEN run[r].for ELSE @]
  /\ first' = [first EXCEPT ![run[r].id] = IF @ = "" THEN run[r].for ELSE @]
  /\ UNCHANGED <<photo, copied, photosLock, starts, stops>>
ReadsBack(r) ==
  /\ run[r].pc = "read" /\ Set(r, [run[r] EXCEPT !.pc = "said", !.says = IF LabelIsReadBack THEN label[run[r].id] ELSE run[r].for])
  /\ UNCHANGED <<photo, copied, label, photosLock, starts, stops, first>>
Stopped(r) == \* a kill, Ctrl-C, or a write that fails
  /\ run[r].pc \notin {"off", "said"} /\ stops < MaxStops /\ stops' = stops + 1 /\ Set(r, Off) /\ Give(r)
  /\ UNCHANGED <<photo, copied, label, starts, first>>

Next == \E r \in Runs : YouImport(r) \/ LooksForIt(r) \/ EarlyLabel(r) \/ LocksPhotos(r) \/ ChoosesId(r) \/ KeepsPhoto(r)
          \/ KeepsCopy(r) \/ KeepsLabel(r) \/ ReadsBack(r) \/ Stopped(r)
Spec == Init /\ [][Next]_vars

(* ---- what the user is promised ---- *)
\* A copy lies only beside its own picture. Harm: a trace compares a leak with the wrong picture, and
\* names a person for a photo that is not theirs.
CopyHasItsOwnPicture == \A i \in Ids : copied[i] \subseteq {photo[i]}
\* Who a copy is for never changes. Harm: a made-up file renames the person whom a trace names.
PersonStays == \A i \in Ids : label[i] = first[i]
\* A label has its record. Harm: records list names a copy that nothing can trace.
LabelHasRecord == \A i \in Ids : label[i] # "" => copied[i] # {}
\* What import says is what is kept. Harm: the user believes the copy is for somebody else.
SaysWhatIsKept == \A r \in Runs : run[r].pc = "said" => run[r].says = label[run[r].id]
=============================================================================
