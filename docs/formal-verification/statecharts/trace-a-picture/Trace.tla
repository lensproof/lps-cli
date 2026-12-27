---- MODULE Trace ----
\* lps trace of one picture, with up to two kept photos that look like it.
\* cli/trace.go runTrace, traceOnline, traceCopies.
EXTENDS Naturals
VARIABLES phase, records, left, lead, mark, sent
vars == <<phase, records, left, lead, mark, sent>>

Init == /\ phase = "start" /\ records \in BOOLEAN /\ left = 0 /\ lead = FALSE /\ mark = "none" /\ sent = FALSE
YouTrace == /\ phase = "start" /\ phase' = IF records THEN "fingerprint" ELSE "nothing"
            /\ sent' = records /\ UNCHANGED <<records, left, lead, mark>>
Shortlist == /\ phase = "fingerprint" /\ \E n \in 0..2 : /\ left' = n
                                                       /\ phase' = IF n = 0 THEN "none" ELSE "compare"
             /\ UNCHANGED <<records, lead, mark, sent>>
PhotoMatches == phase = "compare" /\ phase' = "marks" /\ UNCHANGED <<records, left, lead, mark, sent>>
NoPhotoMatches == phase = "compare" /\ phase' = (IF lead THEN "lead" ELSE "none")
                  /\ UNCHANGED <<records, left, lead, mark, sent>>
MarkMatches == phase = "marks" /\ mark' = "matched" /\ phase' = "matched"
               /\ UNCHANGED <<records, left, lead, sent>>
After(l) == IF left > 1 THEN "compare" ELSE IF l THEN "lead" ELSE "none"
OnlyPublicMark == phase = "marks" /\ lead' = TRUE /\ mark' = "public" /\ left' = left - 1 /\ phase' = After(TRUE)
                  /\ UNCHANGED <<records, sent>>
NoMark == phase = "marks" /\ left' = left - 1 /\ phase' = After(lead)
          /\ UNCHANGED <<records, lead, mark, sent>>
AnswerLost == phase \in {"fingerprint", "compare", "marks"} /\ phase' = "later"
              /\ UNCHANGED <<records, left, lead, mark, sent>>
YouRerun == phase = "later" /\ phase' = "fingerprint" /\ left' = 0 /\ lead' = FALSE /\ mark' = "none"
            /\ UNCHANGED <<records, sent>>
Finished == phase \in {"nothing", "none", "lead", "matched"} /\ UNCHANGED vars

Next == YouTrace \/ Shortlist \/ PhotoMatches \/ NoPhotoMatches \/ MarkMatches \/ OnlyPublicMark
        \/ NoMark \/ AnswerLost \/ YouRerun \/ Finished
Spec == Init /\ [][Next]_vars
MatchedNeedsTheSecretMark == phase = "matched" => mark = "matched"
ALeadIsNeverLost == phase = "none" => ~lead
PictureStaysHereWithoutRecords == sent => records
====
