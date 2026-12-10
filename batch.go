package fastloader

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"math/bits"
	"runtime/debug"
	"sync/atomic"

	"github.com/tryoasnafi/fastloader/internal/cacheline"
	"github.com/tryoasnafi/fastloader/internal/normalize"
	"github.com/tryoasnafi/fastloader/internal/word"
)

// results is the part of a batch that waiters read. Leaves point here, so a Prime allocates a
// primed, not a batch with its padded word, inline slots and chunk pointers.
type results[K comparable, V any] struct {
	// Fixed before the batch is published.
	done chan struct{}

	// Written once before done closes, by execute or by prime, read by waiters after.
	vals    []V
	errs    []error
	err     error
	slotIdx []int

	// waiters counts the callers waiting on the batch in its low bits, beside abandonedBit,
	// runningBit and finishedBit. A primed result keeps it 0.
	waiters atomic.Uint64
	// cancelFetch cancels the running Fetch. execute writes it before the Or that sets runningBit,
	// and a leave reads it only after its CAS saw that bit.
	cancelFetch context.CancelCauseFunc
}

const (
	// abandonedBit is set by the leave that takes the count to 0 before execute finishes. Nobody
	// uses an abandoned batch's results; the next Load of its keys fetches them again.
	abandonedBit uint64 = 1 << 63
	// runningBit is set once cancelFetch is, just before execute calls Fetch.
	runningBit uint64 = 1 << 62
	// finishedBit is set when execute has decided the batch's results. No leave abandons it after.
	finishedBit uint64 = 1 << 61
	waiterCount        = finishedBit - 1
)

// errAbandoned is an abandoned batch's error, and no caller ever gets it: join refuses an
// abandoned batch, and a batch is abandoned only once nobody waits on it.
var errAbandoned = errors.New("fastloader: every caller waiting on the batch left")

// join counts the caller as waiting on r and reports whether r can be its result. False means every
// caller waiting on r's batch left first, so the caller must drop the leaf and fetch the key again.
// A finished result is only checked, never counted.
func (r *results[K, V]) join() bool {
	hookAt(siteJoin)
	select {
	case <-r.done:
		return r.waiters.Load()&abandonedBit == 0
	default:
		return r.waiters.Add(1)&abandonedBit == 0
	}
}

// leave stops counting a caller whose ctx ended before done closed. The leave that takes the count
// to 0 sets abandonedBit in the same CAS, so a join after it sees the bit, and cancels Fetch if it
// is running.
func (r *results[K, V]) leave() {
	for {
		old := r.waiters.Load()
		if old&finishedBit != 0 {
			return
		}
		next := old - 1
		if next&waiterCount == 0 {
			next |= abandonedBit
		}
		if r.waiters.CompareAndSwap(old, next) {
			if next&abandonedBit != 0 && next&runningBit != 0 {
				r.cancelFetch(errAbandoned)
			}
			return
		}
	}
}

func (r *results[K, V]) abandoned() bool { return r.waiters.Load()&abandonedBit != 0 }

// batch collects claimed keys until it seals, then runs one Fetch for all of them.
// Only the atomic operation whose new word passes word.Complete dispatches execute, so it runs once,
// and it writes every result field before it closes done.
type batch[K comparable, V any] struct {
	_ cacheline.Pad

	// Written by every claim and commit. dead shares the line because the claimer that sets it has
	// just written state.
	state atomic.Uint64
	// dead marks slots whose claimer lost the leaf CAS to the same key and waits on the winner's
	// slot, so execute leaves them out. The first such claimer allocates it, once per batch.
	dead atomic.Pointer[slotSet]
	_    cacheline.Pad

	results[K, V]
	req *requestState[K, V]
	// Each slot's leaf holds its key and publishes the slot in the request's trie. Slots 0 to 7 sit
	// here, and chunks[i] holds slots 8<<i to 16<<i - 1, allocated by the first claimer to need it.
	inline [inlineSlots]leaf[K, V]
	chunks [maxChunks]atomic.Pointer[[]leaf[K, V]]
}

const (
	inlineBits  = 3
	inlineSlots = 1 << inlineBits
	// Chunks double, so past its 8 inline slots a batch allocates fewer than twice the slots it
	// claims.
	maxChunks = 13
)

// The inline slots and every chunk hold 8<<maxChunks slots. A capacityLimit above that makes this
// constant negative and fails the build.
const _ = uint(inlineSlots<<maxChunks - capacityLimit)

// slotLeaf returns slot's leaf. The first claimer of a chunk's slots allocates it, and a claimer
// that loses the CAS drops its own chunk and uses the winner's.
func (b *batch[K, V]) slotLeaf(slot int) *leaf[K, V] {
	if slot < inlineSlots {
		return &b.inline[slot]
	}
	width := bits.Len(uint(slot))
	start := 1 << (width - 1)
	c := &b.chunks[width-inlineBits-1]
	leaves := c.Load()
	if leaves == nil {
		hookAt(siteChunkCAS)
		fresh := make([]leaf[K, V], min(start, int(b.req.l.capacity)-start))
		if c.CompareAndSwap(nil, &fresh) {
			leaves = &fresh
		} else {
			leaves = c.Load()
		}
	}
	return &(*leaves)[slot-start]
}

