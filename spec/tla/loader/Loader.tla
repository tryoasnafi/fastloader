---- MODULE Loader ----
\* Harm: one Fetch call gets a key twice, so a positional IN query returns one row for two keys and
\*   the whole batch fails with ErrFetchContract; a Load that starts after Invalidate returns gets a
\*   value or error fetched before Invalidate began; a key nobody invalidated is fetched again; a
\*   caller gets another key's value; or a caller hangs.
\* Observable: the keys of each Fetch call (fetchLog), the batch each caller's result came from and
\*   the Invalidates that had begun when its Fetch started (freshFor), and each trie cell's leaf.
\* Decision: every holds config holding lets a change to the trie, the batches or Invalidate ship. A
\*   violation blocks the change until the code or the spec is fixed, however rare its timing.
\* Predicted: if Invalidate does not seal, c1 publishes k1 into the open batch, c3 swaps in a
\*   marker, and c2 finds the marker and claims the batch's second slot, so one Fetch gets k1
\*   twice. If a Load replaces any marker, c1 and c2 claim the batch's two slots, c1 publishes, c3
\*   swaps in a marker and c2 replaces it, with the same result. An Invalidate that empties the
\*   cell hides k2 below it, and one that only seals leaves the old leaf for the next Load.
\* Witness: InvalidateRefetches, InvalidateSealsBatch, UnseenMarkerRestart, PrimeRestarts,
\*   WaiterOutlivesLeaf, PrimeFillsMarker, WalkPastMarker and InvalidateLosesCAS show the design
\*   reaches each race of Invalidate. DeadSlotTaken and ChildCASLost show it reaches a leaf CAS lost
\*   to the same key and a child CAS lost to another node.
\* Backtest: BacktestLoserSlotExecutes brings back a bug of the fixed table, where the Load that
\*   lost the publish race to the same key still executed its own slot; FetchedOnce must break.
\*   BacktestInvalidateOpenBatch, BacktestReplaceUnseenMarker, BacktestInvalidateEmptiesCell and
\*   BacktestInvalidateSealOnly bring back designs rejected while Invalidate was designed, before
\*   any commit; each must break the invariant it names.
\* Left out: Fetch internals and normalize (spec/lean); memory ordering, since Go's atomics are
\*   sequentially consistent; request ctx cancellation; a Fetch that modifies keys, which execute
\*   checksums; hashing panics. Wait < 0, where every batch is born sealed with one slot, so no
\*   Fetch call can get a key twice; TestForcedInterleavings forces its races to publish a key and
\*   to be overtaken by an Invalidate. The chunks past a batch's 8 inline slots, whose CAS that test
\*   also forces. Invalidate's read of req.cur and its seal, taken as one step. A batch that stops
\*   being req.cur in between was sealed before its rollover, so the seal does nothing either way.
\*   A leaf CAS that loses after its load in the same step, forced by that test. Endless
\*   Invalidates, the only way a Load restarts forever. Sizes beyond 4 callers, 3 keys, 3 trie
\*   levels and Capacity 2.
\*
\* One request on a fastloader Loader: the trie, Prime and Invalidate (trie.go), claim, rollover and
\* execute (batch.go), and LoadAll (handle.go). Requests share nothing but the Loader's
\* configuration, so one request is the whole state to check. The word protocol is checked in
\* ../batch/Batch.tla, so here a claim and a commit are each one atomic step, and execute runs
\* inside the step that dispatches. Batch.tla seals by the timer alone; Invalidate seals with the
\* same Or, and only the Or that finds the bit clear can dispatch.
\*
\* In the trie, every cell holds a leaf, the first key to reach it, and a child node for the keys
\* that reach it later. The child is set once by CAS. The leaf is set by CAS and then only swapped
\* for another leaf of the same key: Invalidate swaps in a marker, a leaf that keeps the key and
\* holds no result, and the next Load or Prime of the key swaps its own leaf in for the marker. A
\* cell never loses its key, so a walk needs no lock and walks for other keys pass a marker as they
\* pass a leaf. A Load claims a batch slot, writes its key there, and CASes a leaf that points at
\* the slot into its key's cell. A Load whose leaf CAS loses to the same key marks its own slot
\* dead, and execute leaves dead slots out of Fetch.
\*
\* Two rules keep a key from reaching one Fetch call twice. Invalidate first seals the key's batch
\* when it is the request's open batch, as the timer does, so a Load that finds the marker claims in
\* a later batch. And a Load replaces only the marker its find saw. A newer marker means an
\* Invalidate swapped out the key's leaf after this Load's find, maybe after the Load claimed a slot
\* in that leaf's batch, so the Load marks its slot dead, commits, and starts the key over.
\*
\* What must not happen: a Fetch call gets a key twice, a key is fetched again that no Invalidate
\* swapped out, a Load that starts after an Invalidate gets a value fetched before it, a caller gets
\* another key's value, a walk for a key misses its latest leaf, a cell loses its key, a batch
\* dispatches twice, or a caller hangs.
\*
\* Each boolean constant below is TRUE in the design. A Backtest*.cfg sets one FALSE to bring
\* back a past bug or a rejected design, and its invariant must break. The other violated configs
\* are witnesses. Each shows the design reaches a race its invariants have to survive.
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
    Scenario,
    Capacity,
    \* FALSE: a Load that saw no child Stores its new node instead of CASing it, so a node another
    \* Load published in between is lost with every leaf under it.
    ChildByCAS,
    \* FALSE: a Load whose leaf CAS loses to the same key still executes its own slot.
    DeadSlots,
    \* FALSE: Invalidate swaps in its marker without sealing the key's open batch.
    SealsOpenBatch,
    \* FALSE: a Load replaces any marker of its key, even one swapped in after its find.
    SeenMarkerOnly,
    \* FALSE: Invalidate empties the key's cell instead of leaving a marker that keeps the key.
    MarkerKeepsKey,
    \* FALSE: Invalidate only seals the key's batch and leaves its leaf in place.
    ReplacesLeaf

