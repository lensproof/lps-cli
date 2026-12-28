------------------------------ MODULE TwoEntries ------------------------------
(***************************************************************************)
(* One marked copy of a photo that can have several journal entries: made  *)
(* with --photo-key-from and without, with two records keys, or without    *)
(* one. An lps before v0.7.0 keeps its entries in the old folder, so it    *)
(* and this lps do not see each other's until a run of this one moves      *)
(* them. A run can die, be refused, or lose the answer. This lps runs as   *)
(* often as it likes until the Idempotency-Keys of the model run out.      *)
(*                                                                         *)
(* Code map (function names, because line numbers go stale):               *)
(*   Ways              the journal.Copy of each command, all of one photo  *)
(*   was[w], here[w]   the entry of w in the old and in the state folder   *)
(*   entry             type entry: key, exp = ExposedAt, pend = PendingAt, *)
(*                     done = DeliveredAt with Once, touch = TouchedAt,    *)
(*                     rest = Others, beside = Beside                      *)
(*   Known, Same       Copy.read, and yes and same in FindCopy             *)
(*   Starts            cmd.journal: the whole move. FolderMove has its     *)
(*                     steps, and Merged is merge in copies.go             *)
(*   Unasked           entry.unasked                                       *)
(*   Decision          FindCopy, hasLabel and acquire, in this order, all  *)
(*                     under the journal's lock                            *)
(*   Finds             runCopy with that decision, and AcquireCopy         *)
(*   Sends, Records    sendBilled, then Outcome or DeliveredCopy through   *)
(*                     Journal.update                                      *)
(*   OldFinds, OldRecords                                                  *)
(*                     the same functions in lps v0.6.0                    *)
(***************************************************************************)
EXTENDS Integers, Sequences, FiniteSets, TLC

CONSTANTS
  New, Old,         \* the processes of this lps that can overlap, and the one of lps v0.6.0
  Ways,             \* some of the ways in Way
  MaxKeys, MaxOldStarts,
  \* Behavior constants: TRUE is the shipping code. Each mutant sets one FALSE.
  UnsentAsks,       \* a copy that was not sent yet is refused beside an entry that may be the same copy
  TwoKeysAsk,       \* a copy that may be lost is asked about when its own entry has another key
  EntriesAsk,       \* and when another entry may be the same copy
  UnknownAsks,      \* an entry that does not open may be the same copy
  EveryKeyAsks,     \* all keys of the other entry count, and not only the first
  ListIsRead,       \* a key that lps saw as it first sent this one is not asked about
  ListCountsBoth,   \* nor is one that was first sent beside this one
  ListHasAll,       \* the list has the entries for other people too
  ListHasEveryKey,  \* and every key of an entry
  MadeOneFirst,     \* a copy that is there is named before any question
  LastOneStays,     \* --new-copy keeps the send that counted before it
  WaitingStay,      \* and when that one has no answer yet, the ones before it too
  UnaskedStay,      \* and each one that nobody was asked about beside another send
  MadeOneStays      \* and the newest one that made a copy

VARIABLES was, here, minted, way, asked, seen, told, billed, made, run, clock, olds, twice, needless, hidden
ghosts == <<asked, seen, told, twice, needless, hidden>>
vars == <<was, here, minted, way, billed, made, run, clock, olds, ghosts>>

Keys == 1..MaxKeys
Runs == New \cup {Old}
Way(w) ==
  CASE w = "dana"       -> [who |-> "dana", seal |-> "k1"]
    [] w = "dana from"  -> [who |-> "dana", seal |-> "k1"] \* with --photo-key-from
    [] w = "dana k2"    -> [who |-> "dana", seal |-> "k2"] \* with another records key
    [] w = "dana plain" -> [who |-> "dana", seal |-> ""]   \* with --plain-record
    [] w = "sam"        -> [who |-> "sam", seal |-> "k1"]
    [] w = "sam k2"     -> [who |-> "sam", seal |-> "k2"]
Known(w, n) == Way(n).seal \in {"", Way(w).seal}
Same(w, n) == Known(w, n) /\ Way(n).who = Way(w).who
SamePerson(k, o) == Way(way[k]).who = Way(way[o]).who

None == [key |-> 0, exp |-> FALSE, pend |-> FALSE, done |-> FALSE, touch |-> 0, beside |-> {}, rest |-> <<>>]
Off == [pc |-> "off", way |-> "", new |-> FALSE, key |-> 0, out |-> "", paid |-> {}]
MaybeSent(e) == ~e.done /\ (e.exp \/ e.pend)
Sent(e) == e.done \/ e.exp \/ e.pend
All(e) == IF e.key = 0 THEN <<>> ELSE <<[e EXCEPT !.rest = <<>>]>> \o e.rest
KeysOf(e) == {All(e)[i].key : i \in DOMAIN All(e)}
Elems(s) == {s[i] : i \in DOMAIN s}

IsEntry(e) ==
  /\ e.key \in 0..MaxKeys /\ e.exp \in BOOLEAN /\ e.pend \in BOOLEAN /\ e.done \in BOOLEAN /\ e.beside \subseteq Keys
  /\ e.touch \in 0..clock /\ Len(e.rest) < MaxKeys
TypeOK ==
  /\ DOMAIN was = Ways /\ DOMAIN here = Ways /\ \A w \in Ways : IsEntry(was[w]) /\ IsEntry(here[w])
  /\ \A w \in Ways : was[w].rest = <<>> /\ was[w].beside = {} \* lps v0.6.0 knows neither
  /\ \A w \in Ways : \A e \in Elems(here[w].rest) : IsEntry(e) /\ e.rest = <<>> /\ Sent(e)
  /\ olds \in 0..MaxOldStarts /\ minted \in 0..MaxKeys /\ billed \subseteq 1..minted /\ made \subseteq billed /\ asked \subseteq 1..minted
  /\ \A r \in Runs : run[r].pc \in {"off", "find", "send", "record"} /\ run[r].key \in 0..minted

Init ==
  /\ was = [w \in Ways |-> None] /\ here = [w \in Ways |-> None] /\ minted = 0 /\ way = [k \in Keys |-> ""]
  /\ asked = {} /\ seen = [k \in Keys |-> {}] /\ told = [w \in Ways |-> 0] /\ billed = {} /\ made = {} /\ run = [r \in Runs |-> Off] /\ clock = 0 /\ olds = 0
  /\ twice = FALSE /\ needless = FALSE /\ hidden = FALSE

Set(r, new) == run' = [run EXCEPT ![r] = new]

(* ---- the move ---- *)
\* entry.before
Before(a, b) == IF Sent(a) # Sent(b) THEN Sent(a) ELSE a.touch > b.touch
Merged(a, b) ==
  LET all == SortSeq(All(a) \o All(b), Before) IN
  IF b = None THEN a ELSE [all[1] EXCEPT !.rest = SelectSeq(Tail(all), Sent)]
Starts(r) ==
  /\ run[r].pc = "off" /\ r # Old
  /\ \E w \in Ways, new \in BOOLEAN :
       Set(r, [Off EXCEPT !.pc = "find", !.way = w, !.new = new, !.paid = IF new THEN {} ELSE billed])
  /\ here' = [w \in Ways |-> Merged(here[w], was[w])] /\ was' = [w \in Ways |-> None]
  /\ UNCHANGED <<minted, way, billed, made, clock, olds, ghosts>>

(* ---- the decision ---- *)
\* Which keys of the other entry, all sent, nobody was asked about beside e.
Counted(other) == LET all == All(other) IN IF EveryKeyAsks \/ all = <<>> THEN Elems(all) ELSE {all[1]}
Unlisted(e, o) == ~ListIsRead \/ o.key \notin e.beside
Exists(e, other, same) == {o \in Counted(other) : same /\ o.done /\ Unlisted(e, o)}
Asks(e, other) == {o \in Counted(other) : Unlisted(e, o) /\ (~ListCountsBoth \/ e.key \notin o.beside)}

\* A record is kept of each copy that was made. hasLabel stops at one for this person, and at one that does not open.
HasLabel(w) == \E k \in made : ~Known(w, way[k]) \/ Same(w, way[k])

\* "mint" and "send" go on. "exists" names a copy, "asks" is the question about two keys, "no" is any other refusal.
Decision(w, new) ==
  LET e == here[w]
      others == {n \in Ways \ {w} : Sent(here[n])}
      near == {n \in others : Same(w, n) \/ (UnknownAsks /\ ~Known(w, n))}
      unclear == \E n \in others : Same(w, n) \/ (~Known(w, n) /\ MaybeSent(here[n]))
      ownMade == {o \in Elems(e.rest) : o.done /\ Unlisted(e, o)}
      ownAsks == {o \in Elems(e.rest) : Unlisted(e, o) /\ (~ListCountsBoth \/ e.key \notin o.beside)}
      thereMade == UNION {Exists(e, here[n], Same(w, n)) : n \in near}
      thereAsks == UNION {Asks(e, here[n]) : n \in near}
  IN
  IF new THEN "mint"
  ELSE IF ~Sent(e) THEN IF (UnsentAsks /\ unclear) \/ HasLabel(w) THEN "no" ELSE IF e.key = 0 THEN "mint" ELSE "send"
  ELSE IF e.done THEN "exists"
  ELSE IF TwoKeysAsk /\ ownMade # {} THEN "exists"
  ELSE IF EntriesAsk /\ MadeOneFirst /\ thereMade # {} THEN "exists"
  ELSE IF EntriesAsk /\ thereAsks # {} THEN "asks"
  ELSE IF TwoKeysAsk /\ ownAsks # {} THEN "asks"
  ELSE IF EntriesAsk /\ thereMade # {} THEN "exists"
  ELSE "send"

\* What the code knows when it first sends a key: every other sent entry of the photo.
SentKeys(S) == UNION {KeysOf(here[n]) : n \in {n \in S : Sent(here[n])}}
ListFor(w) ==
  LET S == {n \in Ways \ {w} : ListHasAll \/ Same(w, n) \/ ~Known(w, n)} IN
  IF ListHasEveryKey THEN SentKeys(S) ELSE {here[n].key : n \in {n \in S : Sent(here[n])}}

\* entry.kept: what --new-copy keeps of the entry that it replaces, in the same order.
KeptOf(w) ==
  LET all == All(here[w])
      near == UNION {Elems(All(here[n])) : n \in {n \in Ways : n = w \/ (Sent(here[n]) /\ (Same(w, n) \/ ~Known(w, n)))}}
      Open(o) == \E k \in near : k.key # o.key /\ Sent(k) /\ o.key \notin k.beside /\ k.key \notin o.beside
      done == SelectSeq(all, LAMBDA o : o.done)
      first(o) == CHOOSE i \in DOMAIN all : all[i].key = o.key
      Waiting(o) == \A i \in 1..first(o) - 1 : ~all[i].exp /\ ~all[i].done
      Kept(o) == Sent(o) /\ \/ LastOneStays /\ o.key = here[w].key
                            \/ WaitingStay /\ o.key # here[w].key /\ Waiting(o)
                            \/ UnaskedStay /\ Open(o)
                            \/ MadeOneStays /\ done # <<>> /\ o.key = done[1].key
  IN SelectSeq(all, Kept)

\* For the properties. told[w] is the newest copy that an entry of w said was made, also when --new-copy has replaced it.
\* Which sent keys this lps saw as it first sent k, and which of them it cannot tell from k.
MayBeSame(w) == SentKeys({n \in Ways : Same(w, n) \/ ~Known(w, n)}) \ {here[w].key}
NotSeen(k) == {o \in Keys : o \notin seen[k] /\ k \notin seen[o]}

MadeSince(w, k) == \E n \in Ways : Same(w, n) /\ told[n] > k /\ told[n] \notin seen[k]

Finds(r) ==
  LET w == run[r].way
      e == here[w]
      do == Decision(w, run[r].new)
      first == ~e.exp /\ ~e.pend
      Saw(k) == seen' = [seen EXCEPT ![k] = SentKeys(Ways) \ {k}]
      Goes(k) == Set(r, [run[r] EXCEPT !.pc = "send", !.key = k])
      kept == IF run[r].new THEN KeptOf(w) ELSE <<>>
  IN
  /\ run[r].pc = "find" /\ r # Old /\ clock' = clock + 1
  /\ CASE do = "mint" ->
            /\ minted < MaxKeys /\ minted' = minted + 1 /\ way' = [way EXCEPT ![minted + 1] = w]
            /\ here' = [here EXCEPT ![w] = [None EXCEPT !.key = minted + 1, !.pend = TRUE, !.touch = clock + 1, !.rest = kept,
                                                             !.beside = ListFor(w) \cup {o.key : o \in Elems(kept)}]]
            /\ asked' = (IF run[r].new THEN asked \cup {minted + 1} ELSE asked)
            /\ Saw(minted + 1) /\ Goes(minted + 1) /\ UNCHANGED <<needless, hidden>>
       [] do = "send" ->
            /\ here' = [here EXCEPT ![w] = [e EXCEPT !.exp = @ \/ e.pend, !.pend = TRUE, !.touch = clock + 1,
                                                     !.beside = IF first THEN ListFor(w) ELSE @]]
            /\ (IF first THEN Saw(e.key) ELSE UNCHANGED seen)
            /\ Goes(e.key) /\ hidden' = (hidden \/ MadeSince(w, e.key)) /\ UNCHANGED <<minted, way, asked, needless>>
       [] OTHER ->
            /\ Set(r, Off) /\ UNCHANGED <<here, minted, way, asked, seen>>
            /\ needless' = (needless \/ (do = "asks" /\ MayBeSame(w) \cap NotSeen(e.key) = {}))
            /\ hidden' = (hidden \/ (do = "asks" /\ \/ \E o \in UNION {Elems(All(here[n])) : n \in {n \in Ways : Same(w, n)}} : o.done /\ o.key \notin seen[e.key]
                                                    \/ MadeSince(w, e.key)))
  /\ UNCHANGED <<was, billed, made, olds, told, twice>>

