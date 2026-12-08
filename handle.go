package fastloader

import (
	"context"
)

// Handle is one request's view of a Loader. It is one pointer, so copying it or storing it in a
// context costs no allocation. The zero Handle returns ErrZeroHandle.
type Handle[K comparable, V any] struct {
	req *requestState[K, V]
}

// Load resolves one key and blocks until its batch's Fetch returns, so Loads one goroutine makes
// in a row never share a batch. Load a list with LoadAll. ctx bounds only this caller's wait.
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
}

// LoadAll resolves every key before waiting on any of them, so the keys the request does not have
// yet share batches. errs is nil when every key loaded.
func (h Handle[K, V]) LoadAll(ctx context.Context, keys []K) (vals []V, errs []error) {
	vals = make([]V, len(keys))
	if h.req == nil {
		return vals, fill(len(keys), ErrZeroHandle)
	}
	refs := make([]slotRef[K, V], len(keys))
	for i, k := range keys {
		refs[i].b, refs[i].slot = h.req.resolve(k, h.req.l.hash(k))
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

// Prime stores val for key unless the request already has the key.
func (h Handle[K, V]) Prime(key K, val V) {
	if h.req == nil {
		return
	}
	h.req.prime(key, val, h.req.l.hash(key))
}