ASSUME Capacity \in 1..4

Range(s) == {s[x] : x \in DOMAIN s}
\* An operation on keys that starts once every caller in after has returned.
Op(op, ks, after) == [op |-> op, keys |-> ks, after |-> after]
L(op, ks) == Op(op, ks, {})

\* Each scenario maps caller -> operation. Every caller works on the same request.
Calls ==
  CASE Scenario = "dedup"   -> [c1 |-> L("load", <<"k1">>), c2 |-> L("load", <<"k1">>),
                                c3 |-> L("load", <<"k2">>)]
    [] Scenario = "chain"   -> [c1 |-> L("load", <<"k1">>), c2 |-> L("load", <<"k2">>),
                                c3 |-> L("load", <<"k3">>)]
    [] Scenario = "loadall" -> [c1 |-> L("loadall", <<"k1", "k2", "k1">>),
                                c2 |-> L("load", <<"k2">>)]
    [] Scenario = "prime"   -> [c1 |-> L("prime", <<"k1">>), c2 |-> L("load", <<"k1">>),
                                c3 |-> L("load", <<"k1">>)]
    [] Scenario = "invalidate" ->
         [c1 |-> L("load", <<"k1">>), c2 |-> L("load", <<"k1">>),
          c3 |-> L("invalidate", <<"k1">>), c4 |-> Op("load", <<"k1">>, {"c3"})]
    [] Scenario = "invalidatetwice" ->
         [c1 |-> L("load", <<"k1">>), c2 |-> L("invalidate", <<"k1">>),
          c3 |-> L("invalidate", <<"k1">>), c4 |-> Op("load", <<"k1">>, {"c3"})]
    [] Scenario = "overwrite" ->
         [c1 |-> L("load", <<"k1">>), c2 |-> L("invalidate", <<"k1">>),
          c3 |-> L("prime", <<"k1">>), c4 |-> Op("load", <<"k1">>, {"c2", "c3"})]
    [] Scenario = "invalidatepath" ->
         [c1 |-> L("load", <<"k1">>), c2 |-> L("load", <<"k2">>),
          c3 |-> L("invalidate", <<"k1">>), c4 |-> Op("load", <<"k2">>, {"c3"})]

Callers == DOMAIN Calls
AllKeys == UNION {Range(Calls[c].keys) : c \in Callers}
Invalidators == {c \in Callers : Calls[c].op = "invalidate"}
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
IsInvalidate(c) == Calls[c].op = "invalidate"
Val(k) == "val:" \o k

