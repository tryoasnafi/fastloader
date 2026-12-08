// Package fastloader batches and dedups the key lookups of one request, without locks.
//
// One [Loader] serves every request. Each request calls [Loader.Begin] with its context and loads
// through the [Handle] it returns. Loads that arrive within [Config.Wait] of a batch's first Load
// share one Fetch call, up to [Config.Capacity] keys, and Fetch sees each key once per request,
// however many keys the request loads.
//
// A GraphQL resolver that queries per object makes one query per element of a list. gqlgen
// resolves each element on its own goroutine. When the author resolver of each post calls
// [Handle.Load] instead, a page of 20 posts makes one Fetch for every author, as the package
// example shows. A goroutine that loads keys one after another waits for each Fetch, so
// load a list from one goroutine with [Handle.LoadAll].
//
// # Limits
//
//   - Fetch results are positional. A full-length vals slice in the wrong order passes, so a
//     query whose row order does not follow keys belongs in [NewMapped].
//   - Every caller of a key shares one V. Treat pointer, map and slice values as read-only.
//   - A Handle caches a key's error like its value, and it cannot forget a key. Read a row back
//     after writing it through a new Handle from Begin.
//   - A Handle keeps every key it loaded, and its value, until the request ends.
package fastloader

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"sync/atomic"
	"time"

	"github.com/tryoasnafi/fastloader/internal/cacheline"
	"github.com/tryoasnafi/fastloader/internal/word"
)

// ErrNotFound means a mapped Fetch succeeded and did not return the key.
// It never stands in for a Fetch error.
var ErrNotFound = errors.New("fastloader: key not found")

// ErrZeroHandle is returned by the zero Handle, usually one read from a context that the
// middleware calling Begin never set.
var ErrZeroHandle = errors.New("fastloader: zero Handle, get one from Loader.Begin")

// PanicError is every key's error when Fetch panics. Its message holds only the panic value, so a
// handler that shows err.Error() to clients does not leak the stack. Log Stack instead.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("fastloader: fetch panicked: %v", e.Value) }

// ErrFetchContract wraps every key's error when Fetch returns slices whose lengths do not
// match the keys, or modifies its keys. No key in that batch gets a value.
var ErrFetchContract = errors.New("fastloader: fetch result does not match keys")

const (
	defaultWait     = time.Millisecond
	defaultCapacity = 64

	// capacityLimit sets maxChunks, the chunk pointers every batch carries, and caps a batch's
	// dead-slot set at 8 KiB.
	capacityLimit = 1 << 16
)

// The packed batch word counts up to word.MaxCapacity claims. A capacityLimit above it makes this
// constant negative and fails the build.
const _ = uint64(word.MaxCapacity - capacityLimit)

// Config configures a Loader.
type Config[K comparable, V any] struct {
	// Fetch resolves unique keys and returns results in key order.
	// len(vals) must equal len(keys), unless every key has an error.
	// errs may be nil, one error for the whole batch, or one per key.
	// A database query whose row order does not follow keys belongs in NewMapped.
	// Fetch must not modify keys, because vals follow their order; a Fetch that does fails its
	// batch with ErrFetchContract. It must return fresh vals and errs slices, because the Loader
	// keeps them without copying.
	Fetch func(ctx context.Context, keys []K) ([]V, []error)
	// Wait is the coalescing window before an open batch seals (default 1ms).
	// Wait < 0 disables coalescing and dispatches each Load at once.
	Wait time.Duration
	// Capacity is the most keys per batch before it seals (default 64, max 65536), so it caps the
	// keys one Fetch call sees. Past its 8 inline slots, a batch allocates slots in doubling
	// chunks as keys claim them, so its memory follows the keys it holds, not Capacity.
	Capacity int
}

// Loader holds the configuration every request shares. It is safe for concurrent use, never
// written after New, and each request works through a Handle from Begin.
type Loader[K comparable, V any] struct {
	fetch    func(ctx context.Context, keys []K) ([]V, []error)
	wait     time.Duration
	capacity uint64
	seed     maphash.Seed
}

// New creates a Loader backed by cfg.Fetch. It panics if cfg.Fetch is nil or cfg.Capacity is
// outside 0..65536.
func New[K comparable, V any](cfg Config[K, V]) *Loader[K, V] {
	if cfg.Fetch == nil {
		panic("fastloader: Config.Fetch is nil")
	}
	return newLoader(cfg)
}

// NewMapped creates a Loader backed by a map-returning fetch. A non-nil err applies
// to every key. A key in keyErrs gets that error. Any other key missing from vals
// gets ErrNotFound. It panics if cfg.Fetch is set, fetch is nil, or cfg.Capacity is outside
// 0..65536.
func NewMapped[K comparable, V any](
	cfg Config[K, V],
	fetch func(ctx context.Context, keys []K) (vals map[K]V, keyErrs map[K]error, err error),
) *Loader[K, V] {
	if cfg.Fetch != nil {
		panic("fastloader: NewMapped takes its fetch as an argument, so Config.Fetch must be nil")
	}
	if fetch == nil {
		panic("fastloader: NewMapped fetch is nil")
	}
	cfg.Fetch = func(ctx context.Context, keys []K) ([]V, []error) {
		found, keyErrs, err := fetch(ctx, keys)
		if err != nil {
			return nil, []error{err}
		}
		vals := make([]V, len(keys))
		var errs []error
		for i, k := range keys {
			if e := keyErrs[k]; e != nil {
				errs = setErr(errs, len(keys), i, e)
				continue
			}
			if v, ok := found[k]; ok {
				vals[i] = v
				continue
			}
			errs = setErr(errs, len(keys), i, ErrNotFound)
		}
		return vals, errs
	}
	return newLoader(cfg)
}

func setErr(errs []error, n, i int, err error) []error {
	if errs == nil {
		errs = make([]error, n)
	}
	errs[i] = err
	return errs
}

func newLoader[K comparable, V any](cfg Config[K, V]) *Loader[K, V] {
	wait := cfg.Wait
	if wait == 0 {
		wait = defaultWait
	}
	capacity := cfg.Capacity
	switch {
	case capacity == 0:
		capacity = defaultCapacity
	case capacity < 0 || capacity > capacityLimit:
		panic(fmt.Sprintf("fastloader: Capacity %d is outside 1..%d", capacity, capacityLimit))
	}
	return &Loader[K, V]{
		fetch:    cfg.Fetch,
		wait:     wait,
		capacity: uint64(capacity),
		seed:     maphash.MakeSeed(),
	}
}

// Begin starts a request. Every Fetch for it runs under requestCtx. Once requestCtx ends, a Load of
// a key the request does not have yet fails with requestCtx's error, and keys it already holds keep
// their values. Each Begin dedups on its own, so call it once per request and pass the Handle down,
// usually in a context value.
func (l *Loader[K, V]) Begin(requestCtx context.Context) Handle[K, V] {
	return Handle[K, V]{req: &requestState[K, V]{l: l, ctx: requestCtx}}
}

// requestState is one request's batching state.
type requestState[K comparable, V any] struct {
	_ cacheline.Pad

	// Read by every Load. l and ctx are fixed at Begin, and each root cell is set by the first
	// keys to reach it.
	l    *Loader[K, V]
	ctx  context.Context
	root node[K, V]
	_    cacheline.Pad

	// Read by every claim, swapped by every rollover. spare is the next rollover's batch,
	// never published while it sits here.
	cur   atomic.Pointer[batch[K, V]]
	spare atomic.Pointer[batch[K, V]]
	_     cacheline.Pad
}
