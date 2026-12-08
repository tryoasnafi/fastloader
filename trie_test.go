package fastloader

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
	"unsafe"
)

func TestTrie(t *testing.T) {
	t.Run("10,000 distinct keys, each loaded twice from 64 goroutines, reach Fetch once each", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch})
		h := l.Begin(context.Background())
		const keys, goroutines = 10_000, 64
		for range 2 {
			var wg sync.WaitGroup
			for g := range goroutines {
				wg.Go(func() {
					for i := g; i < keys; i += goroutines {
						k := fmt.Sprint(i)
						if got, err := h.Load(context.Background(), k); err != nil || got != "val:"+k {
							t.Errorf("Load(%s) = %q, %v", k, got, err)
						}
					}
				})
			}
			wg.Wait()
		}
		counts := rec.fetchCounts()
		if len(counts) != keys {
			t.Fatalf("Fetch saw %d distinct keys, want %d", len(counts), keys)
		}
		for k, n := range counts {
			if n != 1 {
				t.Fatalf("%s reached Fetch %d times", k, n)
			}
		}
	})

	for _, wait := range []time.Duration{time.Millisecond, -1} {
		t.Run(fmt.Sprintf("400 goroutines loading 5 keys at once with Wait %v reach Fetch once per key", wait), func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch, Wait: wait})
			h := l.Begin(context.Background())
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range 400 {
				wg.Go(func() {
					<-start
					k := fmt.Sprint("hot", i%5)
					if got, err := h.Load(context.Background(), k); err != nil || got != "val:"+k {
						t.Errorf("Load(%s) = %q, %v", k, got, err)
					}
				})
			}
			close(start)
			wg.Wait()
			counts := rec.fetchCounts()
			for i := range 5 {
				if k := fmt.Sprint("hot", i); counts[k] != 1 {
					t.Fatalf("%s reached Fetch %d times", k, counts[k])
				}
			}
		})
	}
}

func BenchmarkTrie(b *testing.B) {
	fetchInts := func(_ context.Context, keys []int) ([]int, []error) { return keys, nil }
	for _, n := range []int{64, 256, 1024, 4096} {
		keys := make([]int, n)
		for i := range keys {
			keys[i] = i * 7919
		}
		l := New(Config[int, int]{Fetch: fetchInts})
		ctx := context.Background()

		b.Run(fmt.Sprintf("a request loading %d keys", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, errs := l.Begin(ctx).LoadAll(ctx, keys); errs != nil {
					b.Fatal(errs)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/key")
			h := l.Begin(ctx)
			h.LoadAll(ctx, keys)
			nodes := 0
			var count func(*node[int, int])
			count = func(nd *node[int, int]) {
				for x := range nd {
					if below := nd[x].child.Load(); below != nil {
						nodes++
						count(below)
					}
				}
			}
			count(&h.req.root)
			b.ReportMetric(float64(nodes)*float64(unsafe.Sizeof(node[int, int]{}))/float64(n), "trie-B/key")
		})

		b.Run(fmt.Sprintf("a hit among %d keys", n), func(b *testing.B) {
			h := l.Begin(ctx)
			if _, errs := h.LoadAll(ctx, keys); errs != nil {
				b.Fatal(errs)
			}
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for i := 0; pb.Next(); i++ {
					k := keys[(i*31)%n]
					if v, err := h.Load(ctx, k); err != nil || v != k {
						b.Errorf("Load(%d) = %d, %v", k, v, err)
						return
					}
				}
			})
		})
	}
}
