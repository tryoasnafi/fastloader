# Examples

Each example is a program you can run, with a test that pins what it shows. They sit in their own module, so their dependencies never reach the fastloader module. `go.mod` points fastloader at this checkout with a `replace`; in your own module, `go get github.com/tryoasnafi/fastloader` instead.

```bash
cd examples
go test ./...
go run ./http        # then: curl localhost:8080/posts
go run ./sql
go run ./authz       # then: curl -H 'X-User: alice' localhost:8080/documents
go run ./gqlgen      # then open localhost:8080 for the playground
go generate ./gqlgen # after editing gqlgen/graph/schema.graphqls
```

| Example | Question it answers |
|---|---|
| [http](http) | How do I give every request its own Handle in a `net/http` server? |
| [sql](sql) | How do I write Fetch for a SQL query whose rows come in any order, may miss keys, or hold many rows per key? |
| [authz](authz) | How do I batch permission checks into one call to OpenFGA, SpiceDB or your own authorizer? |
| [gqlgen](gqlgen) | How do I use fastloader from gqlgen resolvers without N+1 queries? |

## One Loader, one Handle per request

Create each Loader once, when the server starts, and share it across requests. Per request, call `Begin` with the request's context and put the Handle in the request context for the resolvers. [http/main.go](http/main.go) does this in `withLoaders`.

`Begin` allocates one request state, 704 bytes on amd64 and arm64, and the trie that dedups keys grows with the keys the request loads. Once the request's context ends, a Load of a key the request does not have yet fails with the context's error, and a handler mounted without the middleware gets `ErrZeroHandle`. Every caller of a key shares one value, so treat pointers, maps and slices from a Load as read-only.

## Fetch against SQL

An `IN (...)` query returns rows in whatever order the database picks, so its Fetch belongs in `NewMapped`. NewMapped matches rows to keys through the returned map and gives `ErrNotFound` to a key with no row. A has-many Fetch, such as posts by author, should start every key with an empty slice. Otherwise an author with no posts gets `ErrNotFound` instead of `[]`. [sql/main.go](sql/main.go) does both.

`Config.Capacity` caps the keys in one query (64 by default). Set it below your database's limit on query parameters. A batch allocates slots only as keys claim them, so a high Capacity costs little in a batch that stays small.

## Permission checks

A check such as `{User, Relation, Object}` is a struct key, and any comparable struct works. [authz/main.go](authz/main.go) checks a viewer and an editor relation per document, and each document's two checks go through one `LoadAll`. LoadAll claims both keys before it waits, while two Loads in a row would put the editor checks in a second batch. Capacity is 50 because OpenFGA's BatchCheck takes at most 50 checks by default.

The test pins two properties a permission check needs. fastloader caches decisions for one request only, so revoking a grant takes effect on the next request with no cache to clear. An authorizer error fails the request with 503, because a Fetch that turned errors into "allowed" would show every document.

## gqlgen

`NewHandler` in [gqlgen/graph/loaders.go](gqlgen/graph/loaders.go) creates every Loader once and begins a Handle of each per request. gqlgen runs the resolvers of list elements on their own goroutines, so the `posts` of every user land in one batch. A list query already holds the rows that nested fields load again. `Query.users` primes each user it lists, so `Post.author` finds every author already loaded and fetches nothing. The test pins both: one posts Fetch and no users Fetch for `{ users { name posts { title author { name } } } }`.

The Handles live as long as the HTTP request. A websocket subscription keeps one request open for the socket's whole life, so Handles begun there would hold values across events. This example serves only GET and POST.