// slotSet holds one bit per batch slot. add is an atomic Or, so claimers marking different slots
// of one word never lose each other's bit.
type slotSet []atomic.Uint64

const slotsPerWord = 64

func newSlotSet(capacity int) slotSet {
	return make(slotSet, (capacity+slotsPerWord-1)/slotsPerWord)
}

func (s slotSet) add(slot int) { s[slot/slotsPerWord].Or(1 << (slot % slotsPerWord)) }

func (s slotSet) has(slot int) bool { return s[slot/slotsPerWord].Load()&(1<<(slot%slotsPerWord)) != 0 }

// spareSpinLimit bounds how long a rollover that finds no spare waits for the goroutine holding
// it to publish, before it allocates a batch of its own.
const spareSpinLimit = 64

// claim takes a slot for key in the request's open batch, rolling over to a new batch when there
// is none or the open one is sealed. It fills the slot's leaf, which nothing reads before the
// leaf is published or the slot committed.
func (req *requestState[K, V]) claim(key K, hash uint64) (*batch[K, V], *leaf[K, V]) {
	l := req.l
	if l.wait < 0 {
		b := req.newBatch()
		b.inline[0] = leaf[K, V]{hash: hash, key: key, r: &b.results}
		b.state.Store(word.Pack(true, 0, 1))
		return b, &b.inline[0]
	}
	spins := 0
	for {
		hookAt(siteClaim)
		b := req.cur.Load()
		if b != nil {
			old := b.state.Load()
			if old&word.SealedBit == 0 {
				if b.state.CompareAndSwap(old, word.ClaimStep(l.capacity, old)) {
					slot := int(old & word.ClaimedMask)
					lf := b.slotLeaf(slot)
					*lf = leaf[K, V]{hash: hash, key: key, r: &b.results, slot: slot}
					return b, lf
				}
				continue
			}
			if req.cur.Load() != b {
				continue
			}
		}
		// Rollover takes the spare with Swap, which makes this goroutine its only writer until
		// the CAS publishes it, so racers allocate nothing. A racer that finds no spare spins while
		// the holder publishes, then allocates. The request's first batch has no spare before it.
		hookAt(siteRollover)
		next := req.spare.Swap(nil)
		if next == nil {
			if b != nil && spins < hookSpareSpinLimit(spareSpinLimit) {
				spins++
				continue
			}
			next = req.newBatch()
		}
		hookAt(siteHoldingSpare)
		next.inline[0] = leaf[K, V]{hash: hash, key: key, r: &next.results}
		next.state.Store(word.Pack(l.capacity == 1, 0, 1))
		if req.cur.CompareAndSwap(b, next) {
			if l.capacity > 1 {
				hookArmTimer(l.wait, next, next.onTimer)
			}
			if req.spare.Load() == nil {
				req.spare.CompareAndSwap(nil, req.newBatch())
			}
			return next, &next.inline[0]
		}
		// Nobody saw next. Offer it back as the spare; the next holder overwrites its word.
		next.inline[0] = leaf[K, V]{}
		req.spare.CompareAndSwap(nil, next)
	}
}

func (req *requestState[K, V]) newBatch() *batch[K, V] {
	return &batch[K, V]{results: results[K, V]{done: make(chan struct{})}, req: req}
}

// commit counts the slot as written. The commit that completes the batch starts execute on its
// own goroutine, so its caller goes on to wait under its own ctx.
func (b *batch[K, V]) commit() {
	hookAt(siteCommit)
	if word.Complete(b.state.Add(word.WrittenOne)) {
		go b.execute()
	}
}

// seal closes the batch to claims and reports whether the caller must dispatch it, because it was
// open and every claim had committed. Otherwise its last committer dispatches it, or an earlier
// seal or the capacity path sealed it.
func (b *batch[K, V]) seal() bool {
	old := b.state.Or(word.SealedBit)
	if old&word.SealedBit != 0 {
		return false
	}
	_, written, claimed := word.Unpack(old)
	return written == claimed
}

// onTimer runs on the timer's goroutine when the Wait window ends. A seal that completes the batch
// executes it right there, with no goroutine of its own.
func (b *batch[K, V]) onTimer() {
	if b.seal() {
		b.execute()
	}
}

