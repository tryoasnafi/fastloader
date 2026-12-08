package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

type unavailableAuthorizer struct{}

func (unavailableAuthorizer) BatchCheck(context.Context, []Check) ([]bool, error) {
	return nil, errors.New("connection refused")
}

func getDocuments(t *testing.T, routes http.Handler, user string) (int, []documentView) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/documents", nil)
	if user != "" {
		req.Header.Set("X-User", user)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	var views []documentView
	if err := json.NewDecoder(rec.Body).Decode(&views); err != nil {
		t.Fatal(err)
	}
	return rec.Code, views
}

func TestListDocuments(t *testing.T) {
	t.Run("the user sees only documents they may view, and canEdit follows the editor grant", func(t *testing.T) {
		_, views := getDocuments(t, newServer(newMemoryAuthorizer()).routes(), "alice")

		want := []documentView{
			{ID: "doc:1", Title: "roadmap"},
			{ID: "doc:2", Title: "budget", CanEdit: true},
			{ID: "doc:3", Title: "minutes"},
		}
		if !slices.Equal(views, want) {
			t.Fatalf("got %+v, want %+v", views, want)
		}
	})

	t.Run("every check of one request reaches the authorizer in one BatchCheck", func(t *testing.T) {
		authz := newMemoryAuthorizer()

		getDocuments(t, newServer(authz).routes(), "alice")

		if len(authz.batches) != 1 || len(authz.batches[0]) != 8 {
			t.Fatalf("got batches %v, want one batch of a viewer and an editor check per document", authz.batches)
		}
	})

	t.Run("a grant revoked between two requests is denied on the second", func(t *testing.T) {
		authz := newMemoryAuthorizer()
		routes := newServer(authz).routes()
		_, before := getDocuments(t, routes, "bob")

		authz.mu.Lock()
		delete(authz.grants, Check{"bob", "viewer", "doc:4"})
		authz.mu.Unlock()
		_, after := getDocuments(t, routes, "bob")

		if len(before) != 1 || len(after) != 0 {
			t.Fatalf("bob saw %+v before the revoke and %+v after, want doc:4 then nothing", before, after)
		}
	})

	t.Run("an unavailable authorizer fails the request instead of allowing any document", func(t *testing.T) {
		code, views := getDocuments(t, newServer(unavailableAuthorizer{}).routes(), "alice")

		if code != http.StatusServiceUnavailable || views != nil {
			t.Fatalf("got status %d with %+v, want 503 and no documents", code, views)
		}
	})

	t.Run("a request without a user is rejected before any check", func(t *testing.T) {
		authz := newMemoryAuthorizer()

		code, _ := getDocuments(t, newServer(authz).routes(), "")

		if code != http.StatusUnauthorized || len(authz.batches) != 0 {
			t.Fatalf("got status %d after %d batches, want 401 and none", code, len(authz.batches))
		}
	})
}
