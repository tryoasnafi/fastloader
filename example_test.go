package fastloader_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tryoasnafi/fastloader"
)

func fetchNames(_ context.Context, ids []int) ([]string, []error) {
	fmt.Println("fetch", slices.Sorted(slices.Values(ids)))
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = fmt.Sprint("user ", id)
	}
	return names, nil
}

type post struct {
	AuthorID int
}

func Example() {
	users := fastloader.New(fastloader.Config[int, string]{Fetch: fetchNames})

	posts := make([]post, 20)
	for i := range posts {
		posts[i] = post{AuthorID: i%5 + 1}
	}

	h := users.Begin(context.Background())
	authors := make([]string, len(posts))
	errs := make([]error, len(posts))
	var resolvers sync.WaitGroup
	for i, p := range posts {
		resolvers.Go(func() {
			authors[i], errs[i] = h.Load(context.Background(), p.AuthorID)
		})
	}
	resolvers.Wait()
	fmt.Println(authors[:6], errors.Join(errs...))
	// Output:
	// fetch [1 2 3 4 5]
	// [user 1 user 2 user 3 user 4 user 5 user 1] <nil>
}

func ExampleHandle_Load_cancel() {
	started := make(chan struct{})
	stopped := make(chan error, 1)
	var calls atomic.Int32
	users := fastloader.New(fastloader.Config[int, string]{Fetch: func(ctx context.Context, ids []int) ([]string, []error) {
		if calls.Add(1) > 1 {
			return fetchNames(ctx, ids)
		}
		fmt.Println("fetch", ids)
		close(started)
		<-ctx.Done()
		stopped <- ctx.Err()
		return nil, []error{ctx.Err()}
	}})

	h := users.Begin(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	_, err := h.Load(ctx, 1)
	fmt.Println("load:", err)
	fmt.Println("fetch stopped:", <-stopped)
	fmt.Println(h.Load(context.Background(), 1))
	// Output:
	// fetch [1]
	// load: context canceled
	// fetch stopped: context canceled
	// fetch [1]
	// user 1 <nil>
}

func ExampleHandle_LoadAll() {
	users := fastloader.New(fastloader.Config[int, string]{Fetch: fetchNames})

	h := users.Begin(context.Background())
	names, errs := h.LoadAll(context.Background(), []int{1, 2, 1})
	fmt.Println(names, errs)
	name, err := h.Load(context.Background(), 2)
	fmt.Println(name, err)
	// Output:
	// fetch [1 2]
	// [user 1 user 2 user 1] []
	// user 2 <nil>
}

func ExampleNewMapped() {
	stored := map[int]string{1: "Ada", 2: "Grace"}
	users := fastloader.NewMapped(fastloader.Config[int, string]{},
		func(_ context.Context, ids []int) (map[int]string, map[int]error, error) {
			found := make(map[int]string, len(ids))
			for _, id := range ids {
				if name, ok := stored[id]; ok {
					found[id] = name
				}
			}
			return found, nil, nil
		})

	h := users.Begin(context.Background())
	names, errs := h.LoadAll(context.Background(), []int{1, 3})
	fmt.Println(names[0], errors.Is(errs[1], fastloader.ErrNotFound))
	// Output:
	// Ada true
}

func ExampleHandle_Invalidate() {
	names := map[int]string{1: "Ada"}
	users := fastloader.New(fastloader.Config[int, string]{Fetch: func(_ context.Context, ids []int) ([]string, []error) {
		vals := make([]string, len(ids))
		for i, id := range ids {
			vals[i] = names[id]
		}
		return vals, nil
	}})

	ctx := context.Background()
	h := users.Begin(ctx)
	before, _ := h.Load(ctx, 1)
	names[1] = "Ada Lovelace"
	h.Invalidate(1)
	after, _ := h.Load(ctx, 1)
	fmt.Println(before, "->", after)
	// Output:
	// Ada -> Ada Lovelace
}

func ExampleHandle_Prime() {
	users := fastloader.New(fastloader.Config[int, string]{Fetch: fetchNames})

	h := users.Begin(context.Background())
	h.Prime(1, "user 1")
	name, err := h.Load(context.Background(), 1)
	fmt.Println(name, err)
	// Output:
	// user 1 <nil>
}

func ExampleConfig_maxFetches() {
	var mu sync.Mutex
	running, most := 0, 0
	users := fastloader.New(fastloader.Config[int, string]{
		MaxFetches: 1,
		Fetch: func(_ context.Context, ids []int) ([]string, []error) {
			mu.Lock()
			running++
			most = max(most, running)
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			running--
			mu.Unlock()
			names := make([]string, len(ids))
			for i, id := range ids {
				names[i] = fmt.Sprint("user ", id)
			}
			return names, nil
		},
	})

	names := make([]string, 3)
	var requests sync.WaitGroup
	for i := range names {
		requests.Go(func() {
			h := users.Begin(context.Background())
			names[i], _ = h.Load(context.Background(), i+1)
		})
	}
	requests.Wait()
	fmt.Println(names, "at most", most, "Fetch at once")
	// Output:
	// [user 1 user 2 user 3] at most 1 Fetch at once
}