// execute calls Fetch once for the batch's live keys, under a ctx derived from the request's that
// the batch's last leave cancels, then closes done.
func (b *batch[K, V]) execute() {
	defer func() {
		b.waiters.Or(finishedBit)
		hookAt(siteCloseDone)
		close(b.done)
	}()
	hookExecute(siteStart, b)
	_, _, claimed := word.Unpack(b.state.Load())
	n := int(claimed)
	l := b.req.l
	ctx := b.req.ctx
	if err := ctx.Err(); err != nil {
		b.err = err
		return
	}
	if b.abandoned() {
		b.err = errAbandoned
		return
	}
	// Live slots hold distinct keys. A key's leaf changes only through Invalidate, which seals the
	// key's open batch first, and a Load that an Invalidate overtakes marks its slot dead. Only a
	// dead slot repeats a key, so leaving dead slots out sends each key once.
	dead := b.dead.Load()
	if dead != nil {
		b.slotIdx = make([]int, n)
	}
	keys := make([]K, 0, n)
	for s := range n {
		if dead != nil {
			if dead.has(s) {
				continue
			}
			b.slotIdx[s] = len(keys)
		}
		keys = append(keys, b.slotLeaf(s).key)
	}
	if len(keys) == 0 {
		return
	}
	fetchCtx, cancel := context.WithCancelCause(ctx)
	b.cancelFetch = cancel
	hookAt(siteRunningBit)
	// A leave that abandoned the batch since the check above saw no runningBit, so it cancelled
	// nothing, and Fetch is skipped here instead.
	if b.waiters.Or(runningBit)&abandonedBit != 0 {
		cancel(nil)
		b.err = errAbandoned
		return
	}
	holdsSlot := false
	if l.fetchSlots != nil {
		select {
		case l.fetchSlots <- struct{}{}:
			holdsSlot = true
		default:
			// Past MaxFetches the batch waits here with runningBit set, so its last leave cancels
			// fetchCtx and the batch gives up its place in line without calling Fetch. Done
			// allocates its channel, which a batch that finds a free slot never needs.
			select {
			case l.fetchSlots <- struct{}{}:
				holdsSlot = true
			case <-fetchCtx.Done():
			}
		}
	}
	if fetchCtx.Err() != nil {
		if holdsSlot {
			<-l.fetchSlots
		}
		cancel(nil)
		if b.waiters.Or(finishedBit)&abandonedBit != 0 {
			b.err = errAbandoned
		} else {
			b.err = ctx.Err()
		}
		return
	}
	before := keysChecksum(l.seed, keys)
	returned := false
	defer func() {
		if returned {
			return
		}
		// returned is false only when Fetch called runtime.Goexit and skipped the code below.
		if holdsSlot {
			<-l.fetchSlots
		}
		cancel(nil)
		b.err = errFetchExited
	}()
	vals, errs, panicErr := callFetch(l.fetch, fetchCtx, keys)
	returned = true
	if holdsSlot {
		<-l.fetchSlots
	}
	hookExecute(siteFinish, b)
	abandoned := b.waiters.Or(finishedBit)&abandonedBit != 0
	cancel(nil)
	switch {
	case abandoned:
		b.err = errAbandoned
	case panicErr != nil:
		b.err = panicErr
	case keysChecksum(l.seed, keys) != before:
		b.err = errFetchModifiedKeys
	default:
		b.vals, b.errs, b.err = normalize.Results(len(keys), vals, errs, ErrFetchContract)
	}
}

// errFetchModifiedKeys fails a batch whose Fetch modified its keys, because vals then follow the
// modified order and slots would read another key's value.
var errFetchModifiedKeys = fmt.Errorf("%w: fetch modified its keys", ErrFetchContract)

// errFetchExited fails a batch whose Fetch never returned because it called runtime.Goexit, as
// t.FailNow does in a test's fake Fetch.
var errFetchExited = fmt.Errorf("%w: fetch called runtime.Goexit", ErrFetchContract)

// fnvPrime64 is the 64-bit FNV hash prime. Multiplying by it before each key makes the sum
// depend on key order.
const fnvPrime64 = 0x100000001b3

// keysChecksum hashes keys in order, so a Fetch that sorts or overwrites them changes it.
func keysChecksum[K comparable](seed maphash.Seed, keys []K) uint64 {
	var sum uint64
	for i, k := range keys {
		sum = sum*fnvPrime64 ^ maphash.Comparable(seed, k) ^ uint64(i)
	}
	return sum
}

func callFetch[K comparable, V any](
	fetch func(context.Context, []K) ([]V, []error), ctx context.Context, keys []K,
) (vals []V, errs []error, panicErr error) {
	defer func() {
		if r := recover(); r != nil {
			panicErr = &PanicError{Value: r, Stack: debug.Stack()}
		}
	}()
	vals, errs = fetch(ctx, keys)
	return vals, errs, nil
}

// result reads slot's result once done is closed.
func (b *results[K, V]) result(slot int) (V, error) {
	var zero V
	if b.err != nil {
		return zero, b.err
	}
	i := slot
	if b.slotIdx != nil {
		i = b.slotIdx[slot]
	}
	if b.errs != nil && b.errs[i] != nil {
		return zero, b.errs[i]
	}
	return b.vals[i], nil
}

// wait blocks until the batch executed or ctx ends. A caller whose ctx ends leaves the batch.
func (b *results[K, V]) wait(ctx context.Context, slot int) (V, error) {
	hookAt(siteWaitAll)
	select {
	case <-b.done:
	default:
		select {
		case <-b.done:
		case <-ctx.Done():
			b.leave()
			var zero V
			return zero, ctx.Err()
		}
	}
	return b.result(slot)
}
