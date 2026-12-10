# How fastloader works

The README states fastloader's guarantees. This file explains how the code upholds each one, and which check fails when a change breaks it.

## One request

`Loader` holds only what every request shares: Fetch, the config and a hash seed. Nothing writes it after `New`. `Begin` allocates a `requestState` with the request's context, the root of its trie, and pointers to the open batch called `cur` and a spare batch. Both stay nil until the first claim allocates the first batch and the spare behind it. A `Handle` is a pointer to that state and nothing else, so it fits in a context value without an allocation.

Nothing a request writes is shared with another request. Two requests on one Loader contend on nothing.

## The batch word

A batch keeps its whole dispatch state in one `uint64`, packed by `internal/word`:

```text
bit 63       sealed: no more claims
bits 62..32  written: slots whose key is committed
bits 31..0   claimed: slots handed out
```

A Load claims a slot with one CAS that adds 1 to `claimed`, setting `sealed` in the same CAS when it takes the last of `Capacity` slots. It writes its key into that slot, then commits with one atomic add of `1 << 32`. When the `Wait` timer fires it seals the batch with one atomic OR, and so does an `Invalidate` that finds its key's batch still open. Exactly one of those operations produces a word that is sealed with `written == claimed`, and that operation starts `execute`. A completing commit or an Invalidate starts it on a new goroutine, so the caller goes on, and the timer runs it in place. So no mutex guards a batch. The order of the atomic operations decides who dispatches, and nobody can dispatch twice or read a slot before its key is written.

`Capacity` is capped at 65,536, far below the 2^31 - 1 the word could count. Compile-time checks keep the cap under the word's limit and within the slots a batch's chunks can hold.

## Batch slots

A slot is a leaf: the key, its hash, and where the slot's result will be. A batch holds its first 8 slots inline and allocates the rest as claimers reach them, in chunks that double: slots 8 to 15, 16 to 31, 32 to 63 and so on, the last cut to `Capacity`. The first claimer to need a chunk allocates it and CASes it into the batch. A claimer that loses the CAS drops its own chunk and writes into the winner's, the same set-once pattern as a trie child. So a batch of up to 8 keys allocates nothing for its slots, and past its 8 inline slots no batch holds more than twice the slots it claimed.

Batches used to allocate room for `Capacity` keys up front, so claimers could write slots without a lock. At the default Capacity of 64, a request that loaded 5 keys paid for 128 slots, its batch and the spare behind it. Now that cost falls on batches that fill. A full 64-key batch allocates 3 chunks, 2 allocations each, and `execute` allocates the keys it copies for Fetch.

## Rollover and the spare

A claimer that finds the open batch sealed has to publish a new one. Allocating it on the spot would let every racer allocate, so each request keeps one spare batch. The claimer takes the spare with `Swap`, which makes it the spare's only owner, writes its own key into slot 0, and CASes it into `cur`. The winner arms the timer and allocates the next spare. A loser puts its batch back as the spare.

A claimer that finds no spare, because another claimer holds it, retries up to 64 times before allocating its own. The request's first batch has no spare before it and is allocated at once.

## The trie

Each request dedups its keys in a hash trie that only grows. A seeded `maphash` of the key picks a path through it: bits 0 to 3 pick one of the root's 16 cells, bits 4 to 7 a cell of the node below, and so on. A cell holds two pointers:

- `leaf`, the first key to reach the cell. The leaf is the key's batch slot, so a lookup compares the key in it and reads nothing else of the batch. It is set by CAS, and after that only swapped for another leaf of the same key, as [Invalidate](#invalidate) describes, so a cell never changes key.
- `child`, a node of 16 more cells for the keys that reach the cell later, set once by CAS and never changed after.

A Load:

1. walks its key's path, and waits on the leaf's slot if it finds the key;
2. otherwise claims a slot in the open batch and writes its key and hash into the slot's leaf;
3. CASes that leaf into the first cell on the path that has none. A cell whose leaf holds another key sends the Load one level down, after it CASes in a child node if the cell has none;
4. commits the slot.