\* A leaf is <<batch, slot>>, the slot that holds its key.
NoLeaf == <<0, 0>>
EmptyNode == [x \in Cells |-> [leaf |-> NoLeaf, child |-> 0]]
\* A batch nobody has published: the spare, or the request's first batch before its CAS.
\* freshFor is the set of Invalidates that had begun when its Fetch started or its Prime published.
Prepared == [installed |-> FALSE, sealed |-> FALSE, written |-> 0, claimed |-> 0,
             keys |-> [s \in Slots |-> "none"], dead |-> {},
             armed |-> FALSE, fired |-> FALSE, done |-> FALSE,
             dispatches |-> 0, prime |-> FALSE, marker |-> FALSE, freshFor |-> {},
             res |-> [s \in Slots |-> "none"]]
\* word.Pack(capacity == 1, 0, 1): the successor owns slot 0 when it is published.
Owning(bt, k) == [bt EXCEPT !.installed = TRUE, !.sealed = (Capacity = 1), !.claimed = 1, !.keys[0] = k]
\* A marker is a leaf of its own that holds the key and no result. Nothing claims or waits on it.
Marker(k) == [Prepared EXCEPT !.keys[0] = k, !.marker = TRUE]
\* execute leaves dead slots out of Fetch.
LiveSlots(bt) == {s \in Slots : s < bt.claimed /\ s \notin bt.dead}
KeyCount(bt) == [k \in AllKeys |-> Cardinality({s \in LiveSlots(bt) : bt.keys[s] = k})]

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
    \* The leaf or marker last swapped into each key's cell.
    latest = [k \in AllKeys |-> NoLeaf],
    \* How many times an Invalidate swapped out each key's leaf.
    invalidations = [k \in AllKeys |-> 0],
    \* The Invalidates that have taken their first step.
    begun = {},
    restarts = {},
    deadSlotTaken = FALSE,
    childCasLost = FALSE,
    primeHit = FALSE,
    installedTwice = FALSE,
    invalidateSealed = FALSE,
    primeFilled = FALSE,
    walkedPastMarker = FALSE,
    invalidateLost = FALSE;

define
    Quiescent == \A c \in Callers : pc[c] = "Done"
    LeafKey(lf) == batches[lf[1]].keys[lf[2]]
    IsMarker(lf) == batches[lf[1]].marker
    \* execute calls Fetch only when a slot is live.
    Dispatched(bt) == IF LiveSlots(bt) # {} THEN Append(fetchLog, [count |-> KeyCount(bt)]) ELSE fetchLog
    Executed(bt) == [bt EXCEPT !.done = TRUE, !.dispatches = bt.dispatches + 1, !.freshFor = begun,
                               !.res = [s \in Slots |-> IF s < bt.claimed THEN Val(bt.keys[s]) ELSE "none"]]
    \* Prime publishes a resolved single-slot batch whose done channel is already closed.
    PrimeBatch(k) == [Owning(Prepared, k) EXCEPT !.sealed = TRUE, !.written = 1, !.done = TRUE,
                                                 !.prime = TRUE, !.freshFor = begun,
                                                 !.res = [s \in Slots |-> Val(k)]]
end define;

fair process Caller \in Callers
variables i = 1, n = 1, d = 0, mb = 0, slot = 0, seenCur = 0, hit = NoLeaf,
          ref = NoLeaf, refs = <<>>, results = <<>>, w = 1, seen = NoLeaf;
