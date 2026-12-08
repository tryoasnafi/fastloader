---- MODULE Batch ----
\* fastloader's batch word protocol: internal/word and the claim, rollover, commit and timer
\* code in batch.go.
\*
\* A batch packs its state into one 64-bit word: bit 63 sealed, bits 62..32 written, bits 31..0
\* claimed. A claim CASes claimed+1 while the word is unsealed and sets sealed with the last
\* slot. A claimer that finds the current batch sealed, or none, CASes req.cur to a successor
\* whose word already owns slot 0. The successor is req.spare, taken with Swap. A claimer that
\* finds no spare looks at cur again up to SpinLimit times, then allocates. A request starts with
\* no batch and no spare, so its first claimers allocate at once. The CAS winner arms the timer
\* and refills the spare, and a loser puts its successor back as the spare or drops it. A commit
\* writes keys[slot], then adds 1 << 32. The timer ORs in the sealed bit and reads the old word.
\* Whichever atomic step produces sealed && written == claimed runs execute.
\*
\* What must not happen: a caller never gets its key's result, a batch dispatches with a slot
\* still unwritten, or one batch runs Fetch twice.
\*
\* The witness configs, expected violated, show the design meets each race its invariants have
\* to survive. In TimerSealsWithPendingCommit the timer seals while a claimed slot is
\* uncommitted, so the last committer dispatches. RolloverCasLost, SpareFallback and SparePutBack
\* show a lost rollover CAS, a claimer that ran out of spins, and a loser that put its successor
\* back. NoTimer shows EventualAllDone needs the timer. No bug was ever found in this protocol, so
\* mutation configs stand in for a backtest: DispatchOnSealOnly must break NoTornReads,
\* CommitIgnoresSealed must break AtMostOnceDispatch, and SpareByLoad, which reads the spare
\* without taking it, must break UniqueSlots.
\*
\* Left out: the Wait < 0 batch of one key, sealed at birth; memory ordering, since Go's atomics
\* are sequentially consistent; timer delay, which the model covers as any interleaving; and the
\* refill's Load before its CAS, which only decides whether an allocation is wasted.
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    Callers,
    Capacity,
    \* TRUE is the design with Wait > 0: a rollover winner arms a timer when Capacity > 1.
    UseTimer,
    \* FALSE is the design. TRUE: the timer dispatches whenever its Or seals the batch.
    DispatchOnSealOnly,
    \* FALSE is the design. TRUE: a committer dispatches on written == claimed, sealed or not.
    CommitIgnoresSealed,
    \* TRUE is the design: rollover takes req.spare. FALSE: every racer allocates its own successor.
    SpareRollover,
    \* Rollover spins while another claimer holds the spare; 64 in the design.
    SpinLimit,
    \* FALSE is the design. TRUE: rollover reads the spare with Load instead of taking it with Swap.
    SpareByLoad

ASSUME Capacity \in 1..4 /\ SpinLimit \in 0..4

Slots == 0..(Capacity - 1)
\* A batch nobody has published: the spare, or a claimer's successor before its CAS.
Prepared == [sealed |-> FALSE, written |-> 0, claimed |-> 0,
             keys |-> [s \in Slots |-> FALSE],
             armed |-> FALSE, fired |-> FALSE, installed |-> FALSE,
             dispatches |-> 0, n |-> 0, torn |-> FALSE]