The leaf CAS is the one step that makes a key visible, so no Load ever finds a half-published key to wait on, and nothing spins. Two first Loads of one key can claim slots in two different batches. One wins the leaf CAS. The loser finds the winner's leaf in the same cell, marks its own slot dead in a per-batch bitmap, and waits on the winner's slot. A Load that loses a child CAS drops its node and descends into the winner's.

The root's 16 cells sit inside `requestState`, so `Begin` allocates nothing else. A key that lands in an empty cell allocates nothing. One that lands on a cell whose leaf holds another key, and which has no child yet, allocates one 256-byte node. Past the hash's 64 bits every key picks cell 0, so keys whose whole hashes are equal chain one level apart and a walk still ends.

Nothing leaves the trie. A Handle keeps every key it loaded until the request ends, and the garbage collector then frees the trie with the request state. There is no key limit. Memory grows with the keys a request loads instead.

## Invalidate

`Invalidate` cannot empty its key's cell. Keys that reached the cell later sit in the nodes below it, and a walk that stopped at the empty cell would miss them and fetch them again. So Invalidate CASes a marker in for the key's leaf. A marker is a leaf with the key and hash and no result. Walks for other keys pass it like any other leaf. A Load that finds the marker claims a slot and CASes its leaf in for the marker, and a Prime CASes in its own.

A bare marker would let one Fetch call get a key twice, in two orders. Two rules close them:

- A Load that finds the marker claims in the open batch, which may still hold the key's old slot. So Invalidate first seals that batch when it is `cur`, with the OR the timer uses, and dispatches it if every claim has committed. That batch's Fetch starts after Invalidate began, and the Load claims in a new batch. A batch that is no longer `cur` was sealed before its rollover.
- A Load that found no leaf can claim a slot beside the slot of another Load of the same key, which publishes first and is then invalidated. The first Load's insert meets a marker its find never saw. So a Load replaces only the marker its find saw. On a newer one it marks its slot dead, commits, and starts over from a find that sees the marker. A Prime starts over the same way.

Only `swapInMarker` swaps out a leaf, and only for a marker. Invalidate calls it, and so does a Load or Prime that meets the leaf of an abandoned batch. An Invalidate that loses its CAS lost to another call that swapped in a marker first, and returns. The marker is its one allocation, and an Invalidate of a key the request lacks or has invalidated already allocates nothing. The old leaf stays in its batch, and the batch stays in memory, until the request ends.

The trie replaced a fixed open-addressing table that `Begin` sized up front. That table made `Begin` allocate 18.6 KiB, and a request past its key limit fetched keys again. `Begin` now allocates 704 bytes on amd64 and arm64, and no request has a key limit. The price is on hits. A hit walks one cell per level and reads the leaf at each, where the table probed one slot, so a hit costs more in a request with many keys. `BenchmarkTrie` measures hits, whole requests and `trie-B/key`, the bytes of trie nodes per key.

## Running a batch

`execute` copies the keys of the batch's live slots into one slice for Fetch, 1 allocation. Live slots hold distinct keys. A cell holds one leaf of its key at a time, and the two rules under [Invalidate](#invalidate) keep a key's next leaf out of the batch of the one before it, so leaving the dead slots out sends each key once. A batch with dead slots allocates once more, to map each slot to its result.

`execute` trusts nothing Fetch returns:

- It hashes the keys in order before and after Fetch. A Fetch that sorted or overwrote them fails every key with `ErrFetchContract`, because its values would follow the changed order.
- `internal/normalize` checks the lengths of `vals` and `errs`. Any combination that could give a key another key's value fails the whole batch with `ErrFetchContract`.
- A panic becomes a `*PanicError` for every key of the batch.

Waiters block on the batch's `done` channel, which `execute` closes after writing every result, or on their own ctx, as the next section describes.

## Callers that leave

A Load waits for its batch or for its own ctx, whichever ends first. When the ctx ends, the Load returns `ctx.Err()` at once and the batch carries on for the callers still waiting. Only the last caller to leave stops the Fetch, since a Fetch nobody waits for is load on the database and nothing else.