begin
  Find:
    \* A call that comes after others starts once they have returned.
    await \A p \in Calls[self].after : pc[p] = "Done";
    if IsInvalidate(self) then
      begun := begun \cup {self};
    end if;
    \* find, one cell per step. A cell's child is set once and its leaf never changes key, so its
    \* two loads act as one. A walk stops at the key's leaf or marker, at a cell with no leaf, or
    \* at a cell with no child.
    with c = nodes[n][Digit(Hash[Key(self, i)], d)] do
      if c.leaf # NoLeaf /\ LeafKey(c.leaf) = Key(self, i) /\ ~IsMarker(c.leaf) then
        if IsInvalidate(self) then
          seen := c.leaf;
          goto Seal;
        elsif IsPrime(self) then
          \* Prime does nothing when the key already has a leaf.
          goto PrimeDrop;
        else
          primeHit := primeHit \/ batches[c.leaf[1]].prime;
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
      elsif c.leaf # NoLeaf /\ LeafKey(c.leaf) = Key(self, i) then
        \* The key's marker: Invalidate has nothing to do, and an insert starts at this cell.
        if IsInvalidate(self) then
          goto Done;
        else
          seen := c.leaf;
          if IsPrime(self) then
            goto LeafCAS;
          end if;
        end if;
      elsif c.leaf # NoLeaf /\ c.child # 0 then
        walkedPastMarker := walkedPastMarker \/ IsMarker(c.leaf);
        n := c.child;
        d := d + 1;
        goto Find;
      elsif IsInvalidate(self) then
        goto Done;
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
    \* insert: CAS the cell's leaf from nil, or from the marker find saw. On a loss, the same step
    \* reads the leaf that won and the cell's child. A Prime's leaf points at its own resolved
    \* batch.
    with x = Digit(Hash[Key(self, i)], d), c = nodes[n][x],
         ours = IF IsPrime(self) THEN <<Len(batches) + 1, 0>> ELSE <<mb, slot>> do
      if c.leaf = NoLeaf \/ (LeafKey(c.leaf) = Key(self, i) /\ IsMarker(c.leaf)
                             /\ (c.leaf = seen \/ ~SeenMarkerOnly)) then
        if IsPrime(self) then
          batches := Append(batches, PrimeBatch(Key(self, 1)));
        end if;
        primeFilled := primeFilled \/ (IsPrime(self) /\ c.leaf # NoLeaf);
        nodes[n][x].leaf := ours;
        latest[Key(self, i)] := ours;
        if IsPrime(self) then
          goto Done;
        else
          ref := ours;
          goto Commit;
        end if;
      elsif LeafKey(c.leaf) = Key(self, i) /\ ~IsMarker(c.leaf) then
        if IsPrime(self) then
          goto PrimeDrop;
        else
          hit := c.leaf;
          goto DeadSlot;
        end if;
      elsif LeafKey(c.leaf) = Key(self, i) then
        \* A marker newer than the one find saw means an Invalidate swapped out the key's leaf
        \* after this call's find, and a Load's slot may share a batch with that leaf's. Start over.
        restarts := restarts \cup {Calls[self].op};
        if IsPrime(self) then
          n := 1;
          d := 0;
          seen := NoLeaf;
          goto Find;
        else
          hit := NoLeaf;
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
    \* Nobody waits on this Load's slot, so mark it dead. The key's leaf points at another slot,
    \* maybe in another batch, or the Load starts the key over.
    if DeadSlots then
      batches[mb].dead := batches[mb].dead \cup {slot};
    end if;
    deadSlotTaken := deadSlotTaken \/ hit # NoLeaf;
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
    if ref = NoLeaf then
      \* Start the key over from a find that sees the new marker.
      n := 1;
      d := 0;
      mb := 0;
      slot := 0;
      seen := NoLeaf;
      goto Find;
    elsif i < Len(Calls[self].keys) then
      \* LoadAll commits every key before waiting on any.
      refs := Append(refs, ref);
      i := i + 1;
      n := 1;
      d := 0;
      mb := 0;
      slot := 0;
      seen := NoLeaf;
      goto Find;
    else
      refs := Append(refs, ref);
    end if;
  WaitAll:
    while w <= Len(refs) do
      await batches[refs[w][1]].done;
      results := Append(results, batches[refs[w][1]].res[refs[w][2]]);
      w := w + 1;
    end while;
    goto Done;

  Seal:
    \* invalidate: when the key's batch is the request's open batch, seal it as the timer does, so
    \* a Load that finds the marker claims in a later batch. A batch that is no longer req.cur was
    \* sealed before its rollover, and a Prime's batch is never req.cur.
    if SealsOpenBatch /\ rq.cur = seen[1] then
      with old = batches[rq.cur], sealedNow = [old EXCEPT !.sealed = TRUE] do
        invalidateSealed := invalidateSealed \/ ~old.sealed;
        if ~old.sealed /\ old.written = old.claimed then
          batches[rq.cur] := Executed(sealedNow);
          fetchLog := Dispatched(sealedNow);
        else
          batches[rq.cur] := sealedNow;
        end if;
      end with;
    end if;
  Invalidate:
    \* CAS a marker in for the leaf find saw. Only an Invalidate swaps out a leaf, so a lost CAS
    \* means another one did it first, and the key is already invalidated.
    with x = Digit(Hash[Key(self, 1)], d), c = nodes[n][x] do
      if c.leaf # seen then
        invalidateLost := TRUE;
      elsif ReplacesLeaf then
        invalidations[Key(self, 1)] := invalidations[Key(self, 1)] + 1;
        if MarkerKeepsKey then
          batches := Append(batches, Marker(Key(self, 1)));
          nodes[n][x].leaf := <<Len(batches), 0>>;
          latest[Key(self, 1)] := <<Len(batches), 0>>;
        else
          nodes[n][x].leaf := NoLeaf;
          latest[Key(self, 1)] := NoLeaf;
        end if;
      end if;
    end with;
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

\* Fetch sees each key at most once per request, within one call and across calls, and once more
\* after each Invalidate that swapped out its leaf.
FetchedOnce == \A k \in AllKeys : TimesFetched(k) <= 1 + invalidations[k]

\* No Fetch call gets a key twice, whatever Invalidate did.
OncePerCall == \A x \in DOMAIN fetchLog : \A k \in AllKeys : fetchLog[x].count[k] <= 1

RECURSIVE Walk(_, _, _)
\* find as one atomic walk from node nd at depth lvl: k's leaf or marker, or NoLeaf.
Walk(k, nd, lvl) ==
    LET c == nodes[nd][Digit(Hash[k], lvl)] IN
    IF c.leaf = NoLeaf THEN NoLeaf
    ELSE IF LeafKey(c.leaf) = k THEN c.leaf
    ELSE IF c.child = 0 THEN NoLeaf
    ELSE Walk(k, c.child, lvl + 1)

\* A walk for a key finds the leaf or marker last swapped into its cell. So no key sits in two
\* cells, and a later Load of a published key finds it.
PublishedFindable == \A k \in AllKeys : latest[k] # NoLeaf => Walk(k, 1, 0) = latest[k]

ResultIsOwnKey == \A c \in Callers : \A x \in DOMAIN results[c] : results[c][x] = Val(Key(c, x))

AtMostOnceDispatch == \A b \in DOMAIN batches : batches[b].dispatches <= 1

\* A call that starts after an Invalidate of its key returns gets a value from a Fetch that started
\* after the Invalidate began, or from a Prime published after it began.
FreshAfterInvalidate == \A c \in Callers : \A x \in DOMAIN results[c] :
    \A p \in Calls[c].after \cap Invalidators :
        Key(p, 1) = Key(c, x) => p \in batches[refs[c][x][1]].freshFor

Safety == /\ FetchedOnce /\ OncePerCall /\ PublishedFindable /\ ResultIsOwnKey
          /\ AtMostOnceDispatch /\ FreshAfterInvalidate

\* A cell's child, once set, never changes. Its leaf, once set, keeps its key, and each change
\* swaps a marker in for a leaf or a leaf in for a marker.
CellsKeepKeys == [][\A nd \in DOMAIN nodes : \A x \in Cells :
    LET now == nodes[nd][x]
        next == nodes'[nd][x]
    IN /\ now.child # 0 => next.child = now.child
       /\ now.leaf # NoLeaf =>
            /\ next.leaf # NoLeaf
            /\ batches'[next.leaf[1]].keys[next.leaf[2]] = LeafKey(now.leaf)
            /\ next.leaf # now.leaf => batches'[next.leaf[1]].marker # IsMarker(now.leaf)]_vars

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
NeverRefetched == \A k \in AllKeys : TimesFetched(k) <= 1
NoInvalidateSeals == ~invalidateSealed
NoLoadRestart == restarts \cap {"load", "loadall"} = {}
NoPrimeRestart == "prime" \notin restarts
\* A caller that waited on a leaf Invalidate has since swapped out still gets that leaf's result.
WaitersGetLatestLeaf == \A c \in Callers : \A x \in DOMAIN results[c] :
    refs[c][x] = latest[Key(c, x)]
NoPrimeFillsMarker == ~primeFilled
NoWalkPastMarker == ~walkedPastMarker
NoInvalidateLost == ~invalidateLost
====
