# fastloader

[![Go Reference](https://pkg.go.dev/badge/github.com/tryoasnafi/fastloader.svg)](https://pkg.go.dev/github.com/tryoasnafi/fastloader)

fastloader is a dataloader for Go. It batches and dedups the key lookups of one request to solve the N+1 query problem in GraphQL resolvers, REST fan-out and permission checks. Loads that arrive within `Config.Wait` of a batch's first Load, 1 ms by default, join that batch and share one call to your Fetch function.

Create each Loader once and share it. Each request calls `Begin` with its context and loads through the Handle it returns.

```bash
go get github.com/tryoasnafi/fastloader
```

fastloader needs Go 1.25 and has no dependencies outside the standard library.

## N+1 queries, before and after

gqlgen resolves each post of a list on its own goroutine. A resolver that queries per post makes a page of 20 posts cost 21 queries:

```go
func (r *postResolver) Author(ctx context.Context, p *Post) (*User, error) {
	return r.db.UserByID(ctx, p.AuthorID) // SELECT ... WHERE id = $1, once per post
}
```

With fastloader the resolver loads through the request's Handle. The 20 Loads land within 1 ms of each other, so they join one batch, and Fetch gets each author once. The page costs 2 queries:

```go
// UsersByIDs runs SELECT ... WHERE id = ANY($1) and returns the rows by id.
var users = fastloader.NewMapped(fastloader.Config[int, *User]{}, db.UsersByIDs)

func (r *postResolver) Author(ctx context.Context, p *Post) (*User, error) {
	return usersFrom(ctx).Load(ctx, p.AuthorID)
}
```

`usersFrom` returns the Handle a middleware stored from `users.Begin(r.Context())`, as [Usage](#usage) shows. The package `Example` runs this with 20 posts by 5 authors and prints its one Fetch, and the test in [examples/http](examples/http) pins it.

## What it promises

Each line names the test that fails when the promise breaks.

- Loads inside the Wait window share one Fetch call, and a batch that reaches `Capacity` keys dispatches without waiting for the timer (`TestBatching`).
- Fetch sees a key once per request, however many distinct keys the request loads (`TestTrie`, and `FetchedOnce` in [spec/tla/loader](spec/tla/loader)).
- A Fetch that returns the wrong number of results, or sorts or overwrites the keys it was given, fails the whole batch with `ErrFetchContract` instead of handing out shifted values (`TestFetchResults`, and a Lean proof over every combination of result lengths). The Loader cannot catch a full-length result in the wrong order, so a SQL `IN (...)` query belongs in `NewMapped`.
- A Fetch that panics fails its batch with a `*PanicError`. The message holds only the panic value, so a handler that shows `err.Error()` to clients leaks no stack trace (`TestFetchResults`).
- Requests never share a cached value. One Loader serves every request, and each `Begin` gets its own trie and batches (`TestBegin`).
- Fetch runs under the request's context, and the Loader skips it once that context ends. A caller's own ctx bounds only its own wait (`TestBegin`, `TestBatching`).
- A Load of a key whose batch is done takes no lock and makes 0 allocations (`TestAllocationBudget`). The library has no mutex. Batches and the trie that dedups keys run on atomic operations, as [DESIGN.md](DESIGN.md) explains.
- Keys can be any comparable type, including structs such as `{User, Relation, Object}`, which [examples/authz](examples/authz) loads.

## Usage

```go
type User struct {
	ID   int
	Name string
}

// fetchUsers runs once per batch and returns one result per id, in the order of ids.
// A query whose rows come back in another order belongs in fastloader.NewMapped.
func fetchUsers(ctx context.Context, ids []int) ([]User, []error) {
	users := make([]User, len(ids))
	for i, id := range ids {
		users[i] = User{ID: id, Name: fmt.Sprint("user ", id)}
	}
	return users, nil
}

var userLoader = fastloader.New(fastloader.Config[int, User]{Fetch: fetchUsers})

type usersKey struct{}

func withUsers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := userLoader.Begin(r.Context())
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), usersKey{}, h)))
	})
}

func authorName(ctx context.Context, authorID int) (string, error) {
	h, _ := ctx.Value(usersKey{}).(fastloader.Handle[int, User])
	u, err := h.Load(ctx, authorID)
	return u.Name, err
}
```

`Begin` starts a request. Every Fetch for it runs under the request's context. Once that context ends, a Load of a key the request does not have yet fails with the context's error, and keys it already loaded or primed keep their values. A handler mounted without the middleware gets the zero Handle, whose Loads return `ErrZeroHandle`.

A Load blocks until its batch's Fetch returns, and a batch waits up to `Wait` for more keys before it runs. So Loads one goroutine makes in a row never share a batch. Twenty Loads in a `for` loop make twenty Fetch calls and wait about 1 ms each. Load a list with `LoadAll`, or from one goroutine per element, as gqlgen does for list fields:

```go
authors, errs := h.LoadAll(ctx, authorIDs)
```

| Method | Does |
|---|---|
| `Loader.Begin(ctx)` | Starts a request and returns its Handle. Each Handle dedups on its own, so call it once per request. |
| `Handle.Load(ctx, key)` | Resolves one key. `ctx` bounds only this caller's wait, and Fetch runs under the request's context. |
| `Handle.LoadAll(ctx, keys)` | Claims a slot for every key the request does not have yet before it waits on any, so they join the open batch and, past Capacity, the batches after it. |
| `Handle.Prime(key, val)` | Stores a value the request already has, such as a row from a list query, so a later Load fetches nothing. |
| `New(cfg)` | Builds a Loader over a positional Fetch. |
| `NewMapped(cfg, fetch)` | Builds a Loader over a Fetch that returns a map, for queries whose row order does not follow the keys. A missing key gets `ErrNotFound`. |

## Examples

[examples/](examples) is a separate module with a program and a test for each of these:

| Example | Shows |
|---|---|
| [http](examples/http) | One shared Loader and a Handle per request in a `net/http` server |
| [sql](examples/sql) | `NewMapped` over `database/sql`: an `IN (...)` query, missing rows, and a has-many loader |
| [authz](examples/authz) | Permission checks batched into one OpenFGA or SpiceDB style call, with struct keys |
| [gqlgen](examples/gqlgen) | gqlgen resolvers without N+1 queries, using `Prime` from a list query |

## Benchmarks

[benchmarks/](benchmarks) is another separate module. It compares fastloader with graph-gophers/dataloader and dataloadgen on a cached Load, a full batch, and the N+1 fan-out above.

## Configuration

| Field | Default | Meaning |
|---|---|---|
| `Fetch` | required | Resolves unique keys. `errs` may be nil, one error for the whole batch, or one per key. It must not modify `keys`, and must return fresh slices. A Fetch that modifies `keys` fails its batch with `ErrFetchContract`. |
| `Wait` | 1 ms | How long a batch stays open after its first Load. A negative Wait dispatches every Load at once. |
| `Capacity` | 64 | The most keys per batch, up to 65,536, so the most keys one Fetch call sees. Set it below your backend's limit per call. A batch allocates slots only as keys claim them, so a high Capacity costs little in a batch that stays small. |

## Errors

| Error | When |
|---|---|
| `ErrZeroHandle` | The Handle is the zero value, usually because the middleware that calls `Begin` never ran for the request. |
| `ErrNotFound` | A `NewMapped` Fetch succeeded and did not return the key. A positional Fetch never produces it. |
| `*PanicError` | Fetch panicked. The message holds the panic value, and `Stack` holds the stack trace for your logs. Every key of that batch gets it. |
| `ErrFetchContract` | Fetch returned slices whose lengths do not match the keys, or modified its keys. Every key of that batch gets it, and none gets a value. |

## Limits

The package documentation states these too.

- Fetch results are positional. A full-length `vals` slice in the wrong order passes, so a query whose row order does not follow keys belongs in `NewMapped`.
- Every caller of a key shares one value. Treat pointers, maps and slices from a Load as read-only.
- A Handle caches a key's error like its value. A later Load of that key gets the same error without a second Fetch, and a Handle cannot forget a key. A handler that writes a row and then reads it back should read through a new Handle from `Begin`.
- A Handle keeps every key it loaded, and the key's value, until the request ends. There is no key limit, so a request that loads a million keys holds them all. Each key's leaf, 24 bytes plus the key, sits in its batch, so the request also keeps every batch it made, each with its cache-line pads and 8 inline slots whether it holds 1 key or 64. The trie allocates a 256-byte node the first time a key lands on a cell another key holds. `BenchmarkTrie` reports the node bytes per key as `trie-B/key`.

Caching lasts one request. For values that should outlive it, cache inside Fetch.

## Allocations

`TestAllocationBudget` pins these counts:

| Operation | Allocations |
|---|---|
| A Load of a key whose batch is done | 0 |
| `LoadAll` of keys whose batches are done | 2, plus 1 when a key failed |
| `Prime` | 1 |
| `Begin`, for the request state with the trie's root inside it | 1 |
| A request's first batch, with the spare behind it and its timer | 6 |
| Each later batch, with the spare that replaces it and its timer | 4 |
| A batch's first 8 keys | 0, their slots sit inside the batch |
| Each chunk of slots past the first 8, holding 8, 16, 32 and so on | 2 |
| A batch's execute, for the keys it hands Fetch | 1 |
| A new key that lands in an empty trie cell | 0 |
| A new key that lands on a cell another key holds, with no node below it yet | 1, a 256-byte node |

A Load that loses the race to publish a key to another Load or a Prime of the same key also allocates its batch's dead-slot bitmap, once per batch. That batch's execute then allocates 1 more, to map each live slot to its result.

## How it is checked

CI runs all of this on every push to main and every pull request. The model checks cover the design at small sizes, and the trace replay ties that design to the Go code.

- [spec/tla/batch](spec/tla/batch) model checks the packed batch word with TLC, the TLA+ model checker: claim, commit, timer seal, capacity seal and rollover, with up to 4 claimers.
- [spec/tla/loader](spec/tla/loader) model checks one request with up to 3 callers and 3 keys: the trie, batches, LoadAll, Prime and their callers.
- `TestReplayTraces` runs 87 behaviours exported from `Loader.tla` through the Go code one spec step at a time and compares the Loader with the spec state after every step.
- [spec/lean](spec/lean) proves the batch word packing and Fetch result normalization in Lean 4.

```bash
go test -race ./...
scripts/loader_traces.sh                                    # needs Java and tla2tools.jar, see the script
go test -tags fastloader_testhook -run TestReplayTraces .
scripts/tlc_check.sh spec/tla/loader/Loader.tla             # model checks every config beside the spec
cd spec/lean && lake build
```

The test hooks compile away in a normal build. `TestHooks` builds a module that imports fastloader and fails if any hook call survives.

## License

Apache-2.0. See [LICENSE](LICENSE).
