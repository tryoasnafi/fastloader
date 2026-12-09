# Batch.tla: the packed batch word

Model checks the protocol `batch.go` runs on one packed batch word (`internal/word`): claim, commit, timer seal, capacity seal and rollover. The header of `Batch.tla` says what a violation would mean, which configs witness each race, and what the spec leaves out.

A request starts with no batch and no spare, so its first claimers allocate at once. After that, rollover takes the request's spare batch with `Swap`, spins up to `SpinLimit` times while another claimer holds it, then allocates; the winner refills the spare and a loser puts its batch back. `SpareRollover = FALSE` models rollover without the spare, where every racer allocates its own successor.

```bash
scripts/tlc_check.sh spec/tla/batch/Batch.tla  # needs Java and tla2tools.jar, see the script; AsBuilt takes about a minute
go run ./scripts/tlaconfigs                    # rewrites every .cfg here from scripts/tlaconfigs/batch.go
```

Edit the table in `scripts/tlaconfigs/batch.go`, not the `.cfg` files. CI fails when they differ.

## Results

| Config | Expect | Verdict | What it shows |
|---|---|---|---|
| AsBuilt | holds | holds | The design: 3 claimers, Capacity 2, timer on, spare rollover with one spin: `Safety` and `EventualAllDone` |
| NoSpin | holds | holds | `SpinLimit` 0: a claimer that finds no spare allocates at once |
| CapacityOne | holds | holds | Capacity 1, every successor sealed when published, no timer (`Arm` unreachable) |
| RolloverWithoutSpare | holds | holds | Rollover without the spare, every racer allocates (`Install`, `Refill` unreachable) |
| Wider | holds | holds | 4 claimers, Capacity 3, rollover without the spare. With the spare, 4 claimers ran past 9 minutes and 4.6 GB, so AsBuilt covers the spare with 3 |
| TimerSealsWithPendingCommit | violated | violated | Witness: the timer seals while a claimed slot is uncommitted, so AsBuilt met that race |
| RolloverCasLost | violated | violated | Witness: two claimers race the rollover CAS and one loses |
| SpareFallback | violated | violated | Witness: a claimer finds no spare after its spins and allocates |
| SparePutBack | violated | violated | Witness: a rollover loser offers its successor back as the spare |
| NoTimer | violated | violated | Witness for `EventualAllDone`: without the timer, a batch short of Capacity never dispatches |
| DispatchOnSealOnly | violated | violated | Mutation: a timer that dispatches on its seal alone reads an unwritten slot (`NoTornReads`) |
| CommitIgnoresSealed | violated | violated | Mutation: a committer that ignores `sealed` dispatches one batch twice (`AtMostOnceDispatch`) |
| SpareByLoad | violated | violated | Mutation: a rollover that reads the spare with `Load` publishes one batch twice, and two claimers own slot 0 (`UniqueSlots`) |

`Safety` is `AtMostOnceDispatch`, `NoTornReads`, `NoLateClaim`, `NoEmptyDispatch`, `UniqueSlots`, `WordInRange` and `SpareSafety`. `SpareSafety` says a batch is published at most once, the spare and every claimer's successor are unpublished, no two claimers hold one successor, no claimer holds the spare, and nothing claims, arms or dispatches an unpublished batch.

## Step map

| Label | Go code it models |
|---|---|
| `Claim` | `claim` in `batch.go`: CAS `claimed + 1` while `sealed` is clear, setting `sealed` with the last slot |
| `Rollover` | `next := req.spare.Swap(nil)`, or a spin back to `Claim` when a batch exists, or a fresh batch (`batch.go` claim). Without the spare: `req.cur.CompareAndSwap(b, next)` with a fresh next word `word.Pack(capacity == 1, 0, 1)`, and a loser drops its unseen batch |
| `Install` | `req.cur.CompareAndSwap(b, next)` with next owning slot 0; a loser runs `req.spare.CompareAndSwap(nil, next)` |
| `Arm` | Only the CAS winner starts `time.AfterFunc`, after the CAS |
| `Refill` | The winner's `req.spare.CompareAndSwap(nil, req.newBatch())` |
| `WriteKey` | `*lf = leaf{hash, key, ...}` in the slot's leaf (`batch.go` claim) |
| `Commit` | `commit`: `state.Add(1 << 32)`; dispatch on `sealed && written == claimed` |
| `Fire` | `onTimer`: `state.Or(word.SealedBit)`; dispatch when the old word was unsealed and complete |

## Limits

- The verdicts cover the design, not Go code, and these sizes: up to 4 claimers and Capacity 3 for the word protocol, 3 claimers for the spare.
- Left out: the `Wait < 0` private batch, memory ordering (Go's atomics are sequentially consistent), and the refill's `Load` before its CAS, which only decides whether an allocation is wasted.
- Backtest: none, since no bug was ever found in the word protocol, so the mutation configs stand in to show the invariants catch a broken dispatch rule.
