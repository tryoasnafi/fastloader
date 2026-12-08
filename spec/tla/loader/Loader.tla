---- MODULE Loader ----
\* Harm: a key reaches Fetch twice in one request, a caller gets another key's value, a key the
\*   request published stops being found so a later Load fetches it again, or a caller hangs.
\* Decision: every holds config holding lets a change to the trie or the batches ship; a violation
\*   blocks the change until the spec or the code is fixed.
\* Witness: DeadSlotTaken and ChildCASLost show the design reaches the two races its holds
\*   verdicts must survive, a leaf CAS lost to the same key and a child CAS lost to another node.
\* Backtest: BacktestLoserSlotExecutes brings back a bug of the fixed table, where the Load that
\*   lost the publish race to the same key still executed its own slot; FetchedOnce must break.
\*
\* One request on a fastloader Loader: the trie and Prime (trie.go), claim, rollover and execute
\* (batch.go), and LoadAll (handle.go). Requests share nothing but the Loader's configuration,
\* so one request is the whole state to check. The word protocol is checked in ../batch/Batch.tla,
\* so here a claim and a commit are each one atomic step, and execute runs inside the step that
\* dispatches.
\*
\* In the trie, every cell holds a leaf, the first key to reach it, and a child node for the keys
\* that reach it later. Each is set once by CAS and never changes, so nothing is ever removed and
\* a walk needs no lock. A Load claims a batch slot, writes its key there, and CASes a leaf that
\* points at the slot into the first empty cell on its key's path. A Load whose leaf CAS loses to
\* the same key marks its own slot dead, and execute leaves dead slots out of Fetch.
\*
\* What must not happen: a key reaches Fetch twice, a caller gets another key's value, a
\* published leaf stops being the one a walk for its key finds, a set cell changes, a batch
\* dispatches twice, or a caller hangs.
\*
\* Each boolean constant below is TRUE in the design. A Backtest*.cfg sets one FALSE to bring
\* back a past bug or a rejected design, and its invariant must break. The other violated configs
\* are witnesses. Each shows the design reaches a race its invariants have to survive.
\*
\* Left out: Fetch internals and normalize (spec/lean), memory ordering (Go's atomics are
\* sequentially consistent), request ctx cancellation, a Fetch that modifies keys (execute
\* checksums them), hashing panics, Wait < 0, whose race to publish a key TestForcedInterleavings
\* forces, the chunks that hold a batch's slots past its 8 inline ones, whose CAS it also forces,
\* and sizes beyond 3 callers, 3 keys, 3 trie levels and Capacity 2.
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    Scenario,
    Capacity,
    \* FALSE: a Load that saw no child Stores its new node instead of CASing it, so a node another
    \* Load published in between is lost with every leaf under it.
    ChildByCAS,
    \* FALSE: a Load whose leaf CAS loses to the same key still executes its own slot.
    DeadSlots

ASSUME Capacity \in 1..4

Range(s) == {s[x] : x \in DOMAIN s}
L(op, ks) == [op |-> op, keys |-> ks]

\* Each scenario maps caller -> (operation, keys). Every caller loads through the same request.
Calls ==
  CASE Scenario = "dedup"   -> [c1 |-> L("load", <<"k1">>), c2 |-> L("load", <<"k1">>),
                                c3 |-> L("load", <<"k2">>)]
    [] Scenario = "chain"   -> [c1 |-> L("load", <<"k1">>), c2 |-> L("load", <<"k2">>),
                                c3 |-> L("load", <<"k3">>)]
    [] Scenario = "loadall" -> [c1 |-> L("loadall", <<"k1", "k2", "k1">>),
                                c2 |-> L("load", <<"k2">>)]
    [] Scenario = "prime"   -> [c1 |-> L("prime", <<"k1">>), c2 |-> L("load", <<"k1">>),
                                c3 |-> L("load", <<"k1">>)]

