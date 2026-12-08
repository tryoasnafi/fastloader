package graph

import (
	"context"
	"log"
	"slices"
	"sync/atomic"

	"github.com/tryoasnafi/fastloader"
)

// User has no Posts field and Post no Author field, so gqlgen generates a resolver for each,
// and those resolvers load through the request's Handles.
type User struct {
	ID   int
	Name string
}

type Post struct {
	ID       int
	AuthorID int
	Title    string
}

// Store stands in for a database.
type Store struct {
	users         []User
	postsByAuthor map[int][]Post

	userFetches atomic.Int64
	postFetches atomic.Int64
}

func NewStore() *Store {
	return &Store{
		users: []User{{1, "alice"}, {2, "bob"}, {3, "carol"}},
		postsByAuthor: map[int][]Post{
			1: {{1, 1, "hello"}, {3, 1, "again"}},
			2: {{2, 2, "first post"}},
		},
	}
}

func (s *Store) fetchUsers(_ context.Context, ids []int) ([]User, []error) {
	s.userFetches.Add(1)
	log.Printf("fetch users %v", ids)
	users := make([]User, len(ids))
	var errs []error
	for i, id := range ids {
		j := slices.IndexFunc(s.users, func(u User) bool { return u.ID == id })
		if j < 0 {
			if errs == nil {
				errs = make([]error, len(ids))
			}
			errs[i] = fastloader.ErrNotFound
			continue
		}
		users[i] = s.users[j]
	}
	return users, errs
}

func (s *Store) fetchPostsByAuthor(_ context.Context, authorIDs []int) ([][]Post, []error) {
	s.postFetches.Add(1)
	log.Printf("fetch posts by authors %v", authorIDs)
	posts := make([][]Post, len(authorIDs))
	for i, id := range authorIDs {
		posts[i] = s.postsByAuthor[id]
	}
	return posts, nil
}
