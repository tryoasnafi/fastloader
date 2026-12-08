package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/tryoasnafi/fastloader"
)

func getPosts(t *testing.T, routes http.Handler) []postView {
	t.Helper()
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/posts", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("status %d: %s", rec.Code, rec.Body)
		return nil
	}
	var views []postView
	if err := json.NewDecoder(rec.Body).Decode(&views); err != nil {
		t.Error(err)
	}
	return views
}

func checkAuthors(t *testing.T, db *store, views []postView) {
	t.Helper()
	if len(views) != len(db.posts) {
		t.Errorf("got %d posts, want %d", len(views), len(db.posts))
		return
	}
	for i, p := range db.posts {
		if views[i].Author != db.users[p.AuthorID] {
			t.Errorf("post %d has author %+v, want %+v", p.ID, views[i].Author, db.users[p.AuthorID])
		}
	}
}

func TestListPosts(t *testing.T) {
	t.Run("one request for 20 posts makes one users Fetch with each author once", func(t *testing.T) {
		db := newStore()
		checkAuthors(t, db, getPosts(t, newServer(db).routes()))

		if len(db.userIDBatches) != 1 {
			t.Fatalf("got %d users Fetch calls %v, want 1", len(db.userIDBatches), db.userIDBatches)
		}
		if got := slices.Sorted(slices.Values(db.userIDBatches[0])); !slices.Equal(got, []int{1, 2, 3, 4, 5}) {
			t.Fatalf("fetched %v, want each of the 5 authors once", got)
		}
	})
}

func TestWithLoaders(t *testing.T) {
	t.Run("concurrent requests share one Loader and each get their own authors", func(t *testing.T) {
		db := newStore()
		routes := newServer(db).routes()
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { checkAuthors(t, db, getPosts(t, routes)) })
		}
		wg.Wait()
	})

	t.Run("a handler mounted without withLoaders gets ErrZeroHandle, not a nil pointer panic", func(t *testing.T) {
		if _, err := usersFrom(context.Background()).Load(context.Background(), 1); !errors.Is(err, fastloader.ErrZeroHandle) {
			t.Fatalf("got %v, want ErrZeroHandle", err)
		}
	})
}