(* --algorithm Batch
variables
    \* every batch ever allocated, in order
    batches = <<>>,
    cur = 0,                      \* req.cur, 0 is nil
    spare = 0,                    \* req.spare, 0 is nil
    rolloverLost = FALSE,         \* ghost: some claimer lost the rollover CAS
    timerSealedPending = FALSE,   \* ghost: the timer sealed while a claimed slot was uncommitted
    fallbackTaken = FALSE,        \* ghost: a claimer ran out of spins and allocated
    putBack = FALSE,              \* ghost: a loser offered its successor back as the spare
    installedTwice = FALSE;       \* ghost: a CAS published a batch that was already published

define
    \* word.Pack(capacity == 1, 0, 1): the successor already owns slot 0.
    NewBatch == [Prepared EXCEPT !.sealed = (Capacity = 1), !.claimed = 1, !.installed = TRUE]
    \* execute reads keys[0 .. claimed-1]. torn records a slot it read before its key was written.
    Dispatched(bt) == [bt EXCEPT !.dispatches = bt.dispatches + 1,
                                 !.n = bt.claimed,
                                 !.torn = \E s \in Slots : s < bt.claimed /\ ~bt.keys[s]]
    Quiescent == \A c \in Callers : pc[c] = "Done"
end define;

fair process Claimer \in Callers
variables myb = 0, slot = 0, seen = 0, cand = 0, spins = 0;
begin
  Claim:
    \* CAS claimed+1 while sealed is clear; set sealed with the last slot.
    if cur = 0 \/ batches[cur].sealed then
      seen := cur;
      goto Rollover;
    else
      with old = batches[cur] do
        batches[cur] := [old EXCEPT !.claimed = old.claimed + 1,
                                    !.sealed = (old.claimed + 1 = Capacity)];
        myb := cur;
        slot := old.claimed;
      end with;
      goto WriteKey;
    end if;
  Rollover:
    if ~SpareRollover then
      \* Without the spare: req.cur.CompareAndSwap(b, next) with a fresh next. A loser drops it unseen.
      if cur = seen then
        batches := Append(batches, NewBatch);
        cur := Len(batches);
        myb := Len(batches);
        slot := 0;
        if UseTimer /\ Capacity > 1 then
          goto Arm;
        else
          goto WriteKey;
        end if;
      else
        rolloverLost := TRUE;
        goto Claim;
      end if;
    elsif spare # 0 then
      \* next := req.spare.Swap(nil): from here only this claimer can write next.
      cand := spare;
      if ~SpareByLoad then
        spare := 0;
      end if;
    elsif seen # 0 /\ spins < SpinLimit then
      \* Another claimer holds the spare between its Swap and its CAS, or the winner has not
      \* refilled yet. Look at req.cur again.
      spins := spins + 1;
      goto Claim;
    else
      batches := Append(batches, Prepared);
      cand := Len(batches);
      fallbackTaken := fallbackTaken \/ seen # 0;
    end if;
  Install:
    \* next owns slot 0 before req.cur.CompareAndSwap(b, next).
    if cur = seen then
      installedTwice := installedTwice \/ batches[cand].installed;
      batches[cand] := [batches[cand] EXCEPT !.installed = TRUE, !.claimed = 1,
                                             !.sealed = (Capacity = 1)];
      cur := cand;
      myb := cand;
      slot := 0;
      cand := 0;
      if UseTimer /\ Capacity > 1 then
        goto Arm;
      else
        goto Refill;
      end if;
    else
      \* req.spare.CompareAndSwap(nil, next): offer it back, or drop it when the spare is taken.
      rolloverLost := TRUE;
      putBack := TRUE;
      if spare = 0 then
        spare := cand;
      end if;
      cand := 0;
      goto Claim;
    end if;
  Arm:
    \* Only the CAS winner starts time.AfterFunc(Wait, ...), after the CAS.
    batches[myb].armed := TRUE;
    if ~SpareRollover then
      goto WriteKey;
    end if;
  Refill:
    \* The winner allocates the next spare after its CAS, outside the race.
    if spare = 0 then
      batches := Append(batches, Prepared);
      spare := Len(batches);
    end if;
  WriteKey:
    batches[myb].keys[slot] := TRUE;
  Commit:
    \* state.Add(1 << 32); the Add that yields sealed && written == claimed dispatches.
    with old = batches[myb], new = [old EXCEPT !.written = old.written + 1] do
      if (new.sealed \/ CommitIgnoresSealed) /\ new.written = new.claimed then
        batches[myb] := Dispatched(new);
      else
        batches[myb] := new;
      end if;
    end with;
  Wait:
    await batches[myb].dispatches > 0;
end process;

fair process Timer = "timer"
begin
  TimerLoop:
    while ~Quiescent do
      Fire:
        either
          with b \in {x \in DOMAIN batches : batches[x].armed /\ ~batches[x].fired},
               old = batches[b],
               sealedNow = [old EXCEPT !.sealed = TRUE, !.fired = TRUE] do
            \* state.Or(word.SealedBit). A sealed old word means the capacity path sealed it.
            if ~old.sealed /\ old.written < old.claimed then
              timerSealedPending := TRUE;
            end if;
            if ~old.sealed /\ (DispatchOnSealOnly \/ old.written = old.claimed) then
              batches[b] := Dispatched(sealedNow);
            else
              batches[b] := sealedNow;
            end if;
          end with;
        or
          await Quiescent;
        end either;
    end while;
end process;
end algorithm; *)

\* BEGIN TRANSLATION
\* END TRANSLATION

AtMostOnceDispatch == \A b \in DOMAIN batches : batches[b].dispatches <= 1
NoTornReads == \A b \in DOMAIN batches : ~batches[b].torn
\* No slot is claimed after dispatch, so execute saw every claimed slot.
NoLateClaim == \A b \in DOMAIN batches : batches[b].dispatches > 0 => batches[b].claimed = batches[b].n
NoEmptyDispatch == \A b \in DOMAIN batches : batches[b].dispatches > 0 => batches[b].n >= 1
UniqueSlots == \A p, q \in Callers :
                 (p # q /\ myb[p] # 0 /\ myb[q] # 0) => <<myb[p], slot[p]>> # <<myb[q], slot[q]>>
\* The counts stay inside their fields.
WordInRange == \A b \in DOMAIN batches :
                 /\ batches[b].written <= batches[b].claimed
                 /\ batches[b].claimed <= Capacity
                 /\ (batches[b].claimed = Capacity => batches[b].sealed)
\* The spare: a batch is published at most once, and only an unpublished batch is ever the spare
\* or a claimer's successor, held by one claimer at a time.
InstalledOnce == ~installedTwice
SpareUnpublished == spare # 0 => ~batches[spare].installed
SuccessorsUnpublished == \A c \in Callers : cand[c] # 0 => ~batches[cand[c]].installed
SuccessorsUnshared == \A p, q \in Callers : (p # q /\ cand[p] # 0) => cand[p] # cand[q]
SpareNotHeld == \A c \in Callers : cand[c] # 0 => cand[c] # spare
OnlyPublishedUsed == \A b \in DOMAIN batches :
                       ~batches[b].installed => (batches[b].claimed = 0 /\ batches[b].dispatches = 0 /\ ~batches[b].armed)
SpareSafety == InstalledOnce /\ SpareUnpublished /\ SuccessorsUnpublished /\ SuccessorsUnshared
               /\ SpareNotHeld /\ OnlyPublishedUsed
Safety == AtMostOnceDispatch /\ NoTornReads /\ NoLateClaim /\ NoEmptyDispatch /\ UniqueSlots /\ WordInRange
          /\ SpareSafety

EventualAllDone == <>(\A c \in Callers : pc[c] = "Done")

\* Witnesses, expected violated.
TimerNeverSealsWithPendingCommit == ~timerSealedPending
RolloverCasNeverLost == ~rolloverLost
NoSpareFallback == ~fallbackTaken
NoSparePutBack == ~putBack
====
