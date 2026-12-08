// Command http serves GET /posts, a list of posts with their authors. Each post loads its
// author through the request's fastloader Handle, so the whole list costs one users Fetch.
//
//	go run ./http
//	curl localhost:8080/posts
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"sync"

	"github.com/tryoasnafi/fastloader"
)

type User struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Post struct {
	ID       int
	AuthorID int
	Title    string
}

type postView struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Author User   `json:"author"`
}

type store struct {
	users map[int]User
	posts []Post

	mu            sync.Mutex
	userIDBatches [][]int
}

func newStore() *store {
	s := &store{users: map[int]User{}}
	for id := 1; id <= 5; id++ {
		s.users[id] = User{ID: id, Name: "user " + string(rune('A'+id-1))}
	}
	for id := 1; id <= 20; id++ {
		s.posts = append(s.posts, Post{ID: id, AuthorID: id%5 + 1, Title: "post " + string(rune('a'+id-1))})
	}
	return s
}

// usersByID is the Loader's Fetch. fastloader calls it once per batch and reads the
// results in key order.
func (s *store) usersByID(_ context.Context, ids []int) ([]User, []error) {
	s.mu.Lock()
	s.userIDBatches = append(s.userIDBatches, append([]int(nil), ids...))
	s.mu.Unlock()
	log.Printf("fetch users %v", ids)

	users := make([]User, len(ids))
	var errs []error
	for i, id := range ids {
		u, ok := s.users[id]
		if !ok {
			if errs == nil {
				errs = make([]error, len(ids))
			}
			errs[i] = fastloader.ErrNotFound
			continue
		}
		users[i] = u
	}
	return users, errs
}

type server struct {
	db *store
	// One Loader serves every request. Begin gives each request its own trie and batches.
	users *fastloader.Loader[int, User]
}

func newServer(db *store) *server {
	return &server{db: db, users: fastloader.New(fastloader.Config[int, User]{Fetch: db.usersByID})}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /posts", s.withLoaders(http.HandlerFunc(s.listPosts)))
	return mux
}

type usersKey struct{}

func (s *server) withLoaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := s.users.Begin(r.Context())
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), usersKey{}, h)))
	})
}

// usersFrom returns the request's Handle. Outside withLoaders it is the zero Handle,
// whose Loads return ErrZeroHandle.
func usersFrom(ctx context.Context) fastloader.Handle[int, User] {
	h, _ := ctx.Value(usersKey{}).(fastloader.Handle[int, User])
	return h
}

func (s *server) listPosts(w http.ResponseWriter, r *http.Request) {
	users := usersFrom(r.Context())
	views := make([]postView, len(s.db.posts))
	errs := make([]error, len(s.db.posts))
	// Each post loads its author on its own goroutine, the way independent resolvers or
	// template partials would. The Loads land within one Wait, so they share one Fetch.
	var wg sync.WaitGroup
	for i, p := range s.db.posts {
		wg.Go(func() {
			author, err := users.Load(r.Context(), p.AuthorID)
			views[i] = postView{ID: p.ID, Title: p.Title, Author: author}
			errs[i] = err
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(views); err != nil {
		log.Print(err)
	}
}

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	flag.Parse()
	log.Printf("listening on %s, try: curl localhost%s/posts", *addr, *addr)
	log.Fatal(http.ListenAndServe(*addr, newServer(newStore()).routes()))
}
