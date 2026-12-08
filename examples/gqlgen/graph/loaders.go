package graph

import (
	"context"
	"net/http"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/tryoasnafi/fastloader"
)

type handles struct {
	users         fastloader.Handle[int, User]
	postsByAuthor fastloader.Handle[int, []Post]
}

type handlesKey struct{}

// NewHandler serves GraphQL over GET and POST. Its Loaders serve every request, and each request
// begins its own Handle of each.
func NewHandler(store *Store) http.Handler {
	srv := handler.New(NewExecutableSchema(Config{Resolvers: &Resolver{store: store}}))
	srv.AddTransport(transport.GET{})
	srv.AddTransport(transport.POST{})
	srv.Use(extension.Introspection{})

	users := fastloader.New(fastloader.Config[int, User]{Fetch: store.fetchUsers})
	postsByAuthor := fastloader.New(fastloader.Config[int, []Post]{Fetch: store.fetchPostsByAuthor})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := handles{users: users.Begin(r.Context()), postsByAuthor: postsByAuthor.Begin(r.Context())}
		srv.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), handlesKey{}, h)))
	})
}

func handlesFrom(ctx context.Context) handles {
	h, _ := ctx.Value(handlesKey{}).(handles)
	return h
}
