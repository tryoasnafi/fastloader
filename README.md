# fastloader

[![Go Reference](https://pkg.go.dev/badge/github.com/tryoasnafi/fastloader.svg)](https://pkg.go.dev/github.com/tryoasnafi/fastloader)

fastloader batches and deduplicates the key lookups of one request in Go. It fixes N+1 queries in GraphQL resolvers, REST fan-out and permission checks: Loads that arrive within `Config.Wait` of a batch's first Load, 1 ms by default, share one call to your Fetch function, and Fetch sees each key once per request.

Three things set it apart from other Go dataloaders.

- **Each caller's context is its own.** A Load whose context ends returns at once, and the batch carries on for the callers still waiting. One caller leaving never cancels the Fetch. The Loader cancels it once all of them have left, and a later Load fetches those keys again. graph-gophers/dataloader and dataloadgen hand Fetch the context of the batch's first Load, so that one caller's cancellation can fail the whole batch, and a caller whose own context ends keeps waiting.
- **Its guarantees are checked.** Each guarantee below names the test, Lean proof or model-checked TLA+ property that fails when the code breaks it, and a trace replay runs the model's behaviours through the Go code.
- **A cached Load is free.** It takes no lock and allocates nothing. Batches and the deduplicating trie use atomic operations only.

You create one Loader per entity and share it across all requests. Each request calls `Begin` with its context and loads through the Handle that `Begin` returns.

## Installation

```bash
go get github.com/tryoasnafi/fastloader
```

fastloader requires Go 1.25 and depends only on the standard library.

## Motivation

gqlgen resolves each element of a list on its own goroutine. A resolver that runs one query per element runs 21 queries for a page of 20 posts:

```go
func (r *postResolver) Author(ctx context.Context, p *Post) (*User, error) {
	return r.db.UserByID(ctx, p.AuthorID) // SELECT ... WHERE id = $1, once per post
}
```

When the resolver loads through the request's Handle instead, the 20 Loads arrive within 1 ms of one another and join a single batch, and Fetch receives each author once. The page then requires 2 queries:

```go
// UsersByIDs runs SELECT ... WHERE id = ANY($1) and returns the rows by id.
var users = fastloader.NewMapped(fastloader.Config[int, *User]{}, db.UsersByIDs)

func (r *postResolver) Author(ctx context.Context, p *Post) (*User, error) {
	return loadersFrom(ctx).users.Load(ctx, p.AuthorID)
}
```

`loadersFrom` returns the request's Handles, which a middleware stored from `users.Begin(r.Context())`, as shown under [Usage](#usage). The package `Example` runs this scenario with 20 posts by 5 authors and prints its single Fetch call, and the test in [examples/http](examples/http) asserts the same count.

## Guarantees

Each guarantee names the test, proof or model-checked property that fails if the code breaks it.

| Guarantee | Verified by |
|---|---|
| A Load returns its context's error as soon as that context ends, and the batch carries on for the callers still waiting. When the last of them leaves, the Loader cancels the batch's Fetch, or skips it if it has not started, and the next Load of those keys fetches them again. No caller receives the error of a Fetch that others left. | `TestAbandon`, `TestForcedInterleavings`, and `ResultIsOwnKey`, `AbandonedIsUnwaited`, `UnwaitedIsAbandoned` and `RunningAbandonedIsCancelled` in [spec/tla/loader](spec/tla/loader) |
| Fetch runs under a context derived from the request's. Once the request's context ends, a Load of a key the request does not yet hold fails with its error. | `TestBegin` |
| Loads within the Wait window share one Fetch call. A batch that reaches `Capacity` keys dispatches without waiting for its timer. | `TestBatching` |
| Within a request, Fetch receives each key at most once, and once more after each `Invalidate` of that key or after every caller waiting on its batch left. No single Fetch call receives a key twice. | `TestTrie`, `TestForcedInterleavings`, and `FetchedOnce` and `OncePerCall` in [spec/tla/loader](spec/tla/loader) |
| A Load that starts after `Invalidate` returns receives a value fetched after the Invalidate began, or the value of a later Prime. | `TestInvalidate`, and `FreshAfterInvalidate` in [spec/tla/loader](spec/tla/loader) |
| A Fetch that returns the wrong number of results, sorts or overwrites its keys, or calls `runtime.Goexit` fails the entire batch with `ErrFetchContract`. No key receives another key's value. | `TestFetchResults`, and a Lean proof over every combination of result lengths |
| A Fetch that panics fails its batch with `*PanicError`. The error message holds only the panic value. A handler that returns `err.Error()` to a client exposes no stack trace. | `TestFetchResults` |
| Requests never share cached values. One Loader serves all requests, and each `Begin` creates its own trie and batches. | `TestBegin` |
| No more than `MaxFetches` Fetch calls run at once. A batch whose callers all leave while it waits for a place never calls Fetch. | `TestMaxFetches` |
| A Load of a key whose batch has completed takes no lock and allocates nothing. The library has no mutex. Batches and the deduplicating trie use atomic operations only, as [DESIGN.md](DESIGN.md) describes. | `TestAllocationBudget` |
| Keys may be of any comparable type, including structs such as `{User, Relation, Object}`. | [examples/authz](examples/authz) |

## Usage

Create each Loader once, at startup. A middleware begins a Handle of each for every request and stores them together in one struct, under one context key, so a resolver reaches any of them with one lookup:

```go
// UsersByIDs runs SELECT ... WHERE id = ANY($1) and returns the rows by id.
var users = fastloader.NewMapped(fastloader.Config[int, *User]{}, db.UsersByIDs)

// PostsByAuthors returns one slice of posts per author id, in the order of ids.
var postsByAuthor = fastloader.New(fastloader.Config[int, []Post]{Fetch: db.PostsByAuthors})

// loaders holds one request's Handles.
type loaders struct {
	users         fastloader.Handle[int, *User]
	postsByAuthor fastloader.Handle[int, []Post]
}

type loadersKey struct{}

func withLoaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		l := loaders{users: users.Begin(ctx), postsByAuthor: postsByAuthor.Begin(ctx)}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, loadersKey{}, l)))
	})
}

func loadersFrom(ctx context.Context) loaders {
	l, _ := ctx.Value(loadersKey{}).(loaders)
	return l
}

func (r *userResolver) Posts(ctx context.Context, u *User) ([]Post, error) {
	return loadersFrom(ctx).postsByAuthor.Load(ctx, u.ID)
}
```

`Begin` starts a request, and every Fetch issued for it runs under a context derived from the request's. After that context ends, a Load of a key the request does not yet hold fails with the context's error, while keys already loaded or primed retain their values. Pass each resolver's own context to Load: if it ends first, that Load returns its error and the other callers carry on. A handler reached without the middleware gets zero Handles, whose Loads return `ErrZeroHandle`. [examples/gqlgen](examples/gqlgen) wires the same struct into a gqlgen server.

A Load blocks until its batch's Fetch returns, and a batch remains open for up to `Wait` to collect further keys. Loads that one goroutine makes one after another never share a batch. Twenty Loads in a loop produce twenty Fetch calls, each delayed by up to 1 ms. Load a list with `LoadAll`, or with one goroutine per element, as gqlgen does for list fields:

```go
authors, errs := loadersFrom(ctx).users.LoadAll(ctx, authorIDs)
```

### API

| Function or method | Behaviour |
|---|---|
| `New(cfg)` | Constructs a Loader over a positional Fetch, which returns one value per key in key order. |
| `NewMapped(cfg, fetch)` | Constructs a Loader over a Fetch that returns a map from key to value, for queries whose row order does not follow the keys. A key absent from the map receives `ErrNotFound`. |
| `Loader.Begin(ctx)` | Starts a request and returns its Handle. Deduplication is per Handle. Call `Begin` once per request. |
| `Handle.Load(ctx, key)` | Resolves one key. If `ctx` ends first, returns `ctx.Err()`; the batch's Fetch stops only once every caller waiting on it has left. |
| `Handle.LoadAll(ctx, keys)` | Claims a slot for every key the request does not yet hold before it waits on any, so the keys join the open batch and, beyond Capacity, the batches that follow it. |
| `Handle.Prime(key, val)` | Stores a value the request already holds, such as a row from a list query, and a later Load of the key runs no Fetch. A key the request already holds keeps its existing result. A Prime of a key whose Fetch is still running is dropped. If every caller of that Fetch then leaves, the next Load fetches the key again. |
| `Handle.Invalidate(key)` | Causes the next Load of the key to fetch it again, after the request writes the key's row or to retry a key whose Load failed. Loads already waiting keep their result. |

## Fetch contract: New and NewMapped

Both constructors issue one Fetch call per batch. They differ in how Fetch reports its results.

`New` expects a positional Fetch. It returns one value per key, and `vals[i]` belongs to `keys[i]`. A key with no row retains its position, with `vals[i]` left as the zero value and `errs[i]` set, and only that key fails. A Fetch that returns only the rows it found returns fewer values than keys. The Loader cannot determine which key is missing, and every key after the gap would receive its neighbour's row, so it fails the entire batch with `ErrFetchContract`. The Loader cannot detect a result of the correct length in the wrong order. `New` fits backends that answer each key in order, such as a batch RPC or a cache `MGET` that returns nil for a miss:

```go
func fetchCached(ctx context.Context, ids []int) ([]User, []error) {
	hits, err := cache.MGet(ctx, ids) // one entry per id, nil for a miss
	if err != nil {
		return nil, []error{err} // one error for the whole batch
	}
	users, errs := make([]User, len(ids)), make([]error, len(ids))
	for i, u := range hits {
		if u == nil {
			errs[i] = errNoUser // this id fails, the rest load
			continue
		}
		users[i] = *u
	}
	return users, errs
}
```

`NewMapped` expects a Fetch that returns a map from key to value. A key absent from the map receives `ErrNotFound`, and the remaining keys load normally. It is the appropriate constructor for SQL, because `WHERE id IN (...)` and `= ANY($1)` return rows in arbitrary order and omit ids that have no row. [examples/sql](examples/sql) demonstrates an `IN (...)` query, a missing id and a has-many loader.

## Writes and retries

A Handle retains each key's first result, whether a value or an error, until the request ends. It does not see the request's own writes. After a write, call `Invalidate` on the key, and the next Load fetches the updated row:

```go
if err := db.RenameUser(ctx, id, name); err != nil {
	return err
}
h.Invalidate(id)
u, err := h.Load(ctx, id) // fetches the renamed row
```

If the write returns the updated row, `Invalidate` followed by `Prime` stores it without a Fetch. If a Load of the key runs between the two calls, that Load fetches the updated row and Prime leaves its result in place. The same two calls retry a failed key:

```go
u, err := h.Load(ctx, id)
if errors.Is(err, errTimeout) {
	h.Invalidate(id)
	u, err = h.Load(ctx, id) // fetches again instead of returning the cached error
}
```

`Invalidate` corresponds to `Clear` in other dataloader implementations, except that the previous result remains in memory until the request ends. If the key's batch is still collecting keys, Invalidate dispatches it immediately, and the next Load fetches the key in a new batch.

## Configuration

| Field | Default | Description |
|---|---|---|
| `Fetch` | required | Resolves a batch of unique keys. Its context derives from the request's and ends when Fetch returns, or earlier once every caller waiting on the batch has left. Work that must outlive the call, such as a cache write in the background, needs `context.WithoutCancel(ctx)`. `errs` may be nil, a single error for the whole batch, or one error per key. Fetch must not modify `keys` and must return newly allocated slices. A Fetch that modifies `keys` fails its batch with `ErrFetchContract`. |
| `Wait` | 1 ms | The time a batch remains open after its first Load. A negative value dispatches every Load immediately. |
| `Capacity` | 64 | The maximum number of keys per batch, which is also the most one Fetch call receives, up to 65,536. Set it below the backend's per-call limit. A batch allocates slots only as keys claim them, so a large Capacity adds little cost to a batch that remains small. |
| `MaxFetches` | 0, no cap | The maximum number of Fetch calls running at once, across all requests that share the Loader. A batch beyond the cap waits for a running Fetch to return, and a batch whose callers all leave while it waits never calls Fetch. |

`New` and `NewMapped` fix Wait, Capacity and MaxFetches for the lifetime of the Loader, and all requests share them. An entity that needs other settings needs its own Loader.

### Concurrent Fetch calls

Capacity limits the number of keys in one Fetch call, not the number of Fetch calls in flight. Set it as high as the query permits. An `IN (...)` list binds one parameter per key, whereas Postgres's `= ANY($1)` binds the entire list as a single array.

`MaxFetches` limits the Fetch calls in flight, across every request that shares the Loader. A `database/sql` pool configured with `SetMaxOpenConns` already queues queries beyond its limit, and drops a queued query whose context ends. For a backend without such a limit, such as an HTTP API that serves 8 calls at once, set MaxFetches:

```go
var profiles = fastloader.NewMapped(fastloader.Config[int, Profile]{MaxFetches: 8}, api.Profiles)
```

A batch that waits for a place keeps its callers' cancellation: when all of them leave, it drops out of line without calling Fetch. A Fetch that loads through a Handle of its own Loader can deadlock once such Fetch calls hold every place.

## Tracing and metrics

The Loader has no hooks of its own. Wrap Fetch instead, and every Loader built on the wrapper reports the same way. Fetch's context derives from the one passed to `Begin`, so a span started there nests under the request's span:

```go
var (
	tracer       = otel.Tracer("fastloader")
	fetchKeys, _ = otel.Meter("fastloader").Int64Histogram("fastloader.fetch.keys")
)

// traced wraps a Fetch in a span and records how many keys each call got.
func traced[K comparable, V any](name string, fetch func(context.Context, []K) ([]V, []error)) func(context.Context, []K) ([]V, []error) {
	return func(ctx context.Context, keys []K) ([]V, []error) {
		ctx, span := tracer.Start(ctx, "fetch "+name)
		defer span.End()
		fetchKeys.Record(ctx, int64(len(keys)), metric.WithAttributes(attribute.String("loader", name)))
		return fetch(ctx, keys)
	}
}

var users = fastloader.New(fastloader.Config[int, User]{Fetch: traced("users", fetchUsers)})
```

A `NewMapped` fetch takes the same kind of wrapper, with its map results in the signature.

## Errors

| Error | Condition |
|---|---|
| `ErrZeroHandle` | The Handle is the zero value, typically because the middleware that calls `Begin` did not run for the request. |
| `ErrNotFound` | A `NewMapped` Fetch succeeded but did not return the key. A positional Fetch never produces this error. |
| `*PanicError` | Fetch panicked. The message contains the panic value, and `Stack` contains the stack trace for logging. Every key in the batch receives this error. |
| `ErrFetchContract` | Fetch returned slices whose lengths do not match the keys, for example a positional Fetch that omitted a missing row, modified its keys, or called `runtime.Goexit`, as `t.FailNow` does in a test's fake Fetch. A key that holds a floating-point NaN fails the same way, because NaN hashes differently each time and the Loader cannot tell it from a modified key. Every key in the batch receives this error, and none receives a value. |

## Limitations

The package documentation lists the same limitations.

1. **Shared values.** Every caller of a key within a request receives the same value. A caller that modifies a pointer, map or slice obtained from a Load modifies it for every other caller. Treat such values as read-only, or copy them before modifying them.
2. **Retained results.** A Handle retains a key's first result, value or error, for the remainder of the request, and later Loads of the key return it without a Fetch. To fetch the key again after a write, or to retry a failure, call `Invalidate`, as described in [Writes and retries](#writes-and-retries).
3. **Memory retained until the request ends.** A Handle retains every key it has loaded, with its value, until the request ends, and `Invalidate` releases nothing. Each key's leaf, 24 bytes plus the key, resides in its batch, so the request also retains every batch it created, each with its cache-line padding and 8 inline slots whether it holds 1 key or 64. The trie allocates a 256-byte node the first time a key lands on a cell occupied by another key, and `BenchmarkTrie` reports these bytes as `trie-B/key`. A job that traverses an entire table should call `Begin` for each chunk of keys, so that each chunk can be reclaimed.
4. **Concurrent Fetch calls are unbounded by default.** A LoadAll of 10,000 keys at Capacity 64 can run up to 157 Fetch calls concurrently, one per batch. Set `MaxFetches` to bound them, as [Concurrent Fetch calls](#concurrent-fetch-calls) describes.
5. **Batching latency.** A key the request does not yet hold waits up to `Wait` before its Fetch starts, and consecutive Loads from one goroutine never share a batch. Load lists with `LoadAll`. A Loader that only deduplicates can set a negative Wait.
6. **Deadlines shorter than Fetch.** When every caller of a batch leaves, the Loader cancels its Fetch and keeps no result. A retry loop whose per-attempt timeout ends before Fetch returns therefore fetches again on every attempt and never gets a value. Give each attempt more time than Fetch takes, or retry under one context.
7. **NaN in keys.** A key that is or holds a floating-point NaN fails its whole batch with `ErrFetchContract`.

The cache lasts one request. Cache values that must outlive a request inside Fetch, and write them under `context.WithoutCancel(ctx)`, because Fetch's context ends when Fetch returns.

## Allocation budget

`TestAllocationBudget` asserts the following counts:

| Operation | Allocations |
|---|---|
| A Load of a key whose batch has completed | 0 |
| `LoadAll` of keys whose batches have completed | 2, plus 1 if any key failed |
| `Prime` | 1 |
| `Invalidate` of a key the request holds | 1, for the marker |
| `Invalidate` of a key the request does not hold or has already invalidated | 0 |
| `Begin`, for the request state, which contains the trie's root | 1 |
| The request's first batch, with the spare batch behind it and its timer | 6 |
| Each later batch, with the spare that replaces it and its timer | 4 |
| The first 8 keys of a batch | 0, as their slots are inline in the batch |
| Each chunk of slots beyond the first 8, holding 8, 16, 32 and so on | 2 |
| A Fetch call: the keys it receives, and its context with the function that cancels it | 3 |
| The request's first Fetch call, when the request's context can be cancelled, as an HTTP request's can | 3 more, for the map in which the context package records that context's children |
| A Fetch call that waits for a place under `MaxFetches` | 1 more, the channel its context's `Done` returns |
| A new key that lands in an empty trie cell | 0 |
| A new key that lands on a cell held by another key, with no node below it yet | 1, a 256-byte node |

A Load that loses the race to publish a key to another Load or Prime of the same key, or that an Invalidate of the key overtakes, also allocates its batch's dead-slot bitmap, once per batch. That batch's execute then allocates once more, to map each live slot to its result.

## Verification

CI runs every check below on each push to main and each pull request. The model checks cover the design at small sizes, and the trace replay ties that design to the Go implementation.

- [spec/tla/batch](spec/tla/batch) model checks the packed batch word with TLC, the TLA+ model checker. It covers claim, commit, timer seal, capacity seal and rollover with up to 4 claimers.
- [spec/tla/loader](spec/tla/loader) model checks one request with up to 4 callers and 3 keys. It covers the trie, batches, LoadAll, Prime, Invalidate, and callers that leave when their context ends.
- `TestReplayTraces` runs 264 behaviours exported from `Loader.tla` through the Go code, one spec step at a time, and compares the Loader with the spec state after every step.
- [spec/lean](spec/lean) proves the batch word packing and Fetch result normalization in Lean 4.

The checks run locally as follows:

```bash
go test -race ./...
scripts/loader_traces.sh                                    # needs Java and tla2tools.jar, see the script
go test -tags fastloader_testhook -run TestReplayTraces .
scripts/tlc_check.sh spec/tla/loader/Loader.tla             # model checks every config beside the spec
cd spec/lean && lake build
```

Normal builds compile the test hooks out. `TestHooks` builds a module that imports fastloader and fails if any hook call remains.

## Examples

[examples/](examples) is a separate module that contains a program and a test for each of the following:

| Example | Demonstrates |
|---|---|
| [http](examples/http) | One shared Loader and a Handle per request in a `net/http` server |
| [sql](examples/sql) | `NewMapped` over `database/sql`, with an `IN (...)` query, missing rows and a has-many loader |
| [authz](examples/authz) | Permission checks batched into one OpenFGA or SpiceDB style call, with struct keys |
| [gqlgen](examples/gqlgen) | gqlgen resolvers without N+1 queries, using `Prime` from a list query |

## Benchmarks

[benchmarks/](benchmarks) is a separate module. It compares fastloader with graph-gophers/dataloader and dataloadgen on a cached Load, a full batch, and the N+1 fan-out described under [Motivation](#motivation).

## License

Apache-2.0. See [LICENSE](LICENSE).
