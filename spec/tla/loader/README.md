# Loader.tla: one request's trie, batches and callers

Model checks one request on a Loader: claim, rollover and execute (`batch.go`), the trie and Prime (`trie.go`), and LoadAll (`handle.go`). Requests share nothing but the Loader's configuration, so one request is the whole state worth checking. The word protocol itself is checked in `../batch`, so here a claim and a commit are each one atomic step and execute runs inside the step that dispatches. The header of `Loader.tla` holds the property card and lists what must not happen and what the spec leaves out.

A request starts with an empty root node and no batch. A Load walks its key's path one cell per step. On a miss it claims a batch slot, then CASes a leaf for that slot into the first empty cell on the path, CASing a child node into a cell whose leaf holds another key. A Load whose leaf CAS loses to the same key marks its own slot dead and waits on the winner's, so execute leaves that slot out of Fetch. Each rollover takes the request's spare batch with `Swap` and refills it, and the first rollover allocates its own batch.

Nodes have 16 cells, as in the Go code. k1 and k2 share root cell 0 and part at the next level. In the `chain` scenario all three keys hash to 0, as keys whose whole 64-bit hashes are equal do, so each key sits one level below the one before it.

```bash
scripts/tlc_check.sh spec/tla/loader/Loader.tla  # needs Java and tla2tools.jar, see the script; about a minute
```

`Safety` is `FetchedOnce`, `PublishedFindable`, `ResultIsOwnKey` and `AtMostOnceDispatch`. `FetchedOnce` says Fetch sees each key at most once per request, within one call and across calls. `PublishedFindable` says every leaf ever published is the one a walk for its key finds, so no key is published twice and none is lost. Every holds config also checks `SpareSafety`, the action property `CellsSetOnce`, which says a leaf or child never changes once set, and `EventualAllDone` under weak fairness. `SpareSafety` says a batch is published at most once, the spare is never a published batch, and nothing claims, arms or dispatches a batch before it is published.

## Results

| Config | Expect | Verdict | What it shows |
|---|---|---|---|
| Dedup | holds | holds | Two Loads of k1 and one of k2, which share root cell 0, over 46,358 states |
| Chain | holds | holds | Three keys with equal hashes, chained one level apart, over 101,298 states |
| LoadAll | holds | holds | LoadAll of k1, k2, k1 beside a Load of k2, over 5,755 states |
| Prime | holds | holds | A Prime of k1 racing two Loads of k1, over 2,551 states |
| DeadSlotTaken | violated | violated | Witness: a Load loses its leaf CAS to the same key and waits on the winner's slot |
| ChildCASLost | violated | violated | Witness: two Loads race to CAS a child into one cell, and the loser descends into the winner's node |
| ChainGrows | violated | violated | Witness: keys with equal hashes chain two child nodes below the root |
| DeadSlotDropped | violated | violated | Witness: a batch executes with a dead slot left out of Fetch beside a live one |
| AllDeadBatchSkipsFetch | violated | violated | Witness: a batch whose every slot is dead executes without calling Fetch |
| LoadAllSpansBatches | violated | violated | Witness: LoadAll's keys land in more than one batch |
| PrimeHit | violated | violated | Witness: a Load hits the leaf Prime published |

A holds config lists in its `unreachable:` line the labels its scenario cannot reach, and `tlc_check.sh` reports a holds as vacuous when any other label never ran.

## Backtests

Both boolean constants in `Loader.tla`, `ChildByCAS` and `DeadSlots`, are TRUE in the design. Each backtest sets one FALSE, bringing back a past bug or a rejected design, and the invariant that guards it must break. Both are violated as expected.

| Config | Turned off | What breaks |
|---|---|---|
| BacktestLoserSlotExecutes | `DeadSlots` | A bug of the dedup table the trie replaced: the Load that loses the leaf CAS to k1 still executes its own slot, and k1 reaches Fetch twice (`FetchedOnce`) |
| BacktestChildStoreDropsNode | `ChildByCAS` | k2 and k3 both find k1's cell without a child; k2 publishes into its node, k3 Stores its own over it, and k2's leaf is lost (`PublishedFindable`) |

## Replaying traces through the Go code

```bash
scripts/loader_traces.sh     # writes testdata/loader-traces, under a minute
go test -tags fastloader_testhook -run TestReplayTraces .
```

Git ignores `testdata/loader-traces`, so in a fresh clone `TestReplayTraces` skips until `loader_traces.sh` has written it. Set `FASTLOADER_REQUIRE_TRACES=1` to make missing traces a failure, as CI does. `loader_traces.sh` needs the same Java and tla2tools.jar as `tlc_check.sh`.

`scripts/loader_traces.sh` exports 87 behaviours of the design: the counterexample of each of the 7 witness configs, and 20 random runs of each holds config from the initial state until every process is Done. Each is TLC's own JSON dump, gzipped. `TestReplayTraces` in `testhook_test.go` reads each dump. A step's process is TLC's `self`, or for the timer, the one process at the step's label. The test reads the scenario from the spec's `setup` variable, then runs the behaviour through the Go code. Every caller is a goroutine, and the hooks in `testhook_on.go` stop each goroutine where a spec step starts, so exactly one goroutine moves per step, in the trace's order. After every step the test compares the request with the spec state: `cur`, the spare, and every cell of every trie node, its leaf's batch, slot, key and hash and its child; each published batch's word, keys, dead slots and done channel; and every Fetch call's keys. It binds each spec batch and node to the Go object it first finds in the same role, so a later step that finds another object there fails. At the end it compares what each caller returned.

The Go code runs at the spec's sizes for this: Capacity from the config, each key hashed to the value the spec's `Hash` gives it, and a rollover that finds no spare allocating at once, as the spec's one-step rollover does. Timers fire when the trace's timer process fires them. In a normal build the hooks are the empty functions in `testhook_off.go` and compile away, and `TestHooks` in `testhook_off_test.go` checks that a user's build inlines every hook away.

The library's coverage under the random runs shows what no trace reaches:

```bash
go test -tags fastloader_testhook -run 'TestReplayTraces/./.*-sim[0-9]+$' -coverprofile=cover.out . && go tool cover -func=cover.out
```

Uncovered by design: the races inside one step that `../batch/Batch.tla` checks (a lost word CAS, the spare spin, a lost rollover CAS and its put-back); a leaf CAS lost after its load saw the cell empty, and a lost CAS on a batch's dead-slot bitmap, both inside one spec step, with the first forced by `TestForcedInterleavings`; a lost CAS on a chunk of a batch's slots past the first 8, which the replay's Capacity never reaches, also forced by `TestForcedInterleavings`; `maphash`, which the replay replaces with the spec's hashes; and the paths the spec leaves out.

## Limits

- The verdicts cover the design at these sizes: up to 3 callers, 3 keys, 3 trie levels and Capacity 2. The replay ties 87 of its behaviours to the Go code, not every behaviour.
- Left out: Fetch internals and normalize (proved in `../../lean`), memory ordering (Go's atomics are sequentially consistent), request ctx cancellation, a Fetch that modifies keys (execute checksums the keys around Fetch), hashing panics, `Wait < 0`, whose race to publish a key `TestForcedInterleavings` forces, the chunks that hold a batch's slots past its 8 inline ones, and the refill's `Load` before its CAS, which only decides whether an allocation is wasted.
- The hashes put every key in root cell 0, which maximizes contention on one path but never checks spread across cells.
