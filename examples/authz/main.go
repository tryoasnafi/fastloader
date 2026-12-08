// Command authz serves GET /documents, the documents the caller may view, each saying whether
// they may edit it. Every permission check of a request reaches the authorizer in one batch.
//
//	go run ./authz
//	curl -H 'X-User: alice' localhost:8080/documents
package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"sync"

	"github.com/tryoasnafi/fastloader"
)

// Check asks whether User has Relation on Object. Any comparable struct works as a key.
type Check struct {
	User     string
	Relation string
	Object   string
}

// batchChecker is an authorizer's batch API, such as OpenFGA's BatchCheck or
// SpiceDB's CheckBulkPermissions. It answers in the order of checks.
type batchChecker interface {
	BatchCheck(ctx context.Context, checks []Check) ([]bool, error)
}

type memoryAuthorizer struct {
	mu      sync.Mutex
	grants  map[Check]bool
	batches [][]Check
}

func newMemoryAuthorizer() *memoryAuthorizer {
	return &memoryAuthorizer{grants: map[Check]bool{
		{"alice", "viewer", "doc:1"}: true,
		{"alice", "viewer", "doc:2"}: true,
		{"alice", "editor", "doc:2"}: true,
		{"alice", "viewer", "doc:3"}: true,
		{"bob", "viewer", "doc:4"}:   true,
	}}
}

func (a *memoryAuthorizer) BatchCheck(_ context.Context, checks []Check) ([]bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.batches = append(a.batches, append([]Check(nil), checks...))
	log.Printf("batch check of %d", len(checks))
	allowed := make([]bool, len(checks))
	for i, c := range checks {
		allowed[i] = a.grants[c]
	}
	return allowed, nil
}

type document struct {
	ID    string
	Title string
}

type documentView struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	CanEdit bool   `json:"canEdit"`
}

type server struct {
	documents []document
	checks    *fastloader.Loader[Check, bool]
}

func newServer(checker batchChecker) *server {
	s := &server{documents: []document{
		{"doc:1", "roadmap"}, {"doc:2", "budget"}, {"doc:3", "minutes"}, {"doc:4", "offsite"},
	}}
	s.checks = fastloader.New(fastloader.Config[Check, bool]{
		Fetch: func(ctx context.Context, checks []Check) ([]bool, []error) {
			allowed, err := checker.BatchCheck(ctx, checks)
			if err != nil {
				return nil, []error{err}
			}
			return allowed, nil
		},
		// OpenFGA takes at most 50 checks per BatchCheck by default.
		Capacity: 50,
	})
	return s
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /documents", s.withChecks(http.HandlerFunc(s.listDocuments)))
	return mux
}

type checksKey struct{}

// withChecks caches decisions for one request only, so a grant revoked between two requests
// is denied on the second without any cache invalidation.
func (s *server) withChecks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := s.checks.Begin(r.Context())
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), checksKey{}, h)))
	})
}

func checksFrom(ctx context.Context) fastloader.Handle[Check, bool] {
	h, _ := ctx.Value(checksKey{}).(fastloader.Handle[Check, bool])
	return h
}

func (s *server) listDocuments(w http.ResponseWriter, r *http.Request) {
	// X-User stands in for the identity your authentication middleware establishes.
	user := r.Header.Get("X-User")
	if user == "" {
		http.Error(w, "missing X-User", http.StatusUnauthorized)
		return
	}
	checks := checksFrom(r.Context())
	allowed := make([][]bool, len(s.documents))
	errs := make([][]error, len(s.documents))
	var wg sync.WaitGroup
	for i, d := range s.documents {
		// LoadAll claims both checks before it waits, so they join the same batch as every
		// other document's.
		wg.Go(func() {
			allowed[i], errs[i] = checks.LoadAll(r.Context(), []Check{
				{user, "viewer", d.ID},
				{user, "editor", d.ID},
			})
		})
	}
	wg.Wait()

	views := []documentView{}
	for i, d := range s.documents {
		// One failed check fails the whole response, so an outage never allows a document.
		if errs[i] != nil {
			http.Error(w, "authorizer unavailable", http.StatusServiceUnavailable)
			return
		}
		if allowed[i][0] {
			views = append(views, documentView{ID: d.ID, Title: d.Title, CanEdit: allowed[i][1]})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(views); err != nil {
		log.Print(err)
	}
}

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	flag.Parse()
	log.Printf("listening on %s, try: curl -H 'X-User: alice' localhost%s/documents", *addr, *addr)
	log.Fatal(http.ListenAndServe(*addr, newServer(newMemoryAuthorizer()).routes()))
}
