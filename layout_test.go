package fastloader

import (
	"reflect"
	"testing"

	"github.com/tryoasnafi/fastloader/internal/cacheline"
)

func field(t *testing.T, v reflect.Type, name string) (start, end uintptr) {
	t.Helper()
	f, ok := v.FieldByName(name)
	if !ok {
		t.Fatalf("%v has no field %s", v, name)
	}
	return f.Offset, f.Offset + f.Type.Size()
}

func requireApart(t *testing.T, v reflect.Type, first, second string) {
	t.Helper()
	_, end := field(t, v, first)
	start, _ := field(t, v, second)
	if start < end+cacheline.Size {
		t.Fatalf("%v: %s ends at %d and %s starts at %d, closer than one %d-byte line",
			v, first, end, second, start, cacheline.Size)
	}
}

func requireEdges(t *testing.T, v reflect.Type, first, last string) {
	t.Helper()
	start, _ := field(t, v, first)
	_, end := field(t, v, last)
	if size := v.Size(); start < cacheline.Size || size < end+cacheline.Size {
		t.Fatalf("%v: %s starts at %d and %s ends at %d of %d, without a line of padding at each edge",
			v, first, start, last, end, size)
	}
}

func TestLayout(t *testing.T) {
	t.Run("requestState keeps cur and spare off the lines every lookup reads", func(t *testing.T) {
		v := reflect.TypeFor[requestState[string, string]]()
		requireApart(t, v, "root", "cur")
		requireEdges(t, v, "l", "spare")
	})

	t.Run("batch keeps the claimed word off the line lookups and waiters read", func(t *testing.T) {
		v := reflect.TypeFor[batch[string, string]]()
		requireApart(t, v, "dead", "results")
		requireApart(t, v, "dead", "inline")
		if start, _ := field(t, v, "state"); start < cacheline.Size {
			t.Fatalf("state at %d shares a line with whatever precedes the batch", start)
		}
	})

	t.Run("a trie cell holds only its two pointers, so a node and the root are 16 pairs of pointers", func(t *testing.T) {
		want := cellsPerNode * 2 * reflect.TypeFor[uintptr]().Size()
		if size := reflect.TypeFor[node[string, string]]().Size(); size != want {
			t.Fatalf("node is %d bytes, want %d", size, want)
		}
	})
}
