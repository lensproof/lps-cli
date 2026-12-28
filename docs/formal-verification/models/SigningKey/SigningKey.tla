------------------------------ MODULE SigningKey ------------------------------
(***************************************************************************)
(* The Idempotency-Key of one file: which key a run of lps sign sends,     *)
(* what the journal remembers of it, and what the API bills. Two runs can  *)
(* overlap, a run can die at any step, any answer can be lost, and the     *)
(* computer can sleep for a day while a run waits.                         *)
(*                                                                         *)
(* A tick is a day: a key first sent in an earlier tick is one that the    *)
(* API has forgotten (24 hours) and that the journal refuses to reuse      *)
(* (ReuseWindow, 23 hours).                                                *)
(*                                                                         *)
(* Code map (function names, because line numbers go stale):               *)
(*   entry             the file's entry in internal/journal (type entry):  *)
(*                     key, exp = ExposedAt, pend = PendingAt, starter,    *)
(*                     done = DeliveredAt is set. rest = the one of Others *)
(*                     that a new key took the place of, or while chosen,  *)
(*                     the key that the user chose (ChosenOver).           *)
(*                     dead = Unanswered, alien = AgeUnknown               *)
(*   run[r]            one lps process: pc is the step it is at, key,      *)
(*                     exposed and since what it knows of the key, sent    *)
(*                     that a send of its own may be billed, seen the      *)
(*                     entry it read and is about to write                 *)
(*   ReadsEntry        journal.acquire, the read and the refusals          *)
(*   CreatesEntry      journal.mint without replace (a link, which fails   *)
(*                     when an entry is there)                             *)
(*   ReplacesEntry     journal.mint with replace, for --new-key, and       *)
(*                     entry.kept. TwoEntries has the whole rule of kept   *)
(*   ChoosesKey, TakesKey                                                  *)
(*                     journal.FirstSent as the run starts, and Sending    *)
(*                     just before the send, for --idempotency-key.        *)
(*                     Counts is entry.counts                              *)
(*   SavesEntry        journal.acquire, the write of PendingAt             *)
(*   AsksWorkspace     sendBilled, the usage check when exposed            *)
(*   Refused, Answered, AnswerLost, KeyUsed                                *)
(*                     api.Client.Do, one attempt, and the server's rules  *)
(*                     (https://sign.lensproof.app/docs/limits)            *)
(*   WaitsToRetry, WaitEnds                                                *)
(*                     api.Client.Do between attempts, and MayRetry in     *)
(*                     sendBilled                                          *)
(*   Stops             the end of the retries, Ctrl-C, or --timeout        *)
(*   ReadsForOutcome, WritesOutcome                                        *)
(*                     journal.update, for Outcome, Delivered, MarkStarter *)
(***************************************************************************)
EXTENDS Integers, TLC

CONSTANTS
  Runs,                \* how many lps processes can overlap, as 1..n
  MaxStarts, MaxKeys, MaxTicks, MaxCrashes, MaxSends,
  Workspaces,          \* the kinds of workspace to try: "approved", "starter"
  SleepsAnywhere,      \* the computer can also sleep between the last check and the send
  \* Behavior constants: TRUE is the shipping code. Each mutant sets one FALSE.
  OutcomeNamesKey,     \* an outcome is recorded only on the key it is about
  JournalIsLocked,     \* no other run reads or writes the entry between a read and its write
  RetryChecksAge,      \* the key's age is checked after the wait before a retry
  AgeCountsFromLease,  \* that age counts from when the run got the key, also when only another run has sent it
  FirstSendChecksAge,  \* the key's age is checked after the usage check, before the first send
  PendingBeforeSend,   \* the send is in the journal before the first byte goes out
  LostSendIsKept,      \* a send that may have been billed is recorded as one
  OldKeyIsRefused,     \* a key past the reuse window is not sent again
  WorkspaceAskedFirst, \* a key that may be billed is sent again only for an approved workspace
  StarterNotRetried,   \* the same for an automatic retry
  MintNeverReplaces,   \* two runs that start together share the first one's key
  ReplacedSendStays,   \* a send that a new key takes the place of counts again when the API refuses the new one
  ChosenKeyIsKept,     \* a key that the user chose is in the journal too
  ChosenKeyWaits,      \* the entry's key still counts until the API may have taken a chosen one
  KilledChoiceIsAsked, \* a chosen key whose run was killed is a question beside a lost send
  LastChoiceCounts     \* a chosen key that the API may have taken goes before a newer key that was there

VARIABLES entry, minted, asks, now, ws, srv, run, lock, starts, crashes,
  agreed, \* what the user is told or asks for, and not lps: the keys that they mean to pay for beside another one
  silent, \* a run without a flag was billed beside a signature that was billed before it started
  last    \* the run with a flag whose key was taken last
user == <<agreed, silent, last>>
vars == <<entry, minted, asks, now, ws, srv, run, lock, starts, crashes, agreed, silent, last>>

Never == -1
Keys == 1..MaxKeys
Times == {Never} \cup 0..MaxTicks
NoSend == [key |-> 0, exp |-> Never, pend |-> Never, starter |-> FALSE, done |-> FALSE, alien |-> FALSE]
NoEntry == [rest |-> NoSend, chosen |-> FALSE, dead |-> FALSE] @@ NoSend
Sends == [key : 0..MaxKeys, exp : Times, pend : Times, starter : BOOLEAN, done : BOOLEAN, alien : BOOLEAN]
Entries == [key : 0..MaxKeys, exp : Times, pend : Times, starter : BOOLEAN, done : BOOLEAN, alien : BOOLEAN,
            rest : Sends, chosen : BOOLEAN, dead : BOOLEAN]
Top(e) == [k \in DOMAIN NoSend |-> e[k]]
IsSent(e) == e.exp # Never \/ e.pend # Never
Off == [pc |-> "off", key |-> 0, exposed |-> FALSE, sent |-> FALSE, chosen |-> FALSE, flag |-> FALSE, paid |-> {}, since |-> Never, sends |-> 0, seen |-> NoEntry, out |-> "none"]
Steps == {"off", "read", "create", "replace", "choose", "take", "save", "ask", "send", "refused", "lost", "wait", "record", "write"}
Outcomes == {"none", "clean", "unsure", "delivered", "starter"}

TypeOK ==
  /\ entry \in Entries /\ minted \in 0..MaxKeys /\ asks \in 0..MaxStarts /\ now \in 0..MaxTicks
  /\ ws \in Workspaces /\ srv \in [Keys -> [n : 0..(MaxStarts * MaxSends), at : Times, replayed : BOOLEAN]]
  /\ run \in [Runs -> [pc : Steps, key : 0..MaxKeys, exposed : BOOLEAN, sent : BOOLEAN, chosen : BOOLEAN, flag : BOOLEAN, paid : SUBSET Keys, since : Times, sends : 0..MaxSends,
                       seen : Entries, out : Outcomes]]
  /\ agreed \subseteq Keys /\ silent \in BOOLEAN /\ last \in {0} \cup Runs
  /\ lock \in {0} \cup Runs /\ starts \in 0..MaxStarts /\ crashes \in 0..MaxCrashes

Init ==
  /\ entry = NoEntry /\ minted = 0 /\ asks = 0 /\ now = 0 /\ ws \in Workspaces
  /\ srv = [k \in Keys |-> [n |-> 0, at |-> Never, replayed |-> FALSE]]
  /\ run = [r \in Runs |-> Off] /\ lock = 0 /\ starts = 0 /\ crashes = 0
  /\ agreed = {} /\ silent = FALSE /\ last = 0

Set(r, new) == run' = [run EXCEPT ![r] = new]
Go(r, step) == Set(r, [run[r] EXCEPT !.pc = step])
End(r) == Set(r, Off)
\* The journal's lock: taken with a read, given back with the write that ends it.
CanLock == JournalIsLocked => lock = 0
Take(r) == lock' = IF JournalIsLocked THEN r ELSE lock
Give(r) == lock' = IF lock = r THEN 0 ELSE lock

\* entry.settle: a send with no recorded outcome counts as one that may be billed.
Settled(e) == [e EXCEPT !.exp = IF e.pend # Never /\ (e.exp = Never \/ e.pend < e.exp) THEN e.pend ELSE e.exp,
                        !.pend = Never]
Old(t) == t # Never /\ now - t >= 1
Pending == IF PendingBeforeSend THEN now ELSE Never

(* ---- the user ---- *)
YouSign(r) ==
  /\ run[r].pc = "off" /\ starts < MaxStarts /\ starts' = starts + 1
  /\ Set(r, [Off EXCEPT !.pc = "read", !.paid = {k \in Keys : srv[k].n > 0}]) /\ UNCHANGED user
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, crashes>>
YouSignWithNewKey(r) ==
  /\ run[r].pc = "off" /\ starts < MaxStarts /\ entry.key # 0 /\ minted < MaxKeys
  /\ starts' = starts + 1 /\ asks' = asks + 1 /\ Set(r, [Off EXCEPT !.pc = "replace", !.flag = TRUE]) /\ UNCHANGED user
  /\ UNCHANGED <<entry, minted, now, ws, srv, lock, crashes>>
\* With --idempotency-key: one that lps named, or a new one.
YouSignWithYourKey(r) ==
  /\ run[r].pc = "off" /\ starts < MaxStarts /\ starts' = starts + 1
  /\ \E k \in 1..minted + 1 :
       /\ k <= MaxKeys /\ Set(r, [Off EXCEPT !.pc = "choose", !.key = k, !.flag = TRUE])
       /\ asks' = asks + 1 /\ minted' = IF k > minted THEN k ELSE minted
  /\ UNCHANGED user /\ UNCHANGED <<entry, now, ws, srv, lock, crashes>>

\* A user who asks for a key means to pay for it. What they agreed to before is not what they want now, unless
\* another run took its key since.
Agrees(r, k) == IF ~run[r].flag THEN agreed ELSE IF last' = r THEN {k} ELSE agreed \cup {k}

(* ---- journal.acquire ---- *)
ReadsEntry(r) ==
  LET e == Settled(entry) IN
  /\ run[r].pc = "read" /\ CanLock
  /\ IF entry.key = 0 \/ (entry.alien /\ ~IsSent(entry)) THEN Go(r, "create") /\ Take(r)
     ELSE IF entry.chosen /\ e.exp # Never /\ ~e.done /\ KilledChoiceIsAsked THEN End(r) /\ UNCHANGED lock
     ELSE IF e.alien /\ e.exp # Never THEN End(r) /\ UNCHANGED lock
     ELSE IF (e.starter /\ e.exp # Never) \/ (OldKeyIsRefused /\ Old(e.exp)) THEN End(r) /\ UNCHANGED lock
     ELSE Set(r, [run[r] EXCEPT !.pc = "save", !.seen = [e EXCEPT !.pend = Pending]]) /\ Take(r)
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, starts, crashes>>
Replaced(e) == IF ReplacedSendStays /\ IsSent(e) THEN Top(e) ELSE NoSend
Keep(r) == [Off EXCEPT !.flag = run[r].flag, !.paid = run[r].paid]
New(k, rest) == [NoEntry EXCEPT !.key = k, !.pend = Pending, !.rest = rest]
Minted(r, rest) ==
  /\ minted < MaxKeys /\ minted' = minted + 1 /\ entry' = New(minted + 1, rest)
  /\ Set(r, [Keep(r) EXCEPT !.pc = "send", !.key = minted + 1, !.since = now])
  /\ last' = (IF run[r].flag THEN r ELSE last) /\ agreed' = Agrees(r, minted + 1)
CreatesEntry(r) ==
  /\ run[r].pc = "create" /\ Give(r)
  /\ IF entry.key = 0 \/ (entry.alien /\ ~IsSent(entry) /\ minted < MaxKeys) \/ ~MintNeverReplaces THEN Minted(r, NoSend)
     ELSE IF entry.alien /\ ~IsSent(entry) THEN End(r) /\ UNCHANGED <<entry, minted, agreed, last>> \* the model has no more keys
     ELSE Go(r, "read") /\ UNCHANGED <<entry, minted, agreed, last>>
  /\ UNCHANGED <<silent, asks, now, ws, srv, starts, crashes>>
ReplacesEntry(r) ==
  /\ run[r].pc = "replace" /\ CanLock /\ Minted(r, Replaced(entry))
  /\ UNCHANGED <<silent, asks, now, ws, srv, lock, starts, crashes>>
\* entry.counts: the API may have taken the chosen key, so it goes before the one that it was chosen over.
Counts(e) == IF e.chosen THEN [rest |-> Top(e), chosen |-> FALSE, dead |-> FALSE] @@ e.rest ELSE e
\* What is known of the key stays with it, and until the send has an outcome the other one counts.
Chosen(k) ==
  LET e == entry
      new == [NoSend EXCEPT !.key = k, !.pend = Pending, !.alien = TRUE]
      again(x) == [Settled(x) EXCEPT !.pend = Pending]
  IN IF e.key = k THEN again(e)
     ELSE IF e.rest.key = k THEN [e EXCEPT !.rest = again(e.rest), !.chosen = TRUE, !.dead = e.chosen]
     ELSE IF IsSent(e) THEN [e EXCEPT !.rest = new, !.chosen = TRUE, !.dead = FALSE]
     ELSE [rest |-> NoSend, chosen |-> FALSE, dead |-> FALSE] @@ new
FirstSent(k) == IF entry.key = k THEN Settled(entry).exp ELSE IF entry.rest.key = k THEN Settled(entry.rest).exp ELSE Never
ChoosesKey(r) ==
  LET k == run[r].key
      exp == FirstSent(k)
  IN
  /\ run[r].pc = "choose"
  /\ Set(r, [Keep(r) EXCEPT !.pc = "ask", !.key = k, !.exposed = TRUE, !.chosen = TRUE,
                         !.since = IF ChosenKeyIsKept /\ exp # Never THEN exp ELSE now])
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>
TakesKey(r) ==
  /\ run[r].pc = "take" /\ CanLock /\ Set(r, [run[r] EXCEPT !.pc = "send", !.chosen = FALSE])
  /\ entry' = IF ~ChosenKeyIsKept THEN entry ELSE IF ChosenKeyWaits THEN Chosen(run[r].key) ELSE Counts(Chosen(run[r].key))
  /\ last' = r /\ UNCHANGED <<agreed, silent, minted, asks, now, ws, srv, lock, starts, crashes>>
SavesEntry(r) ==
  LET e == run[r].seen IN
  /\ run[r].pc = "save" /\ entry' = e /\ Give(r)
  /\ Set(r, [Keep(r) EXCEPT !.pc = IF e.exp # Never THEN "ask" ELSE "send", !.key = e.key, !.exposed = e.exp # Never,
                         !.since = IF e.exp # Never THEN e.exp ELSE now])
  /\ UNCHANGED user /\ UNCHANGED <<minted, asks, now, ws, srv, starts, crashes>>

(* ---- sendBilled ---- *)
Record(r, out) == Set(r, [run[r] EXCEPT !.pc = "record", !.out = out])
\* A chosen key that is not sent leaves the entry as it is.
Refuses(r, out) == IF run[r].chosen THEN End(r) ELSE Record(r, out)
TooOld(r) == (run[r].exposed \/ AgeCountsFromLease) /\ Old(run[r].since)
AsksWorkspace(r) ==
  /\ run[r].pc = "ask"
  /\ \/ /\ ws = "approved" \/ ~WorkspaceAskedFirst
        /\ IF FirstSendChecksAge /\ TooOld(r) THEN Refuses(r, "clean") ELSE Go(r, IF run[r].chosen THEN "take" ELSE "send")
     \/ ws = "starter" /\ WorkspaceAskedFirst /\ Refuses(r, "starter")
     \/ WorkspaceAskedFirst /\ Refuses(r, "clean") \* no answer, or a refusal: nothing is sent
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>

\* The server. An approved workspace gets one free replay of a key that is less than a day old, and a
\* starter workspace is billed for every request.
Known(k) == ws = "approved" /\ srv[k].n > 0 /\ ~Old(srv[k].at)
Used(k) == Known(k) /\ srv[k].replayed
Admits(k) ==
  /\ ~Used(k)
  /\ srv' = [srv EXCEPT ![k] = IF Known(k) THEN [@ EXCEPT !.replayed = TRUE]
                               ELSE [n |-> @.n + 1, at |-> now, replayed |-> FALSE]]
\* A user who chose a key means to pay for it from the send that may count.
YouPay(r) ==
  LET k == run[r].key IN
  /\ UNCHANGED last /\ agreed' = Agrees(r, k)
  /\ silent' = (silent \/ (srv'[k].n > srv[k].n /\ ~run[r].flag /\ k \notin agreed /\ run[r].paid \ {k} # {}))
Sent(r) == [run[r] EXCEPT !.sends = @ + 1]
Exposed(r) == [Sent(r) EXCEPT !.exposed = TRUE, !.sent = TRUE]
CanSend(r) == run[r].pc = "send" /\ run[r].sends < MaxSends

Refused(r) == \* no connection, or a refusal before admission, as maybeAdmitted lists them
  /\ CanSend(r) /\ Set(r, [Sent(r) EXCEPT !.pc = "refused"])
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>
Answered(r) == \* the file came, and it was written, or it could not be
  /\ CanSend(r) /\ Admits(run[r].key)
  /\ \E out \in {"delivered", "unsure"} : Set(r, [Exposed(r) EXCEPT !.pc = "record", !.out = out])
  /\ YouPay(r) /\ UNCHANGED <<entry, minted, asks, now, ws, lock, starts, crashes>>
AnswerLost(r) == \* admitted or not, lps cannot tell
  /\ CanSend(r) /\ (Admits(run[r].key) \/ UNCHANGED srv) /\ Set(r, [Exposed(r) EXCEPT !.pc = "lost"])
  /\ YouPay(r) /\ UNCHANGED <<entry, minted, asks, now, ws, lock, starts, crashes>>
KeyUsed(r) == \* 409 idempotency_key_used
  /\ CanSend(r) /\ Used(run[r].key) /\ Set(r, [Exposed(r) EXCEPT !.pc = "record", !.out = "unsure"])
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>

WaitsToRetry(r) ==
  /\ run[r].sends < MaxSends
  /\ \/ run[r].pc = "refused"
     \/ run[r].pc = "lost" /\ (ws = "approved" \/ ~StarterNotRetried)
  /\ Go(r, "wait")
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>
Unsure(r) == IF run[r].sent THEN "unsure" ELSE "clean"
WaitEnds(r) ==
  /\ run[r].pc = "wait"
  /\ IF RetryChecksAge /\ TooOld(r) THEN Record(r, Unsure(r)) ELSE Go(r, "send")
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>
Stops(r) ==
  /\ run[r].pc \in {"refused", "lost", "wait"}
  /\ Record(r, Unsure(r)) \/ (run[r].pc = "lost" /\ ws = "starter" /\ Record(r, "starter"))
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>

(* ---- journal.update ---- *)
ReadsForOutcome(r) ==
  /\ run[r].pc = "record" /\ CanLock
  /\ IF OutcomeNamesKey /\ run[r].key \notin {entry.key, entry.rest.key} THEN End(r) /\ UNCHANGED lock
     ELSE Set(r, [run[r] EXCEPT !.pc = "write", !.seen = entry]) /\ Take(r)
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, starts, crashes>>
\* A refused chosen key was not sent, whatever its caller thinks of it. "clean" leaves what an earlier run saw.
Change(e, out) ==
  CASE out = "clean" \/ (out = "unsure" /\ ~LostSendIsKept) -> [e EXCEPT !.pend = Never]
    [] out = "unsure"    -> Settled(e)
    [] out = "starter"   -> [Settled(e) EXCEPT !.starter = TRUE]
    [] out = "delivered" -> [Settled(e) EXCEPT !.done = TRUE, !.starter = (ws = "starter")]
\* After a refusal, the send that this key took the place of counts again.
Updated(e, k, out) ==
  LET inRest == e.rest.key = k /\ e.key # k
      top == IF OutcomeNamesKey /\ e.key # k THEN e ELSE Change(e, out)
      rest == IF inRest THEN Change(e.rest, out) ELSE e.rest
      new == [top EXCEPT !.rest = IF IsSent(rest) THEN rest ELSE NoSend, !.chosen = @ /\ (~inRest \/ out # "clean" \/ e.dead)]
  IN IF inRest /\ out # "clean" THEN (IF LastChoiceCounts THEN Counts(new) ELSE [new EXCEPT !.chosen = FALSE, !.dead = FALSE])
     ELSE IF ~IsSent(top) /\ IsSent(rest) THEN [rest |-> NoSend, chosen |-> FALSE, dead |-> FALSE] @@ rest
     ELSE new
WritesOutcome(r) ==
  /\ run[r].pc = "write" /\ entry' = Updated(run[r].seen, run[r].key, run[r].out) /\ Give(r) /\ End(r)
  /\ UNCHANGED user /\ UNCHANGED <<minted, asks, now, ws, srv, starts, crashes>>

(* ---- the environment ---- *)
Killed(r) ==
  /\ run[r].pc # "off" /\ crashes < MaxCrashes /\ crashes' = crashes + 1 /\ End(r) /\ Give(r)
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, now, ws, srv, starts>>
\* Steps of a few milliseconds do not span a day. The waits, the usage check and a hanging request do.
DayPasses ==
  /\ now < MaxTicks /\ now' = now + 1
  /\ SleepsAnywhere \/ \A r \in Runs : run[r].pc \in {"off", "ask", "refused", "lost", "wait"}
  /\ UNCHANGED user /\ UNCHANGED <<entry, minted, asks, ws, srv, run, lock, starts, crashes>>

Next == DayPasses \/ \E r \in Runs :
  \/ YouSign(r) \/ YouSignWithNewKey(r) \/ YouSignWithYourKey(r) \/ ChoosesKey(r) \/ TakesKey(r) \/ ReadsEntry(r) \/ CreatesEntry(r) \/ ReplacesEntry(r) \/ SavesEntry(r)
  \/ AsksWorkspace(r) \/ Refused(r) \/ Answered(r) \/ AnswerLost(r) \/ KeyUsed(r) \/ WaitsToRetry(r) \/ WaitEnds(r)
  \/ Stops(r) \/ ReadsForOutcome(r) \/ WritesOutcome(r) \/ Killed(r)
Spec == Init /\ [][Next]_vars

(* ---- what the user is promised ---- *)
\* One key is billed once. Harm: the user pays twice for a file and nothing told them.
KeyIsChargedOnce == \A k \in Keys : srv[k].n <= 1
\* A key that was billed is in the journal as one that may be. Harm: a later run takes it for unused.
BilledKeyIsKnown == entry.key # 0 /\ srv[entry.key].n > 0 => IsSent(entry)
\* When the journal says that nothing was sent, nothing was billed. Harm: the next run is billed again, and nothing asked.
UnsentMeansUnbilled == ~IsSent(entry) => \A k \in Keys : srv[k].n = 0 \/ \E r \in Runs : run[r].key = k
\* The entry has the key made last, once that was sent. Harm: the newest signature is billed and cannot be fetched again.
NewestKeyIsKept == minted > 0 /\ srv[minted].n > 0 => minted \in {entry.key, entry.rest.key}
\* A second key is made only when the user asks for one. Harm: two signatures for one request.
KeysAreAsked == minted <= 1 + asks
\* A run without a flag is not billed for one key when another was billed before it started. Harm: the file is
\* signed and paid for already, and the next plain run pays again.
SecondBillIsAsked == ~silent
=============================================================================