(* ---- the send ---- *)
\* The user agreed to pay for both keys when a --new-copy came after the older one, up to the newer one itself.
Agreed(k, o) ==
  \E a \in asked : SamePerson(a, k) /\ (IF k < o THEN k < a /\ a <= o ELSE o < a /\ a <= k)
Bills(r) ==
  LET k == run[r].key IN
  /\ billed' = billed \cup {k}
  /\ twice' = (twice \/ (k \notin billed /\ \E o \in run[r].paid : SamePerson(k, o) /\ ~Agreed(k, o)))
\* A replay of a billed key is free. Ages, starter workspaces and retries are in SigningKey.
Sends(r) ==
  /\ run[r].pc = "send"
  /\ \E out \in {"refused", "unsure", "made"} :
       /\ Set(r, [run[r] EXCEPT !.pc = "record", !.out = out, !.paid = {}])
       /\ \/ out # "made" /\ UNCHANGED <<billed, twice>> \* refused, or it never arrived
          \/ out # "refused" /\ Bills(r)                 \* the answer is lost, or the copy arrives
       /\ made' = IF out = "made" THEN made \cup {run[r].key} ELSE made
  /\ UNCHANGED <<was, here, minted, way, clock, olds, asked, seen, told, needless, hidden>>

Change(e, out) ==
  [e EXCEPT !.exp = @ \/ (out # "refused" /\ e.pend), !.pend = FALSE, !.done = @ \/ out = "made", !.touch = clock + 1]
\* Journal.update: the entry of key k, which can be one of the others. After a refusal the next of them comes back.
Updated(e, k, out) ==
  LET rest == SelectSeq([i \in DOMAIN e.rest |-> IF e.rest[i].key = k THEN Change(e.rest[i], out) ELSE e.rest[i]], Sent)
      changed == [(IF e.key = k THEN Change(e, out) ELSE e) EXCEPT !.rest = rest]
  IN IF ~Sent(changed) /\ rest # <<>> THEN [Head(rest) EXCEPT !.rest = Tail(rest)] ELSE changed
\* A refusal ends what the user agreed to, unless another send of the same key may be billed.
StillAsked(e, k, out) ==
  IF out = "refused" /\ ~\E o \in Elems(All(e)) : o.key = k /\ Sent(o) THEN asked \ {k} ELSE asked
Records(r) ==
  LET w == run[r].way IN
  /\ run[r].pc = "record" /\ r # Old /\ Set(r, Off)
  /\ IF run[r].key \in KeysOf(here[w])
     THEN here' = [here EXCEPT ![w] = Updated(@, run[r].key, run[r].out)] /\ clock' = clock + 1
     ELSE UNCHANGED <<here, clock>>
  /\ asked' = StillAsked(here'[w], run[r].key, run[r].out)
  /\ told' = IF run[r].out = "made" /\ run[r].key \in KeysOf(here[w]) /\ run[r].key > told[w] THEN [told EXCEPT ![w] = run[r].key] ELSE told
  /\ UNCHANGED <<was, minted, way, billed, made, olds, seen, twice, needless, hidden>>

(* ---- lps v0.6.0, which sees only the old folder ---- *)
OldFinds ==
  /\ run[Old].pc = "off" /\ olds < MaxOldStarts /\ olds' = olds + 1
  /\ \E w \in Ways, new \in BOOLEAN :
       LET e == was[w]
           unclear == \E n \in Ways \ {w} : Sent(was[n]) /\ (Same(w, n) \/ (~Known(w, n) /\ MaybeSent(was[n])))
           Goes(k) ==
             /\ Set(Old, [Off EXCEPT !.pc = "send", !.way = w, !.key = k]) /\ clock' = clock + 1
             /\ was' = [was EXCEPT ![w] = [None EXCEPT !.key = k, !.exp = (k = e.key /\ (e.exp \/ e.pend)),
                                                      !.pend = TRUE, !.touch = clock + 1]]
       IN
       /\ new \/ (~e.done /\ (Sent(e) \/ (~unclear /\ ~HasLabel(w)))) \* or it is refused, which changes nothing
       /\ IF new \/ e.key = 0
          THEN /\ minted < MaxKeys /\ minted' = minted + 1 /\ way' = [way EXCEPT ![minted + 1] = w] /\ Goes(minted + 1)
               /\ asked' = IF new THEN asked \cup {minted + 1} ELSE asked
          ELSE Goes(e.key) /\ UNCHANGED <<minted, way, asked>>
  /\ UNCHANGED <<here, billed, made, seen, told, twice, needless, hidden>>
