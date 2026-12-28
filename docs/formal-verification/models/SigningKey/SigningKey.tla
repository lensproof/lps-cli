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
(*                     done = DeliveredAt is set                           *)
(*   run[r]            one lps process: pc is the step it is at, key,      *)
(*                     exposed and since what it knows of the key, seen    *)
(*                     the entry it read and is about to write             *)
(*   ReadsEntry        journal.acquire, the read and the refusals          *)
(*   CreatesEntry      journal.mint without replace (a link, which fails   *)
(*                     when an entry is there)                             *)
(*   ReplacesEntry     journal.mint with replace, for --new-key            *)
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
EXTENDS Integers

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
  MintNeverReplaces    \* two runs that start together share the first one's key

VARIABLES entry, minted, asks, now, ws, srv, run, lock, starts, crashes
vars == <<entry, minted, asks, now, ws, srv, run, lock, starts, crashes>>

Never == -1
Keys == 1..MaxKeys
Times == {Never} \cup 0..MaxTicks
NoEntry == [key |-> 0, exp |-> Never, pend |-> Never, starter |-> FALSE, done |-> FALSE]
Entries == [key : 0..MaxKeys, exp : Times, pend : Times, starter : BOOLEAN, done : BOOLEAN]
Off == [pc |-> "off", key |-> 0, exposed |-> FALSE, since |-> Never, sends |-> 0, seen |-> NoEntry, out |-> "none"]
Steps == {"off", "read", "create", "replace", "save", "ask", "send", "refused", "lost", "wait", "record", "write"}
Outcomes == {"none", "clean", "unsure", "delivered", "starter"}

TypeOK ==
  /\ entry \in Entries /\ minted \in 0..MaxKeys /\ asks \in 0..MaxStarts /\ now \in 0..MaxTicks
  /\ ws \in Workspaces /\ srv \in [Keys -> [n : 0..(MaxStarts * MaxSends), at : Times, replayed : BOOLEAN]]
  /\ run \in [Runs -> [pc : Steps, key : 0..MaxKeys, exposed : BOOLEAN, since : Times, sends : 0..MaxSends,
                       seen : Entries, out : Outcomes]]
  /\ lock \in {0} \cup Runs /\ starts \in 0..MaxStarts /\ crashes \in 0..MaxCrashes

Init ==
  /\ entry = NoEntry /\ minted = 0 /\ asks = 0 /\ now = 0 /\ ws \in Workspaces
  /\ srv = [k \in Keys |-> [n |-> 0, at |-> Never, replayed |-> FALSE]]
  /\ run = [r \in Runs |-> Off] /\ lock = 0 /\ starts = 0 /\ crashes = 0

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
  /\ run[r].pc = "off" /\ starts < MaxStarts /\ starts' = starts + 1 /\ Go(r, "read")
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, crashes>>
YouSignWithNewKey(r) ==
  /\ run[r].pc = "off" /\ starts < MaxStarts /\ entry.key # 0 /\ minted < MaxKeys
  /\ starts' = starts + 1 /\ asks' = asks + 1 /\ Go(r, "replace")
  /\ UNCHANGED <<entry, minted, now, ws, srv, lock, crashes>>

