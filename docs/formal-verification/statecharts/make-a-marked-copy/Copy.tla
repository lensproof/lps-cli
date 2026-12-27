---- MODULE Copy ----
\* lps copy of one photo for one person. copy.go runCopy, keepRecord, copies.go FindCopy.
EXTENDS Naturals
VARIABLES phase, ws, sent, old, live, replays, charges, yeses, record, file, delivered
vars == <<phase, ws, sent, old, live, replays, charges, yeses, record, file, delivered>>
disk == <<record, file, delivered>>
bill == <<ws, old, live, replays, charges, yeses>>

Init == /\ phase = "ready" /\ ws \in {"approved", "starter"} /\ sent = FALSE /\ old = FALSE
        /\ live = FALSE /\ replays = 0 /\ charges = 0 /\ yeses = 0
        /\ record = FALSE /\ file = FALSE /\ delivered = FALSE

Replay  == ws = "approved" /\ live /\ ~old
KeyUsed == Replay /\ replays = 1
Admit   == /\ ~KeyUsed /\ live' = TRUE
           /\ IF Replay THEN replays' = 1 /\ charges' = charges
                        ELSE replays' = 0 /\ charges' = charges + 1

YouAsk == phase = "ready" /\ phase' = "sending" /\ UNCHANGED <<sent, bill, disk>>
ApiRefuses == phase = "sending" /\ phase' = (IF sent THEN "stopped" ELSE "ready")
              /\ UNCHANGED <<sent, bill, disk>>
ApiSaysKeyUsed == phase = "sending" /\ KeyUsed /\ phase' = "ask" /\ UNCHANGED <<sent, bill, disk>>
AnswerArrives == phase = "sending" /\ Admit /\ sent' = TRUE /\ phase' = "made"
                 /\ UNCHANGED <<ws, old, yeses, disk>>
\* The answer is lost or the run is killed while it waits.
AnswerLost == /\ phase = "sending" /\ sent' = TRUE /\ phase' = "stopped"
              /\ (Admit \/ UNCHANGED <<live, replays, charges>>)
              /\ UNCHANGED <<ws, old, yeses, disk>>
KeepRecord == phase = "made" /\ record' = TRUE /\ phase' = "recorded"
              /\ UNCHANGED <<sent, bill, file, delivered>>
WriteFile == phase = "recorded" /\ file' = TRUE /\ phase' = "written"
             /\ UNCHANGED <<sent, bill, record, delivered>>
NoteDelivered == phase = "written" /\ delivered' = TRUE /\ phase' = "done"
                 /\ UNCHANGED <<sent, bill, record, file>>
StoppedOnTheWay == phase \in {"made", "recorded", "written"} /\ phase' = "stopped"
                   /\ UNCHANGED <<sent, bill, disk>>
ADayPasses == phase = "stopped" /\ ~old /\ old' = TRUE
              /\ UNCHANGED <<phase, sent, ws, live, replays, charges, yeses, disk>>
YouRerun == /\ phase = "stopped"
            /\ phase' = IF old \/ ws = "starter" THEN "ask" ELSE "sending"
            /\ UNCHANGED <<sent, bill, disk>>
YouAskAgain == phase = "done" /\ phase' = "ask" /\ UNCHANGED <<sent, bill, disk>>
YouSayNewCopy == /\ phase = "ask" /\ yeses = 0 /\ yeses' = 1 /\ phase' = "sending"
                 /\ sent' = FALSE /\ old' = FALSE /\ live' = FALSE /\ replays' = 0
                 /\ delivered' = FALSE /\ UNCHANGED <<ws, charges, record, file>>
Finished == phase = "ask" /\ yeses = 1 /\ UNCHANGED vars

Next == YouAsk \/ ApiRefuses \/ ApiSaysKeyUsed \/ AnswerArrives \/ AnswerLost \/ KeepRecord
        \/ WriteFile \/ NoteDelivered \/ StoppedOnTheWay \/ ADayPasses \/ YouRerun
        \/ YouAskAgain \/ YouSayNewCopy \/ Finished
Spec == Init /\ [][Next]_vars
NoChargeYouDidNotAskFor == charges <= 1 + yeses
EveryCopyCanBeTraced == file => record
====
