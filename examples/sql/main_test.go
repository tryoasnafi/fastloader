package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/tryoasnafi/fastloader"
)

func openTestStore(t *testing.T) *store {
	t.Helper()
	s, err := openStore(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}

func TestUsersByID(t *testing.T) {
	t.Run("each key gets its own row though SQLite returns them in id order", func(t *testing.T) {
		s := openTestStore(t)
		ctx := context.Background()
		h := fastloader.NewMapped(fastloader.Config[int, User]{}, s.usersByID).Begin(ctx)

		users, errs := h.LoadAll(ctx, []int{3, 1, 2})

		if errs != nil {
			t.Fatal(errs)
		}
		want := []User{{3, "carol"}, {1, "alice"}, {2, "bob"}}
		if !slices.Equal(users, want) {
			t.Fatalf("got %v, want %v", users, want)
		}
	})

	t.Run("a missing ID gets ErrNotFound and the other keys still load", func(t *testing.T) {
		s := openTestStore(t)
		ctx := context.Background()
		h := fastloader.NewMapped(fastloader.Config[int, User]{}, s.usersByID).Begin(ctx)

		users, errs := h.LoadAll(ctx, []int{2, 4})

		if errs[0] != nil || users[0] != (User{2, "bob"}) {
			t.Fatalf("key 2 got %v, %v", users[0], errs[0])
		}
		if !errors.Is(errs[1], fastloader.ErrNotFound) {
			t.Fatalf("key 4 got %v, want ErrNotFound", errs[1])
		}
	})

	t.Run("concurrent Loads in one request share one query", func(t *testing.T) {
		s := openTestStore(t)
		ctx := context.Background()
		h := fastloader.NewMapped(fastloader.Config[int, User]{}, s.usersByID).Begin(ctx)

		ids := []int{1, 2, 3, 1}
		got := make([]User, len(ids))
		var wg sync.WaitGroup
		for i, id := range ids {
			wg.Go(func() {
				var err error
				if got[i], err = h.Load(ctx, id); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()

		if got[0] != got[3] || got[0].ID != 1 {
			t.Fatalf("got %v", got)
		}
		if n := s.queries.Load(); n != 1 {
			t.Fatalf("ran %d queries, want 1", n)
		}
	})
}

func TestPostsByAuthor(t *testing.T) {
	t.Run("an author without posts gets an empty slice and no error", func(t *testing.T) {
		s := openTestStore(t)
		ctx := context.Background()
		h := fastloader.NewMapped(fastloader.Config[int, []Post]{}, s.postsByAuthor).Begin(ctx)

		posts, err := h.Load(ctx, 3)

		if err != nil || len(posts) != 0 {
			t.Fatalf("got %v, %v, want no posts and no error", posts, err)
		}
	})

	t.Run("each author gets only their own posts", func(t *testing.T) {
		s := openTestStore(t)
		ctx := context.Background()
		h := fastloader.NewMapped(fastloader.Config[int, []Post]{}, s.postsByAuthor).Begin(ctx)

		posts, errs := h.LoadAll(ctx, []int{1, 2})

		if errs != nil {
			t.Fatal(errs)
		}
		want := [][]Post{{{1, 1, "hello"}, {3, 1, "again"}}, {{2, 2, "first post"}}}
		for i := range want {
			if !slices.Equal(posts[i], want[i]) {
				t.Errorf("author %d got %v, want %v", i+1, posts[i], want[i])
			}
		}
	})
}