OldRecords ==
  LET w == run[Old].way IN
  /\ run[Old].pc = "record" /\ Set(Old, Off)
  /\ IF was[w].key = run[Old].key
     THEN was' = [was EXCEPT ![w] = Change(@, run[Old].out)] /\ clock' = clock + 1
     ELSE UNCHANGED <<was, clock>> \* another run has moved the entry
  /\ asked' = StillAsked(IF was[w].key = run[Old].key THEN was'[w] ELSE here[w], run[Old].key, run[Old].out)
  /\ UNCHANGED <<here, minted, way, billed, made, olds, seen, told, twice, needless, hidden>>

Killed(r) == \* before the key is taken it leaves nothing
  /\ run[r].pc \in {"send", "record"} /\ Set(r, Off)
  /\ UNCHANGED <<was, here, minted, way, billed, made, clock, olds, ghosts>>

Next ==
  \/ OldFinds \/ OldRecords
  \/ \E r \in Runs : Starts(r) \/ Finds(r) \/ Sends(r) \/ Records(r) \/ Killed(r)
Spec == Init /\ [][Next]_vars

(* ---- fewer states, the same behavior ---- *)
\* Only the order of the touch times of one copy's entries counts. A key that no entry and no run has does not come back.
Relevant ==
  LET held == {run[r].key : r \in Runs}
      there == held \cup UNION {KeysOf(here[w]) \cup KeysOf(was[w]) : w \in Ways}
      N(e, ts) == [e EXCEPT !.touch = Cardinality({t \in ts : t < e.touch}), !.beside = @ \cap there]
      Ts(w) == {e.touch : e \in Elems(All(here[w])) \cup Elems(All(was[w]))}
      E(e, ts) == [N(e, ts) EXCEPT !.rest = IF @ = <<>> THEN @ ELSE [i \in DOMAIN @ |-> N(@[i], ts)]]
  IN <<[w \in Ways |-> E(was[w], Ts(w))], [w \in Ways |-> E(here[w], Ts(w))], minted, way, asked, billed,
       {way[k] : k \in made}, run, [k \in Keys |-> IF k \in there THEN seen[k] \cap there ELSE {}],
       told, olds, twice, needless, hidden>>
NewRunsAreAlike == Permutations(New)

(* ---- what the user is promised ---- *)
\* A run without --new-copy that starts after a copy for this person was billed is not billed for another key, unless
\* the user agreed to pay for both with a --new-copy that the API did not refuse. Harm: the copy is billed twice, and nothing asked.
NoSecondBill == ~twice
\* lps asks about two keys only when neither was first sent in sight of the other.
\* Harm: a free rerun is refused, and the user pays for a copy that they have paid for.
FreeRerunIsKept == ~needless
\* When the same copy is there, lps says so, and does not ask, not even when a later --new-copy was refused. Harm: the user pays for a copy that they have.
MadeCopyIsNamed == ~hidden
=============================================================================