Callers == DOMAIN Calls
AllKeys == UNION {Range(Calls[c].keys) : c \in Callers}
\* cellsPerNode in trie.go.
Fanout == 16
\* k1 and k2 share root cell 0 and part at the next level. In "chain" every key hashes to 0, as
\* keys whose 64-bit hashes are equal do, so each key sits one level below the one before it.
Hash == [k \in AllKeys |-> IF Scenario # "chain" /\ k = "k2" THEN Fanout ELSE 0]
\* The cell a hash picks at depth d: bits 4d to 4d+3, which are 0 past the hash's width.
Digit(h, d) == (h \div (Fanout ^ d)) % Fanout
Slots == 0..(Capacity - 1)
Cells == 0..(Fanout - 1)
Key(c, x) == Calls[c].keys[x]
IsPrime(c) == Calls[c].op = "prime"
Val(k) == "val:" \o k

\* A leaf is <<batch, slot>>, the slot that holds its key.
NoLeaf == <<0, 0>>
EmptyNode == [x \in Cells |-> [leaf |-> NoLeaf, child |-> 0]]
\* A batch nobody has published: the spare, or the request's first batch before its CAS.
Prepared == [installed |-> FALSE, sealed |-> FALSE, written |-> 0, claimed |-> 0,
             keys |-> [s \in Slots |-> "none"], dead |-> {},
             armed |-> FALSE, fired |-> FALSE, done |-> FALSE,
             dispatches |-> 0, prime |-> FALSE,
             res |-> [s \in Slots |-> "none"]]
\* word.Pack(capacity == 1, 0, 1): the successor owns slot 0 when it is published.
Owning(bt, k) == [bt EXCEPT !.installed = TRUE, !.sealed = (Capacity = 1), !.claimed = 1, !.keys[0] = k]
\* Prime publishes a resolved single-slot batch whose done channel is already closed.
PrimeBatch(k) == [Owning(Prepared, k) EXCEPT !.sealed = TRUE, !.written = 1, !.done = TRUE,
                                             !.prime = TRUE, !.res = [s \in Slots |-> Val(k)]]
\* execute leaves dead slots out of Fetch.
LiveSlots(bt) == {s \in Slots : s < bt.claimed /\ s \notin bt.dead}
KeyCount(bt) == [k \in AllKeys |-> Cardinality({s \in LiveSlots(bt) : bt.keys[s] = k})]
Executed(bt) == [bt EXCEPT !.done = TRUE, !.dispatches = bt.dispatches + 1,
                           !.res = [s \in Slots |-> IF s < bt.claimed THEN Val(bt.keys[s]) ELSE "none"]]

(* --algorithm Loader
variables
    rq = [cur |-> 0, spare |-> 0],
    \* Node 1 is the root, which Begin allocates inside the request state.
    nodes = <<EmptyNode>>,
    \* Never changes. It sits in the state so the trace replay reads the scenario from the trace.
    setup = [calls |-> Calls, hash |-> Hash, capacity |-> Capacity],
    batches = <<>>,
    fetchLog = <<>>,
    \* ghosts
    published = {},
    deadSlotTaken = FALSE,
    childCasLost = FALSE,
    primeHit = FALSE,
    installedTwice = FALSE;

define
    Quiescent == \A c \in Callers : pc[c] = "Done"
    LeafKey(lf) == batches[lf[1]].keys[lf[2]]
    \* execute calls Fetch only when a slot is live.
    Dispatched(bt) == IF LiveSlots(bt) # {} THEN Append(fetchLog, [count |-> KeyCount(bt)]) ELSE fetchLog
end define;

fair process Caller \in Callers
variables i = 1, n = 1, d = 0, mb = 0, slot = 0, seenCur = 0, hit = NoLeaf,
          ref = NoLeaf, refs = <<>>, results = <<>>, w = 1;
begin
  Find:
    \* find, one cell per step. A cell's leaf and child are each set once, so its two loads act
    \* as one. A walk stops at the key's leaf, at a cell with no leaf, or at a cell with no child.
    with c = nodes[n][Digit(Hash[Key(self, i)], d)] do
      if c.leaf # NoLeaf /\ LeafKey(c.leaf) = Key(self, i) then
        primeHit := primeHit \/ (batches[c.leaf[1]].prime /\ ~IsPrime(self));
        if IsPrime(self) then
          \* Prime does nothing when the key already has a leaf.
          goto PrimeDrop;
        else
          refs := Append(refs, c.leaf);
          \* Go on to the next key; wait only after every key is committed.
          if i < Len(Calls[self].keys) then
            i := i + 1;
            n := 1;
            d := 0;
            goto Find;
          else
            goto WaitAll;
          end if;
        end if;
      elsif c.leaf # NoLeaf /\ c.child # 0 then
        n := c.child;
        d := d + 1;
        goto Find;
      elsif IsPrime(self) then
        goto LeafCAS;
      end if;
    end with;

  Claim:
    \* Claim a batch slot and write the key into its leaf; nobody reads it before the leaf CAS
    \* publishes it.
    with cb = rq.cur do
      if cb = 0 \/ batches[cb].sealed then
        seenCur := cb;
        goto Rollover;
      else
        with old = batches[cb] do
          batches[cb] := [old EXCEPT !.claimed = old.claimed + 1,
                                     !.sealed = (old.claimed + 1 = Capacity),
                                     !.keys[old.claimed] = Key(self, i)];
          mb := cb;
          slot := old.claimed;
        end with;
        goto LeafCAS;
      end if;
    end with;
  Rollover:
    \* One step here: next := req.spare.Swap(nil), or a fresh batch for the request's first batch;
    \* next owns slot 0; req.cur.CompareAndSwap(b, next); the winner refills the spare. The race
    \* between claimers inside a rollover (spins, fallback, put-back) is checked in
    \* ../batch/Batch.tla.
    if rq.cur = seenCur then
      with sp = rq.spare,
           owned = [Owning(IF sp # 0 THEN batches[sp] ELSE Prepared, Key(self, i))
                    EXCEPT !.armed = Capacity > 1],
           filled = IF sp # 0 THEN [batches EXCEPT ![sp] = owned] ELSE Append(batches, owned),
           nb = IF sp # 0 THEN sp ELSE Len(filled) do
        installedTwice := installedTwice \/ (sp # 0 /\ batches[sp].installed);
        batches := Append(filled, Prepared);
        rq := [cur |-> nb, spare |-> Len(filled) + 1];
        mb := nb;
        slot := 0;
      end with;
    else
      goto Claim;
    end if;

  LeafCAS:
    \* insert: CAS the cell's leaf from nil. On a loss, the same step reads the leaf that won and
    \* the cell's child, each set once. A Prime's leaf points at its own resolved batch.
    with x = Digit(Hash[Key(self, i)], d), c = nodes[n][x] do
      if c.leaf = NoLeaf then
        if IsPrime(self) then
          batches := Append(batches, PrimeBatch(Key(self, 1)));
          nodes[n][x].leaf := <<Len(batches), 0>>;
          published := published \cup {<<Len(batches), 0>>};
          goto Done;
        else
          nodes[n][x].leaf := <<mb, slot>>;
          published := published \cup {<<mb, slot>>};
          ref := <<mb, slot>>;
          goto Commit;
        end if;
      elsif LeafKey(c.leaf) = Key(self, i) then
        if IsPrime(self) then
          goto PrimeDrop;
        else
          hit := c.leaf;
          goto DeadSlot;
        end if;
      elsif c.child # 0 then
        n := c.child;
        d := d + 1;
        goto LeafCAS;
      else
        goto ChildCAS;
      end if;
    end with;
  ChildCAS:
    \* CAS a fresh node into the cell's child. A Load that loses the CAS descends into the node
    \* that won, and its own node is garbage.
    with x = Digit(Hash[Key(self, i)], d), fresh = Len(nodes) + 1 do
      if nodes[n][x].child = 0 \/ ~ChildByCAS then
        nodes := [Append(nodes, EmptyNode) EXCEPT ![n][x].child = fresh];
        n := fresh;
      else
        childCasLost := TRUE;
        n := nodes[n][x].child;
      end if;
      d := d + 1;
    end with;
    goto LeafCAS;

  DeadSlot:
    \* The key's leaf points at another slot, maybe in another batch. Nobody waits on this Load's
    \* slot, so mark it dead and wait on the winner's.
    if DeadSlots then
      batches[mb].dead := batches[mb].dead \cup {slot};
    end if;
    deadSlotTaken := TRUE;
    ref := hit;

  Commit:
    \* state.Add(1 << 32). The committer that completes the batch starts execute.
    with old = batches[mb], new = [old EXCEPT !.written = old.written + 1] do
      if new.sealed /\ new.written = new.claimed then
        batches[mb] := Executed(new);
        fetchLog := Dispatched(new);
      else
        batches[mb] := new;
      end if;
    end with;
    refs := Append(refs, ref);
    \* LoadAll commits every key before waiting on any.
    if i < Len(Calls[self].keys) then
      i := i + 1;
      n := 1;
      d := 0;
      mb := 0;
      slot := 0;
      goto Find;
    end if;
  WaitAll:
    while w <= Len(refs) do
      await batches[refs[w][1]].done;
      results := Append(results, batches[refs[w][1]].res[refs[w][2]]);
      w := w + 1;
    end while;
    goto Done;

  PrimeDrop:
    \* Prime returns without publishing.
    skip;
end process;

fair process Timer = "timer"
begin
  TimerLoop:
    while ~Quiescent do
        either
          with tb \in {x \in DOMAIN batches : batches[x].armed /\ ~batches[x].fired},
               old = batches[tb],
               sealedNow = [old EXCEPT !.sealed = TRUE, !.fired = TRUE] do
            \* state.Or(word.SealedBit); dispatch when the old word was unsealed and complete.
            if ~old.sealed /\ old.written = old.claimed then
              batches[tb] := Executed(sealedNow);
              fetchLog := Dispatched(sealedNow);
            else
              batches[tb] := sealedNow;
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

TimesFetched(k) == LET sum[x \in 0..Len(fetchLog)] ==
                         IF x = 0 THEN 0 ELSE sum[x - 1] + fetchLog[x].count[k]
                   IN sum[Len(fetchLog)]

\* Fetch sees each key at most once per request, within one call and across calls.
FetchedOnce == \A k \in AllKeys : TimesFetched(k) <= 1

RECURSIVE Walk(_, _, _)
\* find as one atomic walk from node nd at depth lvl: k's leaf, or NoLeaf.
Walk(k, nd, lvl) ==
    LET c == nodes[nd][Digit(Hash[k], lvl)] IN
    IF c.leaf = NoLeaf THEN NoLeaf
    ELSE IF LeafKey(c.leaf) = k THEN c.leaf
    ELSE IF c.child = 0 THEN NoLeaf
    ELSE Walk(k, c.child, lvl + 1)

\* Every leaf ever published is the one a walk for its key finds. So no key is published twice,
\* and a later Load of a published key finds it.
PublishedFindable == \A lf \in published : Walk(LeafKey(lf), 1, 0) = lf

ResultIsOwnKey == \A c \in Callers : \A x \in DOMAIN results[c] : results[c][x] = Val(Key(c, x))

AtMostOnceDispatch == \A b \in DOMAIN batches : batches[b].dispatches <= 1

Safety == FetchedOnce /\ PublishedFindable /\ ResultIsOwnKey /\ AtMostOnceDispatch

\* A leaf or child, once set, never changes: the trie only grows.
CellsSetOnce == [][\A nd \in DOMAIN nodes : \A x \in Cells :
                     /\ nodes[nd][x].leaf # NoLeaf => nodes'[nd][x].leaf = nodes[nd][x].leaf
                     /\ nodes[nd][x].child # 0 => nodes'[nd][x].child = nodes[nd][x].child]_vars

\* The spare: a batch is published at most once, the spare is never a published batch, and
\* nothing claims, arms or dispatches a batch before it is published.
InstalledOnce == ~installedTwice
HeldUnpublished == rq.spare # 0 => ~batches[rq.spare].installed
OnlyPublishedUsed == \A b \in DOMAIN batches : ~batches[b].installed =>
                       (batches[b].claimed = 0 /\ batches[b].dispatches = 0 /\ ~batches[b].armed)
SpareSafety == InstalledOnce /\ HeldUnpublished /\ OnlyPublishedUsed

EventualAllDone == <>(\A c \in Callers : pc[c] = "Done")

\* Witnesses, expected violated.
NoDeadSlot == ~deadSlotTaken
NoChildCASLost == ~childCasLost
\* Three keys with equal hashes need a chain of two child nodes below the root.
TrieStaysShallow == Len(nodes) <= 2
NoLiveBatchWithDeadSlot == \A b \in DOMAIN batches :
    (batches[b].done /\ batches[b].dead # {}) => LiveSlots(batches[b]) = {}
NoAllDeadBatch == \A b \in DOMAIN batches :
    (batches[b].done /\ ~batches[b].prime /\ batches[b].claimed > 0) => LiveSlots(batches[b]) # {}
NoPrimeHit == ~primeHit
LoadAllStaysInOneBatch == \A c \in Callers :
    (Calls[c].op = "loadall" /\ pc[c] = "Done") => \A x, y \in DOMAIN refs[c] : refs[c][x][1] = refs[c][y][1]
====