A batch's results hold a waiters word next to `done`:

```text
bit 63       abandoned: the count fell to 0 before Fetch returned
bit 62       running: Fetch has its ctx and may be running
bit 61       finished: Fetch returned, or execute skipped it
bits 60..0   callers waiting
```

A caller joins when it claims a slot or finds the key's leaf. Joining adds 1 to the count, or, on a batch whose `done` is closed, only reads the abandoned bit. A claimer joins before it commits, and a batch cannot dispatch before its claimers count. A caller whose ctx ends leaves with one CAS that subtracts 1. The leave that takes the count to 0 sets the abandoned bit in that CAS, and if the running bit is set it cancels Fetch's ctx with a cause the Loader never returns. A leave on a finished batch changes nothing. A LoadAll whose ctx ends leaves every batch it still waits on, not just the first.

`execute` checks the abandoned bit before it builds Fetch's ctx and skips Fetch if it is set. Otherwise it derives the ctx from the request's with `context.WithCancelCause`, stores the cancel func, and sets the running bit with an OR that returns the old word. A leave between the check and the OR saw no running bit and cancelled nothing. The OR's abandoned bit then makes `execute` skip Fetch instead. After Fetch returns, the OR that sets the finished bit reads the abandoned bit once more, and an abandoned batch drops whatever Fetch returned.

No caller may get an abandoned batch's result, because it is the error of a ctx that was never theirs. A Load or Prime that meets an abandoned batch's leaf swaps a marker in for it, as Invalidate does, and starts the key over. The next Load fetches the key again. A Load that stays keeps its batch alive, since the count never reaches 0 while it waits, and other callers leaving cannot fail it.

The request's ctx is different, because it belongs to every caller. Once it ends, a Load of a key the request does not yet hold fails with its error, and a batch that starts after it ended caches that error.

`MaxFetches` gives the Loader a buffered channel with that many places, which every request shares. `execute` takes a place after it sets the running bit. A batch waiting for a place is then cancelled the way a running Fetch is: its last leave cancels its ctx, and the batch drops out of line without calling Fetch. It gives the place back as soon as Fetch returns. It first tries the channel without blocking, because only a batch that has to wait needs its ctx's `Done`, and `Done` allocates a channel.

Fetch's ctx costs 2 allocations per Fetch call, the `cancelCtx` and its cancel func.

## Memory layout

Fields written on the hot path sit between cache-line pads, 128 bytes on amd64, arm64 and ppc64, so a claim on one batch does not slow a walk of the trie. `TestLayout` fails when a new field lands on a line it should not share.

## Where each part is checked

| Part | Check |
|---|---|
| Batch word protocol, rollover, spare | `spec/tla/batch/Batch.tla`, 13 configs |
| Trie, batches, LoadAll, Prime, Invalidate, callers that leave | `spec/tla/loader/Loader.tla`, 44 configs, and `TestReplayTraces` runs 264 of its behaviours through the Go code |
| A leaf CAS lost after its load saw the cell empty or the marker find saw, inside one spec step | `TestForcedInterleavings` |
| A chunk CAS lost to another claimer, past the 8 inline slots the spec stays within | `TestForcedInterleavings` |
| A leave between `execute`'s abandoned check and its running bit, or between its finished bit and its close of `done`, each one spec step | `TestForcedInterleavings` |
| A cancelled Fetch, a skipped one, and a caller that stays | `TestAbandon` |
| The cap on Fetch calls in flight, shared by every request | `TestMaxFetches` |
| Word bit arithmetic | `spec/lean/Fastloader/Word.lean` and `TestWord` |
| Result normalization | `spec/lean/Fastloader/Normalize.lean` and `TestResults` |
| Allocation counts | `TestAllocationBudget` |
| Cache-line layout | `TestLayout` |
| Hooks compile away | `TestHooks` |

The model checks run at small sizes, up to 4 claimers on one batch and 4 callers on one request, as the READMEs beside each spec list. They cover the design. The trace replay is what ties the design to this Go code.
