package graph

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestNewHandler(t *testing.T) {
	t.Run("users with their posts and each post's author cost one posts Fetch and no users Fetch", func(t *testing.T) {
		store := NewStore()
		req := httptest.NewRequest(http.MethodPost, "/query",
			strings.NewReader(`{"query":"{ users { name posts { title author { name } } } }"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		NewHandler(store).ServeHTTP(rec, req)

		var got, want any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		if err := json.Unmarshal([]byte(`{"data":{"users":[
			{"name":"alice","posts":[{"title":"hello","author":{"name":"alice"}},{"title":"again","author":{"name":"alice"}}]},
			{"name":"bob","posts":[{"title":"first post","author":{"name":"bob"}}]},
			{"name":"carol","posts":[]}]}}`), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %s", rec.Body)
		}
		if n := store.postFetches.Load(); n != 1 {
			t.Errorf("ran %d posts Fetches, want 1", n)
		}
		if n := store.userFetches.Load(); n != 0 {
			t.Errorf("ran %d users Fetches, want 0 because Query.users primed every author", n)
		}
	})
}
