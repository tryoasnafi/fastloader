package fastloader

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

var sinkHandle Handle[string, string]

func echoFetch(_ context.Context, keys []string) ([]string, []error) {
	vals := make([]string, len(keys))
	copy(vals, keys)
	return vals, nil
}

func TestAllocationBudget(t *testing.T) {
	hourLoader := func() *Loader[string, string] {
		return New(Config[string, string]{Fetch: echoFetch, Wait: time.Hour})
	}
	ctx := context.Background()

	t.Run("Begin allocates the request state, with the trie's root inside it: 1", func(t *testing.T) {
		l := hourLoader()
		if n := testing.AllocsPerRun(100, func() { sinkHandle = l.Begin(ctx) }); n != 1 {
			t.Fatalf("%v allocations", n)
		}
	})

	t.Run("a request's first claim costs its first batch and the spare behind it, each with its done channel, a timer and its callback: 6", func(t *testing.T) {
		l := hourLoader()
		if n := testing.AllocsPerRun(100, func() { l.Begin(ctx).req.claim("k", 0) }); n-1 != 6 {
			t.Fatalf("%v allocations beyond Begin's 1", n)
		}
	})

	t.Run("a batch allocates no chunk for its first 8 slots, then chunks that double, the last cut to Capacity", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: echoFetch, Wait: time.Hour, Capacity: 40})
		req := l.Begin(ctx).req
		b, _ := req.claim("k0", 0)
		chunkLens := func() []int {
			var lens []int
			for i := range b.chunks {
				if c := b.chunks[i].Load(); c != nil {
					lens = append(lens, len(*c))
				}
			}
			return lens
		}
		for i := 1; i < inlineSlots; i++ {
			req.claim(fmt.Sprint("k", i), 0)
		}
		if lens := chunkLens(); len(lens) != 0 {
			t.Fatalf("%d claims allocated chunks of %v slots", inlineSlots, lens)
		}
		for i := inlineSlots; i < 40; i++ {
			req.claim(fmt.Sprint("k", i), 0)
		}
		if lens := chunkLens(); !slices.Equal(lens, []int{8, 16, 8}) {
			t.Fatalf("40 claims allocated chunks of %v slots", lens)
		}
	})

	t.Run("a full 64-key batch costs the spare that replaces it with its done channel, a timer, its callback, and 2 for each of its 3 chunks: 10", func(t *testing.T) {
		l := hourLoader()
		req := l.Begin(ctx).req
		req.claim("k", 0)
		n := testing.AllocsPerRun(100, func() {
			for range l.capacity {
				req.claim("k", 0)
			}
		})
		if n != 10 {
			t.Fatalf("%v allocations per %d-slot batch", n, l.capacity)
		}
	})

	t.Run("execute allocates the keys it hands Fetch and the ctx a last leave cancels: 3, and 1 more to map slots to results when a slot is dead, with or without MaxFetches", func(t *testing.T) {
		vals := []string{"a", "b", "c"}
		const runs = 100
		for _, tc := range []struct {
			dead       bool
			maxFetches int
			want       float64
		}{{false, 0, 3}, {true, 0, 4}, {false, 1, 3}, {true, 1, 4}} {
			l := New(Config[string, string]{Wait: time.Hour, Capacity: 3, MaxFetches: tc.maxFetches, Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				return vals[:len(keys)], nil
			}})
			batches := make([]*batch[string, string], runs+1)
			for i := range batches {
				req := l.Begin(ctx).req
				for _, k := range vals {
					batches[i], _ = req.claim(k, 0)
				}
				if tc.dead {
					dead := newSlotSet(3)
					dead.add(1)
					batches[i].dead.Store(&dead)
				}
			}
			i := 0
			if n := testing.AllocsPerRun(runs, func() { batches[i].execute(); i++ }); n != tc.want {
				t.Fatalf("with a dead slot %v and MaxFetches %d: %v allocations, want %v", tc.dead, tc.maxFetches, n, tc.want)
			}
		}
	})

	t.Run("a request ctx that can be cancelled costs 3 more on the request's first Fetch, for the map of children the context package keeps on it, and nothing on later ones", func(t *testing.T) {
		vals := []string{"a", "b"}
		l := New(Config[string, string]{Wait: time.Hour, Capacity: 1, Fetch: func(_ context.Context, keys []string) ([]string, []error) {
			return vals[:len(keys)], nil
		}})
		const runs = 100
		firsts, laters := make([]*batch[string, string], runs+1), make([]*batch[string, string], runs+1)
		for i := range firsts {
			requestCtx, cancel := context.WithCancel(ctx)
			t.Cleanup(cancel)
			req := l.Begin(requestCtx).req
			firsts[i], _ = req.claim("a", 0)
			laters[i], _ = req.claim("b", 0)
		}
		for _, tc := range []struct {
			name    string
			batches []*batch[string, string]
			want    float64
		}{{"first", firsts, 6}, {"later", laters, 3}} {
			i := 0
			if n := testing.AllocsPerRun(runs, func() { tc.batches[i].execute(); i++ }); n != tc.want {
				t.Fatalf("the request's %s Fetch: %v allocations, want %v", tc.name, n, tc.want)
			}
		}
	})

	t.Run("a new key allocates nothing in an empty trie cell and one node on a cell another key holds", func(t *testing.T) {
		l := hourLoader()
		const runs = 100
		reqs := make([]*requestState[string, string], runs+1)
		for i := range reqs {
			reqs[i] = l.Begin(ctx).req
			reqs[i].claim("open", 0)
		}
		first, firstHash := "a", l.hash("a")
		var second string
		for i := 0; second == ""; i++ {
			k := fmt.Sprint("b", i)
			if h := l.hash(k); h&cellMask == firstHash&cellMask {
				second = k
			}
		}
		for _, tc := range []struct {
			key  string
			want float64
		}{{first, 0}, {second, 1}} {
			i := 0
			n := testing.AllocsPerRun(runs, func() {
				reqs[i].resolve(tc.key, l.hash(tc.key))
				i++
			})
			if n != tc.want {
				t.Fatalf("%s: %v allocations, want %v", tc.key, n, tc.want)
			}
		}
	})

	t.Run("Prime allocates one block holding its result, value and leaf: 1", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: echoFetch})
		const runs = 100
		hs := make([]Handle[string, string], runs+1)
		for i := range hs {
			hs[i] = l.Begin(ctx)
		}
		i := 0
		n := testing.AllocsPerRun(runs, func() {
			hs[i].Prime("k", "v")
			i++
		})
		if n != 1 {
			t.Fatalf("%v allocations", n)
		}
	})

	t.Run("Invalidate allocates its marker when the key has a leaf: 1, and nothing when the key has none or a marker: 0", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: echoFetch, Capacity: 1})
		const runs = 100
		hs := make([]Handle[string, string], runs+1)
		for i := range hs {
			hs[i] = l.Begin(ctx)
			mustLoad(t, hs[i], "k")
		}
		i := 0
		if n := testing.AllocsPerRun(runs, func() { hs[i].Invalidate("k"); i++ }); n != 1 {
			t.Fatalf("with a leaf: %v allocations", n)
		}
		if n := testing.AllocsPerRun(runs, func() { hs[0].Invalidate("k") }); n != 0 {
			t.Fatalf("with a marker: %v allocations", n)
		}
		if n := testing.AllocsPerRun(runs, func() { hs[0].Invalidate("absent") }); n != 0 {
			t.Fatalf("with no leaf: %v allocations", n)
		}
	})

	t.Run("a Load that hits a done batch: 0", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: echoFetch})
		h := l.Begin(ctx)
		mustLoad(t, h, "k")
		if n := testing.AllocsPerRun(100, func() { _, _ = h.Load(ctx, "k") }); n != 0 {
			t.Fatalf("%v allocations", n)
		}
	})

	t.Run("LoadAll of hits: 2, plus 1 when a key fails", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: func(_ context.Context, keys []string) ([]string, []error) {
			errs := make([]error, len(keys))
			for i, k := range keys {
				if k == "bad" {
					errs[i] = ErrNotFound
				}
			}
			return keys, errs
		}})
		h := l.Begin(ctx)
		good, mixed := []string{"a", "b", "c"}, []string{"a", "b", "bad"}
		h.LoadAll(ctx, good)
		h.LoadAll(ctx, mixed)
		if n := testing.AllocsPerRun(100, func() { h.LoadAll(ctx, good) }); n != 2 {
			t.Fatalf("all hit: %v allocations", n)
		}
		if n := testing.AllocsPerRun(100, func() { h.LoadAll(ctx, mixed) }); n != 3 {
			t.Fatalf("one failing: %v allocations", n)
		}
	})
}

func BenchmarkExecuteDispatch(b *testing.B) {
	run := func(b *testing.B, dispatch func(*batch[string, string])) {
		l := New(Config[string, string]{Fetch: echoFetch, Wait: time.Hour, Capacity: 1})
		req := l.Begin(context.Background()).req
		b.ReportAllocs()
		for b.Loop() {
			bt, _ := req.claim("k", 0)
			dispatch(bt)
			<-bt.done
		}
	}
	b.Run("inline execute", func(b *testing.B) { run(b, func(bt *batch[string, string]) { bt.execute() }) })
	b.Run("go execute", func(b *testing.B) { run(b, func(bt *batch[string, string]) { go bt.execute() }) })
}
