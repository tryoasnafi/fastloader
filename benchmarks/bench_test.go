package benchmarks

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graph-gophers/dataloader/v7"
	"github.com/tryoasnafi/fastloader"
	"github.com/vikstrous/dataloadgen"
)

const (
	wait     = time.Millisecond
	capacity = 64
)

type fetchFunc = func(context.Context, []int) ([]string, []error)

type request interface {
	Load(ctx context.Context, key int) (string, error)
	LoadAll(ctx context.Context, keys []int) ([]string, error)
}

type fastloaderRequest struct {
	h fastloader.Handle[int, string]
}

func (r fastloaderRequest) Load(ctx context.Context, key int) (string, error) {
	return r.h.Load(ctx, key)
}

func (r fastloaderRequest) LoadAll(ctx context.Context, keys []int) ([]string, error) {
	vals, errs := r.h.LoadAll(ctx, keys)
	return vals, errors.Join(errs...)
}

type graphGophersRequest struct {
	l *dataloader.Loader[int, string]
}

func (r graphGophersRequest) Load(ctx context.Context, key int) (string, error) {
	return r.l.Load(ctx, key)()
}

func (r graphGophersRequest) LoadAll(ctx context.Context, keys []int) ([]string, error) {
	vals, errs := r.l.LoadMany(ctx, keys)()
	return vals, errors.Join(errs...)
}

type library struct {
	name           string
	newRequestFunc func(fetch fetchFunc) (newRequest func(context.Context) request)
}

var libraries = []library{
	{"fastloader", func(fetch fetchFunc) func(context.Context) request {
		l := fastloader.New(fastloader.Config[int, string]{Fetch: fetch, Wait: wait, Capacity: capacity})
		return func(ctx context.Context) request { return fastloaderRequest{l.Begin(ctx)} }
	}},
	{"dataloadgen", func(fetch fetchFunc) func(context.Context) request {
		return func(context.Context) request {
			return dataloadgen.NewLoader(fetch, dataloadgen.WithWait(wait), dataloadgen.WithBatchCapacity(capacity))
		}
	}},
	{"graph-gophers", func(fetch fetchFunc) func(context.Context) request {
		batch := func(ctx context.Context, keys []int) []*dataloader.Result[string] {
			vals, errs := fetch(ctx, keys)
			results := make([]*dataloader.Result[string], len(keys))
			for i := range keys {
				results[i] = &dataloader.Result[string]{Data: vals[i]}
				if errs != nil {
					results[i].Error = errs[i]
				}
			}
			return results
		}
		return func(context.Context) request {
			return graphGophersRequest{dataloader.NewBatchedLoader(batch,
				dataloader.WithWait[int, string](wait), dataloader.WithBatchCapacity[int, string](capacity))}
		}
	}},
}

var names = func() []string {
	names := make([]string, 1024)
	for i := range names {
		names[i] = "user " + strconv.Itoa(i)
	}
	return names
}()

type fetchCounter struct {
	calls atomic.Int64
}

func (c *fetchCounter) fetch(_ context.Context, ids []int) ([]string, []error) {
	c.calls.Add(1)
	vals := make([]string, len(ids))
	for i, id := range ids {
		vals[i] = names[id]
	}
	return vals, nil
}

func (c *fetchCounter) report(b *testing.B) {
	b.ReportMetric(float64(c.calls.Load())/float64(b.N), "fetches/op")
}

func BenchmarkHit(b *testing.B) {
	for _, lib := range libraries {
		b.Run("impl="+lib.name, func(b *testing.B) {
			var fetches fetchCounter
			ctx := context.Background()
			req := lib.newRequestFunc(fetches.fetch)(ctx)
			if _, err := req.Load(ctx, 1); err != nil {
				b.Fatal(err)
			}
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if name, err := req.Load(ctx, 1); err != nil || name != names[1] {
						b.Errorf("got %q, %v", name, err)
						return
					}
				}
			})
		})
	}
}

func BenchmarkFullBatch(b *testing.B) {
	keys := make([]int, capacity)
	for i := range keys {
		keys[i] = i
	}
	for _, lib := range libraries {
		b.Run("impl="+lib.name, func(b *testing.B) {
			var fetches fetchCounter
			ctx := context.Background()
			newRequest := lib.newRequestFunc(fetches.fetch)
			for b.Loop() {
				vals, err := newRequest(ctx).LoadAll(ctx, keys)
				if err != nil || vals[capacity-1] != names[capacity-1] {
					b.Fatalf("got %q, %v", vals[capacity-1], err)
				}
			}
			fetches.report(b)
		})
	}
}

func BenchmarkFanOut(b *testing.B) {
	const posts, authors = 20, 5
	for _, lib := range libraries {
		b.Run("impl="+lib.name, func(b *testing.B) {
			var fetches fetchCounter
			ctx := context.Background()
			newRequest := lib.newRequestFunc(fetches.fetch)
			errs := make([]error, posts)
			for b.Loop() {
				req := newRequest(ctx)
				var resolvers sync.WaitGroup
				for post := range posts {
					resolvers.Go(func() {
						_, errs[post] = req.Load(ctx, post%authors)
					})
				}
				resolvers.Wait()
				if err := errors.Join(errs...); err != nil {
					b.Fatal(err)
				}
			}
			fetches.report(b)
		})
	}
}
