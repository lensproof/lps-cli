---- MODULE Sign ----
\* lps sign of one file: a lost answer, the automatic retry, and the rerun.
\* sign.go sendBilled, client.go Do, journal.go acquire.
EXTENDS Naturals
CONSTANT RetryChecksAge
VARIABLES phase, ws, exposed, old, live, replays, charges, yeses
vars == <<phase, ws, exposed, old, live, replays, charges, yeses>>

Init == /\ phase = "ready" /\ ws \in {"approved", "starter"}
        /\ exposed = FALSE /\ old = FALSE /\ live = FALSE
        /\ replays = 0 /\ charges = 0 /\ yeses = 0

\* What the API does with a request it admits. A starter ignores the key.
Replay  == ws = "approved" /\ live /\ ~old
KeyUsed == Replay /\ replays = 1
Admit   == /\ ~KeyUsed
           /\ live' = TRUE
           /\ IF Replay THEN replays' = 1 /\ charges' = charges
                        ELSE replays' = 0 /\ charges' = charges + 1

YouSign == phase = "ready" /\ phase' = "sending"
           /\ UNCHANGED <<ws, exposed, old, live, replays, charges, yeses>>
ApiRefuses == /\ phase = "sending"
              /\ phase' = IF exposed THEN "unsure" ELSE "ready"
              /\ UNCHANGED <<ws, exposed, old, live, replays, charges, yeses>>
ApiSaysKeyUsed == /\ phase = "sending" /\ KeyUsed /\ phase' = "ask"
                  /\ UNCHANGED <<ws, exposed, old, live, replays, charges, yeses>>
AnswerArrives == phase = "sending" /\ Admit /\ phase' = "done"
                 /\ UNCHANGED <<ws, exposed, old, yeses>>
AnswerLost == /\ phase = "sending" /\ phase' = "retrying" /\ exposed' = TRUE
              /\ (Admit \/ UNCHANGED <<live, replays, charges>>)
              /\ UNCHANGED <<ws, old, yeses>>
RetryByItself == /\ phase = "retrying" /\ ws = "approved"
                 /\ (RetryChecksAge => ~old)
                 /\ phase' = "sending"
                 /\ UNCHANGED <<ws, exposed, old, live, replays, charges, yeses>>
RunEnds == phase = "retrying" /\ phase' = "unsure"
           /\ UNCHANGED <<ws, exposed, old, live, replays, charges, yeses>>
ADayPasses == phase \in {"retrying", "unsure"} /\ ~old /\ old' = TRUE
              /\ UNCHANGED <<phase, ws, exposed, live, replays, charges, yeses>>
YouRerun == /\ phase = "unsure"
            /\ phase' = IF old \/ ws = "starter" THEN "ask" ELSE "sending"
            /\ UNCHANGED <<ws, exposed, old, live, replays, charges, yeses>>
YouSayNewKey == /\ phase = "ask" /\ yeses = 0 /\ yeses' = 1 /\ phase' = "sending"
                /\ exposed' = FALSE /\ old' = FALSE /\ live' = FALSE /\ replays' = 0
                /\ UNCHANGED <<ws, charges>>
Finished == (phase = "done" \/ (phase = "ask" /\ yeses = 1)) /\ UNCHANGED vars

Next == YouSign \/ ApiRefuses \/ ApiSaysKeyUsed \/ AnswerArrives \/ AnswerLost
        \/ RetryByItself \/ RunEnds \/ ADayPasses \/ YouRerun \/ YouSayNewKey \/ Finished
Spec == Init /\ [][Next]_vars
NoChargeYouDidNotAskFor == charges <= 1 + yeses
====
