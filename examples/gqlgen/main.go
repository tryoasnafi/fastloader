// Command gqlgen serves a GraphQL API whose resolvers load through per-request fastloader
// Handles, so a query for users, their posts and each post's author costs one posts Fetch.
//
//	go run ./gqlgen
//	open http://localhost:8080 for the playground
package main

//go:generate go tool gqlgen generate

import (
	"flag"
	"log"
	"net/http"

	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/tryoasnafi/fastloader/examples/gqlgen/graph"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	flag.Parse()
	mux := http.NewServeMux()
	mux.Handle("/", playground.Handler("fastloader", "/query"))
	mux.Handle("/query", graph.NewHandler(graph.NewStore()))
	log.Printf("listening on %s, open http://localhost%s", *addr, *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}
