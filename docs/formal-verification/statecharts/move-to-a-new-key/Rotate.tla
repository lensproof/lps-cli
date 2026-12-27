---- MODULE Rotate ----
\* lps records rotate over two sealed files and the unfinished copies in the state folder.
\* records/rotate.go Rotate, cli/rotate.go recordsRotate, journal/copies.go Reseal.
EXTENDS Naturals
CONSTANT Files
VARIABLES phase, key, bad, copiesMoved, otherRun
vars == <<phase, key, bad, copiesMoved, otherRun>>

\* bad is the files that do not open with the old key.
Init == /\ phase = "idle" /\ key = [f \in Files |-> "old"] /\ bad \in {{}, {1}}
        /\ copiesMoved = FALSE /\ otherRun \in BOOLEAN

YouRotate == /\ phase \in {"idle", "partly", "busy"}
             /\ phase' = IF otherRun THEN "waiting" ELSE "records"
             /\ UNCHANGED <<key, bad, copiesMoved, otherRun>>
OtherRunEnds == /\ otherRun /\ phase \in {"waiting", "busy"} /\ otherRun' = FALSE
                /\ phase' = IF phase = "waiting" THEN "records" ELSE phase
                /\ UNCHANGED <<key, bad, copiesMoved>>
TimeRunsOut == phase = "waiting" /\ phase' = "busy" /\ UNCHANGED <<key, bad, copiesMoved, otherRun>>
SealOne == /\ phase = "records"
           /\ \E f \in Files \ bad : key[f] = "old" /\ key' = [key EXCEPT ![f] = "new"]
           /\ UNCHANGED <<phase, bad, copiesMoved, otherRun>>
AllTried == /\ phase = "records" /\ \A f \in Files \ bad : key[f] = "new" /\ phase' = "copies"
            /\ UNCHANGED <<key, bad, copiesMoved, otherRun>>
StoppedOnTheWay == phase \in {"records", "copies"} /\ phase' = "partly"
                   /\ UNCHANGED <<key, bad, copiesMoved, otherRun>>
MoveCopies == /\ phase = "copies" /\ copiesMoved' = TRUE
              /\ phase' = IF bad = {} THEN "done" ELSE "skipped"
              /\ UNCHANGED <<key, bad, otherRun>>
Finished == phase \in {"done", "skipped"} /\ UNCHANGED vars

Next == YouRotate \/ OtherRunEnds \/ TimeRunsOut \/ SealOne \/ AllTried \/ StoppedOnTheWay
        \/ MoveCopies \/ Finished
Spec == Init /\ [][Next]_vars
DoneMeansEverythingMoved == phase = "done" => copiesMoved /\ \A f \in Files : key[f] = "new"
NothingMovesWhileAnotherRunWorks == otherRun => \A f \in Files : key[f] = "old"
====