(* ---- journal.acquire ---- *)
ReadsEntry(r) ==
  LET e == Settled(entry) IN
  /\ run[r].pc = "read" /\ CanLock
  /\ IF entry.key = 0 THEN Go(r, "create") /\ Take(r)
     ELSE IF (e.starter /\ e.exp # Never) \/ (OldKeyIsRefused /\ Old(e.exp)) THEN End(r) /\ UNCHANGED lock
     ELSE Set(r, [run[r] EXCEPT !.pc = "save", !.seen = [e EXCEPT !.pend = Pending]]) /\ Take(r)
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, starts, crashes>>
New(k) == [NoEntry EXCEPT !.key = k, !.pend = Pending]
Minted(r) ==
  /\ minted < MaxKeys /\ minted' = minted + 1 /\ entry' = New(minted + 1)
  /\ Set(r, [Off EXCEPT !.pc = "send", !.key = minted + 1, !.since = now])
CreatesEntry(r) ==
  /\ run[r].pc = "create" /\ Give(r)
  /\ IF entry.key = 0 \/ ~MintNeverReplaces THEN Minted(r) ELSE Go(r, "read") /\ UNCHANGED <<entry, minted>>
  /\ UNCHANGED <<asks, now, ws, srv, starts, crashes>>
ReplacesEntry(r) ==
  /\ run[r].pc = "replace" /\ CanLock /\ Minted(r)
  /\ UNCHANGED <<asks, now, ws, srv, lock, starts, crashes>>
SavesEntry(r) ==
  LET e == run[r].seen IN
  /\ run[r].pc = "save" /\ entry' = e /\ Give(r)
  /\ Set(r, [Off EXCEPT !.pc = IF e.exp # Never THEN "ask" ELSE "send", !.key = e.key, !.exposed = e.exp # Never,
                         !.since = IF e.exp # Never THEN e.exp ELSE now])
  /\ UNCHANGED <<minted, asks, now, ws, srv, starts, crashes>>

(* ---- sendBilled ---- *)
Record(r, out) == Set(r, [run[r] EXCEPT !.pc = "record", !.out = out])
TooOld(r) == (run[r].exposed \/ AgeCountsFromLease) /\ Old(run[r].since)
AsksWorkspace(r) ==
  /\ run[r].pc = "ask"
  /\ \/ /\ ws = "approved" \/ ~WorkspaceAskedFirst
        /\ IF FirstSendChecksAge /\ TooOld(r) THEN Record(r, "clean") ELSE Go(r, "send")
     \/ ws = "starter" /\ WorkspaceAskedFirst /\ Record(r, "starter")
     \/ WorkspaceAskedFirst /\ Record(r, "clean") \* no answer, or a refusal: nothing is sent
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>

\* The server. An approved workspace gets one free replay of a key that is less than a day old, and a
\* starter workspace is billed for every request.
Known(k) == ws = "approved" /\ srv[k].n > 0 /\ ~Old(srv[k].at)
Used(k) == Known(k) /\ srv[k].replayed
Admits(k) ==
  /\ ~Used(k)
  /\ srv' = [srv EXCEPT ![k] = IF Known(k) THEN [@ EXCEPT !.replayed = TRUE]
                               ELSE [n |-> @.n + 1, at |-> now, replayed |-> FALSE]]
Sent(r) == [run[r] EXCEPT !.sends = @ + 1]
Exposed(r) == [Sent(r) EXCEPT !.exposed = TRUE]
CanSend(r) == run[r].pc = "send" /\ run[r].sends < MaxSends

Refused(r) == \* no connection, or a refusal before admission, as maybeAdmitted lists them
  /\ CanSend(r) /\ Set(r, [Sent(r) EXCEPT !.pc = "refused"])
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>
Answered(r) == \* the file came, and it was written, or it could not be
  /\ CanSend(r) /\ Admits(run[r].key)
  /\ \E out \in {"delivered", "unsure"} : Set(r, [Exposed(r) EXCEPT !.pc = "record", !.out = out])
  /\ UNCHANGED <<entry, minted, asks, now, ws, lock, starts, crashes>>
AnswerLost(r) == \* admitted or not, lps cannot tell
  /\ CanSend(r) /\ (Admits(run[r].key) \/ UNCHANGED srv) /\ Set(r, [Exposed(r) EXCEPT !.pc = "lost"])
  /\ UNCHANGED <<entry, minted, asks, now, ws, lock, starts, crashes>>
KeyUsed(r) == \* 409 idempotency_key_used
  /\ CanSend(r) /\ Used(run[r].key) /\ Set(r, [Exposed(r) EXCEPT !.pc = "record", !.out = "unsure"])
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>

WaitsToRetry(r) ==
  /\ run[r].sends < MaxSends
  /\ \/ run[r].pc = "refused"
     \/ run[r].pc = "lost" /\ (ws = "approved" \/ ~StarterNotRetried)
  /\ Go(r, "wait")
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>
Unsure(r) == IF run[r].exposed THEN "unsure" ELSE "clean"
WaitEnds(r) ==
  /\ run[r].pc = "wait"
  /\ IF RetryChecksAge /\ TooOld(r) THEN Record(r, Unsure(r)) ELSE Go(r, "send")
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>
Stops(r) ==
  /\ run[r].pc \in {"refused", "lost", "wait"}
  /\ Record(r, Unsure(r)) \/ (run[r].pc = "lost" /\ ws = "starter" /\ Record(r, "starter"))
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, lock, starts, crashes>>

(* ---- journal.update ---- *)
ReadsForOutcome(r) ==
  /\ run[r].pc = "record" /\ CanLock
  /\ IF OutcomeNamesKey /\ entry.key # run[r].key THEN End(r) /\ UNCHANGED lock
     ELSE Set(r, [run[r] EXCEPT !.pc = "write", !.seen = entry]) /\ Take(r)
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, starts, crashes>>
Change(e, out) ==
  CASE out = "clean" \/ (out = "unsure" /\ ~LostSendIsKept) -> [e EXCEPT !.pend = Never]
    [] out = "unsure"    -> Settled(e)
    [] out = "starter"   -> [Settled(e) EXCEPT !.starter = TRUE]
    [] out = "delivered" -> [Settled(e) EXCEPT !.done = TRUE, !.starter = (ws = "starter")]
WritesOutcome(r) ==
  /\ run[r].pc = "write" /\ entry' = Change(run[r].seen, run[r].out) /\ Give(r) /\ End(r)
  /\ UNCHANGED <<minted, asks, now, ws, srv, starts, crashes>>

(* ---- the environment ---- *)
Killed(r) ==
  /\ run[r].pc # "off" /\ crashes < MaxCrashes /\ crashes' = crashes + 1 /\ End(r) /\ Give(r)
  /\ UNCHANGED <<entry, minted, asks, now, ws, srv, starts>>
\* Steps of a few milliseconds do not span a day. The waits, the usage check and a hanging request do.
DayPasses ==
  /\ now < MaxTicks /\ now' = now + 1
  /\ SleepsAnywhere \/ \A r \in Runs : run[r].pc \in {"off", "ask", "refused", "lost", "wait"}
  /\ UNCHANGED <<entry, minted, asks, ws, srv, run, lock, starts, crashes>>

Next == DayPasses \/ \E r \in Runs :
  \/ YouSign(r) \/ YouSignWithNewKey(r) \/ ReadsEntry(r) \/ CreatesEntry(r) \/ ReplacesEntry(r) \/ SavesEntry(r)
  \/ AsksWorkspace(r) \/ Refused(r) \/ Answered(r) \/ AnswerLost(r) \/ KeyUsed(r) \/ WaitsToRetry(r) \/ WaitEnds(r)
  \/ Stops(r) \/ ReadsForOutcome(r) \/ WritesOutcome(r) \/ Killed(r)
Spec == Init /\ [][Next]_vars

(* ---- what the user is promised ---- *)
\* One key is billed once. Harm: the user pays twice for a file and nothing told them.
KeyIsChargedOnce == \A k \in Keys : srv[k].n <= 1
\* A key that was billed is in the journal as one that may be. Harm: a later run takes it for unused.
BilledKeyIsKnown == entry.key # 0 /\ srv[entry.key].n > 0 => entry.exp # Never \/ entry.pend # Never
\* The entry holds the key made last. Harm: the newest signature is billed and cannot be fetched again.
NewestKeyIsKept == entry.key = minted
\* A second key is made only when the user asks for one. Harm: two signatures for one request.
KeysAreAsked == minted <= 1 + asks
=============================================================================
