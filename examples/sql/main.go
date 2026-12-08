// Command sql loads users and their posts from SQLite through NewMapped, one query per batch.
//
//	go run ./sql
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/tryoasnafi/fastloader"
	_ "modernc.org/sqlite"
)

type User struct {
	ID   int
	Name string
}

type Post struct {
	ID       int
	AuthorID int
	Title    string
}

type store struct {
	db      *sql.DB
	queries atomic.Int64
}

func openStore(ctx context.Context) (*store, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	// Every connection to :memory: opens its own empty database, so keep to one.
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `
		CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
		CREATE TABLE posts (id INTEGER PRIMARY KEY, author_id INTEGER NOT NULL, title TEXT NOT NULL);
		INSERT INTO users VALUES (1, 'alice'), (2, 'bob'), (3, 'carol');
		INSERT INTO posts VALUES (1, 1, 'hello'), (2, 2, 'first post'), (3, 1, 'again');`)
	if err != nil {
		return nil, err
	}
	return &store{db: db}, nil
}

// inList returns "?,?,?" and the ids as query arguments. With Postgres and pgx,
// `= ANY($1)` with the ids slice as one argument does the same.
func inList(ids []int) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.Repeat("?,", len(ids)-1) + "?", args
}

// usersByID returns a map because SQL promises no row order. NewMapped gives each key its
// own row, and ErrNotFound to a key with none.
func (s *store) usersByID(ctx context.Context, ids []int) (map[int]User, map[int]error, error) {
	s.queries.Add(1)
	placeholders, args := inList(ids)
	rows, err := s.db.QueryContext(ctx, "SELECT id, name FROM users WHERE id IN ("+placeholders+")", args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	users := make(map[int]User, len(ids))
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Name); err != nil {
			return nil, nil, err
		}
		users[u.ID] = u
	}
	return users, nil, rows.Err()
}

// postsByAuthor returns a slice per key. Every key starts with an empty one, so an author
// without posts gets [] and not ErrNotFound.
func (s *store) postsByAuthor(ctx context.Context, authorIDs []int) (map[int][]Post, map[int]error, error) {
	s.queries.Add(1)
	placeholders, args := inList(authorIDs)
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, author_id, title FROM posts WHERE author_id IN ("+placeholders+") ORDER BY id", args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	posts := make(map[int][]Post, len(authorIDs))
	for _, id := range authorIDs {
		posts[id] = []Post{}
	}
	for rows.Next() {
		var p Post
		if err := rows.Scan(&p.ID, &p.AuthorID, &p.Title); err != nil {
			return nil, nil, err
		}
		posts[p.AuthorID] = append(posts[p.AuthorID], p)
	}
	return posts, nil, rows.Err()
}

func main() {
	ctx := context.Background()
	s, err := openStore(ctx)
	if err != nil {
		log.Fatal(err)
	}
	// A server creates the Loaders once and calls Begin per request, as ../http does.
	usersLoader := fastloader.NewMapped(fastloader.Config[int, User]{}, s.usersByID)
	postsLoader := fastloader.NewMapped(fastloader.Config[int, []Post]{}, s.postsByAuthor)
	users := usersLoader.Begin(ctx)
	posts := postsLoader.Begin(ctx)

	ids := []int{3, 1, 4}
	found, errs := users.LoadAll(ctx, ids)
	for i, id := range ids {
		if errs != nil && errs[i] != nil {
			fmt.Printf("user %d: %v\n", id, errs[i])
			continue
		}
		fmt.Printf("user %d: %s\n", id, found[i].Name)
	}

	// Independent callers, such as one resolver per author, each Load. Their keys share one query.
	authorIDs := []int{1, 2, 3}
	byAuthor := make([][]Post, len(authorIDs))
	loadErrs := make([]error, len(authorIDs))
	var wg sync.WaitGroup
	for i, id := range authorIDs {
		wg.Go(func() { byAuthor[i], loadErrs[i] = posts.Load(ctx, id) })
	}
	wg.Wait()
	for i, id := range authorIDs {
		if loadErrs[i] != nil {
			fmt.Printf("posts by %d: %v\n", id, loadErrs[i])
			continue
		}
		titles := make([]string, len(byAuthor[i]))
		for j, p := range byAuthor[i] {
			titles[j] = p.Title
		}
		fmt.Printf("posts by %d: %q\n", id, titles)
	}
	fmt.Printf("queries: %d\n", s.queries.Load())
}
