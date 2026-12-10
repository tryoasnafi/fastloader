// Package fastloader batches and deduplicates the key lookups of one request, without locks.
//
// One [Loader] serves every request. Each request calls [Loader.Begin] with its context and loads
// through the [Handle] it returns. Loads that arrive within [Config.Wait] of a batch's first Load
// share one Fetch call, up to [Config.Capacity] keys. Fetch sees each key once per request,
// however many keys the request loads, until [Handle.Invalidate] makes the next Load of a key
// fetch it again.
//
// A GraphQL resolver that queries per object makes one query per element of a list. gqlgen
// resolves each element on its own goroutine. When the author resolver of each post calls
// [Handle.Load] instead, a page of 20 posts makes one Fetch for every author, as the package
// example shows. A goroutine that loads keys one after another waits for each Fetch, so
// load a list from one goroutine with [Handle.LoadAll].
//
// A Load waits for its batch or for its own ctx. When the ctx ends first, the Load returns the
// ctx's error at once and the batch carries on for the callers still waiting. When the last of
// them leaves, the Loader cancels the batch's Fetch, or skips it if it has not started, and the
// next Load of its keys fetches them again. No caller gets the error of a Fetch the others left.
//
// # New or NewMapped
//
// [New] takes a Fetch that returns one value per key, in key order. A key with no value keeps its
// slot, with a zero value and its own error, and only that key fails. A Fetch that returns fewer
// values than keys fails its whole batch with [ErrFetchContract], because the Loader cannot tell
// which key is missing. [NewMapped] takes a Fetch that returns a map, and a key missing from it
// gets [ErrNotFound] while the other keys load. It suits a SQL IN query, whose rows come back in
// any order and skip keys with no row.
//
// # Limits
//
//   - Every caller of a key in a request shares one V. Treat pointer, map and slice values as
//     read-only, or copy one before changing it.
//   - A Handle keeps a key's first result, value or error, for the rest of the request. Call
//     [Handle.Invalidate] to fetch the key again after a write, or to retry a failure.
//   - A Handle keeps every key it loaded, and its value, until the request ends, and Invalidate
//     frees nothing. A job that walks a whole table should Begin a Handle per chunk of keys.
//   - [Config.Capacity] bounds the keys in one Fetch call, not how many calls run at once. Set
//     [Config.MaxFetches] to cap those across every request.
//   - A key the request does not have waits up to [Config.Wait] for its Fetch, and Loads one
//     goroutine makes in a row never share a batch. Load a list with [Handle.LoadAll].
//   - When every caller of a batch leaves, the Loader cancels its Fetch and keeps no result. A
//     retry loop whose per-attempt timeout ends before Fetch returns never gets a value. Give
//     each attempt more time than Fetch takes, or retry under one context.
//   - A key that is or holds a floating-point NaN fails its batch with [ErrFetchContract].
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

// PanicError is every key's error when Fetch panics. Its message holds only the panic value, and a
// handler that shows err.Error() to clients leaks no stack. Log Stack instead.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("fastloader: fetch panicked: %v", e.Value) }

// ErrFetchContract wraps every key's error when Fetch returns slices whose lengths do not
// match the keys, modifies its keys, or calls runtime.Goexit. A key holding a NaN fails the same
// way, because NaN hashes differently each time and looks like a modified key. No key in that
// batch gets a value.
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

// Config configures a Loader. New fixes it for the Loader's life, and every request shares it. An
// entity that needs its own Wait, Capacity or MaxFetches needs its own Loader.
type Config[K comparable, V any] struct {
	// Fetch resolves unique keys and returns results in key order.
	// ctx derives from the Begin ctx. The Loader cancels it when Fetch returns, or earlier once
	// every caller waiting on the batch has left. Pass it to the query, and the query stops when
	// nobody wants its rows. Work that must outlive Fetch needs context.WithoutCancel(ctx).
	// len(vals) must equal len(keys), unless every key has an error. A key with no value keeps
	// its slot with a zero value and its own error.
	// errs may be nil, one error for the whole batch, or one per key.
	// A database query whose row order does not follow keys belongs in NewMapped.
	// Fetch must not modify keys, because vals follow their order; a Fetch that does fails its
	// batch with ErrFetchContract. It must return fresh vals and errs slices, because the Loader
	// keeps them without copying.
	Fetch func(ctx context.Context, keys []K) ([]V, []error)
	// Wait is the coalescing window before an open batch seals (default 1ms).
	// Wait < 0 disables coalescing and dispatches each Load at once.
	Wait time.Duration
	// Capacity is the most keys per batch before it seals (default 64, max 65536), and the most
	// keys one Fetch call sees. Past its 8 inline slots, a batch allocates slots in doubling
	// chunks as keys claim them. Its memory follows the keys it holds, not Capacity.
	Capacity int
	// MaxFetches caps the Fetch calls running at once across every request of the Loader
	// (default 0, no cap). A batch past the cap waits for a running Fetch to return, and a batch
	// whose callers all leave while it waits never calls Fetch. A Fetch that loads through a
	// Handle of its own Loader can deadlock once such Fetch calls hold every place.
	MaxFetches int
}

// Loader holds the configuration every request shares. It is safe for concurrent use, never
// written after New, and each request works through a Handle from Begin.
type Loader[K comparable, V any] struct {
	fetch    func(ctx context.Context, keys []K) ([]V, []error)
	wait     time.Duration
	capacity uint64
	seed     maphash.Seed
	// fetchSlots holds one value per running Fetch call, nil when MaxFetches is 0.
	fetchSlots chan struct{}
}

// New creates a Loader backed by cfg.Fetch. It panics if cfg.Fetch is nil, cfg.Capacity is
// outside 0..65536, or cfg.MaxFetches is negative.
func New[K comparable, V any](cfg Config[K, V]) *Loader[K, V] {
	if cfg.Fetch == nil {
		panic("fastloader: Config.Fetch is nil")
	}
	return newLoader(cfg)
}

// NewMapped creates a Loader backed by a map-returning fetch. A non-nil err applies
// to every key. A key in keyErrs gets that error. Any other key missing from vals
// gets ErrNotFound. It panics if cfg.Fetch is set, fetch is nil, cfg.Capacity is outside
// 0..65536, or cfg.MaxFetches is negative.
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
		panic(fmt.Sprintf("fastloader: Capacity %d is outside 0..%d", capacity, capacityLimit))
	}
	var fetchSlots chan struct{}
	switch {
	case cfg.MaxFetches < 0:
		panic(fmt.Sprintf("fastloader: MaxFetches %d is negative", cfg.MaxFetches))
	case cfg.MaxFetches > 0:
		fetchSlots = make(chan struct{}, cfg.MaxFetches)
	}
	return &Loader[K, V]{
		fetch:      cfg.Fetch,
		wait:       wait,
		capacity:   uint64(capacity),
		seed:       maphash.MakeSeed(),
		fetchSlots: fetchSlots,
	}
}

// Begin starts a request. Every Fetch for it runs under a ctx derived from requestCtx. Once
// requestCtx ends, a Load of a key the request does not have yet fails with requestCtx's error,
// and keys it already holds keep their values. Each Begin deduplicates on its own. Call it once
// per request and pass the Handle down, usually in a context value.
func (l *Loader[K, V]) Begin(requestCtx context.Context) Handle[K, V] {
	return Handle[K, V]{req: &requestState[K, V]{l: l, ctx: requestCtx}}
}

// requestState holds everything one request writes. Another request never touches it.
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
