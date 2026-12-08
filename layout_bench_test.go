package fastloader

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	benchReaders = 4
	benchWriters = 4
)

func contend(b *testing.B, read func(r, i int), write func(w, i int)) {
	var stop atomic.Bool
	var writers sync.WaitGroup
	for w := range benchWriters {
		writers.Go(func() {
			for i := 0; !stop.Load(); i++ {
				write(w, i)
			}
		})
	}
	time.Sleep(time.Millisecond)
	b.ResetTimer()
	var readers sync.WaitGroup
	per := b.N/benchReaders + 1
	for r := range benchReaders {
		readers.Go(func() {
			for i := range per {
				read(r, i)
			}
		})
	}
	readers.Wait()
	b.StopTimer()
	stop.Store(true)
	writers.Wait()
}

func BenchmarkFalseSharing(b *testing.B) {
	b.Run("hits beside claimers rolling over batches", func(b *testing.B) {
		l := New(Config[string, string]{Fetch: echoFetch, Wait: time.Hour})
		h := l.Begin(context.Background())
		hot := []string{"h0", "h1", "h2", "h3", "h4", "h5", "h6", "h7"}
		for _, k := range hot {
			h.Prime(k, k)
		}
		req := h.req
		ctx := context.Background()
		contend(b,
			func(r, i int) { _, _ = h.Load(ctx, hot[(r+i)&7]) },
			func(w, i int) {
				claimed, _ := req.claim(fmt.Sprint(w, ":", i), 0)
				claimed.commit()
			})
	})

	b.Run("lookups into an open batch beside writes to its claim word", func(b *testing.B) {
		l := New(Config[string, string]{Fetch: echoFetch, Wait: time.Hour})
		req := l.Begin(context.Background()).req
		hot := make([]string, 8)
		hashes := make([]uint64, 8)
		for i := range hot {
			hot[i] = fmt.Sprint("h", i)
			hashes[i] = l.hash(hot[i])
			req.resolve(hot[i], hashes[i])
		}
		open := req.cur.Load()
		contend(b,
			func(r, i int) {
				k := (r + i) & 7
				if found, _, _ := req.find(hot[k], hashes[k]); found == nil {
					b.Errorf("lookup of %s found nothing", hot[k])
				}
			},
			func(int, int) { open.state.Add(0) })
	})
}
