package fastloader

import (
	"context"
)

// Handle is one request's view of a Loader. It is one pointer, and copying it or storing it in a
// context costs no allocation. The zero Handle returns ErrZeroHandle.
type Handle[K comparable, V any] struct {
	req *requestState[K, V]
}

// Load resolves one key and blocks until its batch's Fetch returns. Loads one goroutine makes in
// a row never share a batch. Load a list with LoadAll.
//
// When ctx ends first, Load returns ctx's error at once, and the batch's Fetch carries on for the
// callers still waiting on it. Once every one of them has left, the Loader cancels the Fetch, or
// skips it if it has not started, and the next Load of key fetches it again. So a retry whose ctx
// always ends before Fetch returns never gets a value.
func (h Handle[K, V]) Load(ctx context.Context, key K) (V, error) {
	if h.req == nil {
		var zero V
		return zero, ErrZeroHandle
	}
	b, slot := h.req.resolve(key, h.req.l.hash(key))
	return b.wait(ctx, slot)
}

type slotRef[K comparable, V any] struct {
	b    *results[K, V]
	slot int
	hash uint64
}

// LoadAll resolves every key before it waits on any of them, and the keys the request does not
// have yet share batches. errs is nil when every key loaded. When ctx ends, LoadAll leaves every
// batch it still waits on, as Load does, and those keys get ctx's error.
func (h Handle[K, V]) LoadAll(ctx context.Context, keys []K) (vals []V, errs []error) {
	vals = make([]V, len(keys))
	if h.req == nil {
		return vals, fill(len(keys), ErrZeroHandle)
	}
	refs := make([]slotRef[K, V], len(keys))
	// A key that panics hashing must panic before any key counts as a waiter, or that key's
	// batch could never have its Fetch cancelled.
	for i, k := range keys {
		refs[i].hash = h.req.l.hash(k)
	}
	for i, k := range keys {
		refs[i].b, refs[i].slot = h.req.resolve(k, refs[i].hash)
	}
	for i, r := range refs {
		v, err := r.b.wait(ctx, r.slot)
		if err != nil {
			errs = setErr(errs, len(keys), i, err)
			continue
		}
		vals[i] = v
	}
	return vals, errs
}

func fill(n int, err error) []error {
	errs := make([]error, n)
	for i := range errs {
		errs[i] = err
	}
	return errs
}

// Prime stores val for key unless the request already has a result for key. After Invalidate it
// has none until a Load fetches key again. A Prime of a key whose Fetch is still running is
// dropped. If every caller of that Fetch then leaves, the next Load fetches key again.
func (h Handle[K, V]) Prime(key K, val V) {
	if h.req == nil {
		return
	}
	h.req.prime(key, val, h.req.l.hash(key))
}

// Invalidate makes the next Load of key fetch it again. Call it after the request writes key's
// row, for later Loads to read the new row, or to retry a key whose Load failed. Invalidate then
// Prime stores the Prime's value, unless a Load of key fetched it again in between.
//
// A Load that starts after Invalidate returns gets a value fetched after Invalidate began, or a
// later Prime's value. Loads already waiting on key keep the result they wait for. When key's batch
// is still collecting keys, Invalidate dispatches it early, and the next Load fetches key in a new
// batch.
//
// It is the Clear of other dataloaders, except that the old result stays in memory, with the keys
// fetched beside it, until the request ends.
func (h Handle[K, V]) Invalidate(key K) {
	if h.req == nil {
		return
	}
	h.req.invalidate(key, h.req.l.hash(key))
}
