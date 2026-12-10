package fastloader

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type requestTag struct{}

func requestCtx(name string) context.Context {
	return context.WithValue(context.Background(), requestTag{}, name)
}

func tagOf(ctx context.Context) string {
	name, _ := ctx.Value(requestTag{}).(string)
	return name
}

type fetchCall struct {
	request string
	keys    []string
	ctx     context.Context
}

type recorder struct {
	mu    sync.Mutex
	calls []fetchCall
}

func (r *recorder) fetch(ctx context.Context, keys []string) ([]string, []error) {
	r.mu.Lock()
	r.calls = append(r.calls, fetchCall{request: tagOf(ctx), keys: slices.Clone(keys), ctx: ctx})
	r.mu.Unlock()
	vals := make([]string, len(keys))
	for i, k := range keys {
		vals[i] = "val:" + k
	}
	return vals, nil
}

func (r *recorder) snapshot() []fetchCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func (r *recorder) fetchCounts() map[string]int {
	counts := map[string]int{}
	for _, c := range r.snapshot() {
		for _, k := range c.keys {
			counts[k]++
		}
	}
	return counts
}

func mustLoad(t *testing.T, h Handle[string, string], key string) string {
	t.Helper()
	v, err := h.Load(context.Background(), key)
	if err != nil {
		t.Fatalf("Load(%q): %v", key, err)
	}
	return v
}

func TestConfig(t *testing.T) {
	fetch := func(context.Context, []string) ([]string, []error) { return nil, nil }
	mapped := func(context.Context, []string) (map[string]string, map[string]error, error) { return nil, nil, nil }
	for name, build := range map[string]func(){
		"New with a nil Fetch":            func() { New(Config[string, string]{}) },
		"NewMapped with Config.Fetch set": func() { NewMapped(Config[string, string]{Fetch: fetch}, mapped) },
		"Capacity above 65536":            func() { New(Config[string, string]{Fetch: fetch, Capacity: capacityLimit + 1}) },
		"negative MaxFetches":             func() { New(Config[string, string]{Fetch: fetch, MaxFetches: -1}) },
	} {
		t.Run(name+" panics", func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			build()
		})
	}

	t.Run("Capacity 65536 is accepted", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: fetch, Capacity: capacityLimit})
		if l.capacity != capacityLimit {
			t.Fatalf("capacity %d", l.capacity)
		}
	})

	t.Run("an unset Wait and Capacity default to 1ms and 64", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: fetch})
		if l.wait != time.Millisecond || l.capacity != 64 {
			t.Fatalf("wait %v, capacity %d", l.wait, l.capacity)
		}
	})
}

func TestBegin(t *testing.T) {
	t.Run("one Loader serves concurrent requests, and each Fetch holds only its own request's keys", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Wait: 100 * time.Microsecond})
		var requests sync.WaitGroup
		for r := range 20 {
			requests.Go(func() {
				name := fmt.Sprint("r", r)
				h := l.Begin(requestCtx(name))
				var loads sync.WaitGroup
				for i := range 10 {
					loads.Go(func() {
						k := fmt.Sprint(name, ":", i%5)
						if got, err := h.Load(context.Background(), k); err != nil || got != "val:"+k {
							t.Errorf("Load(%s) = %q, %v", k, got, err)
						}
					})
				}
				loads.Wait()
			})
		}
		requests.Wait()
		for _, c := range rec.snapshot() {
			for _, k := range c.keys {
				if !strings.HasPrefix(k, c.request+":") {
					t.Fatalf("a Fetch under request %s holds %s", c.request, k)
				}
			}
		}
	})

	t.Run("a Load after its request's ctx ends fails with that error and leaves other requests alone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch})
			ctxA, endA := context.WithCancel(requestCtx("A"))
			a := l.Begin(ctxA)
			mustLoad(t, a, "k")
			endA()
			b := l.Begin(requestCtx("B"))
			if _, err := a.Load(context.Background(), "j"); !errors.Is(err, context.Canceled) {
				t.Fatalf("Load after A ended: %v", err)
			}
			if got := mustLoad(t, b, "k"); got != "val:k" {
				t.Fatalf("B loaded %q", got)
			}
			if calls := rec.snapshot(); len(calls) != 2 || calls[1].request != "B" {
				t.Fatalf("fetch calls %+v, want B's own Fetch of k under B's ctx", calls)
			}
		})
	})

	t.Run("the zero Handle returns ErrZeroHandle", func(t *testing.T) {
		var h Handle[string, string]
		if _, err := h.Load(context.Background(), "k"); !errors.Is(err, ErrZeroHandle) {
			t.Fatalf("Load: %v", err)
		}
		_, errs := h.LoadAll(context.Background(), []string{"a", "b"})
		if len(errs) != 2 || !errors.Is(errs[1], ErrZeroHandle) {
			t.Fatalf("LoadAll errs %v", errs)
		}
		h.Prime("k", "v")
		h.Invalidate("k")
	})
}

func TestFetchResults(t *testing.T) {
	t.Run("2 values for 3 keys fails all 3 with ErrFetchContract and no value", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := New(Config[string, string]{Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				return []string{"val:" + keys[0], "val:" + keys[1]}, nil
			}})
			h := l.Begin(context.Background())
			vals, errs := h.LoadAll(context.Background(), []string{"a", "b", "c"})
			for i := range 3 {
				if !errors.Is(errs[i], ErrFetchContract) || vals[i] != "" {
					t.Fatalf("key %d: val %q err %v", i, vals[i], errs[i])
				}
			}
		})
	})

	t.Run("a Fetch that sorts its keys in place fails every key with ErrFetchContract and no value", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := New(Config[string, string]{Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				slices.Sort(keys)
				vals := make([]string, len(keys))
				for i, k := range keys {
					vals[i] = "val:" + k
				}
				return vals, nil
			}})
			h := l.Begin(context.Background())
			vals, errs := h.LoadAll(context.Background(), []string{"c", "a", "b"})
			if errs == nil {
				t.Fatalf("every key loaded, c got %q, a got %q, b got %q", vals[0], vals[1], vals[2])
			}
			for i := range 3 {
				if !errors.Is(errs[i], ErrFetchContract) || vals[i] != "" {
					t.Fatalf("key %d: val %q err %v", i, vals[i], errs[i])
				}
			}
		})
	})

	t.Run("a Fetch error reaches every key as itself", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			boom := errors.New("boom")
			l := New(Config[string, string]{Fetch: func(context.Context, []string) ([]string, []error) {
				return nil, []error{boom}
			}})
			h := l.Begin(context.Background())
			_, errs := h.LoadAll(context.Background(), []string{"a", "b", "c"})
			if len(errs) != 3 {
				t.Fatalf("errs %v", errs)
			}
			for i, err := range errs {
				if !errors.Is(err, boom) {
					t.Fatalf("key %d: %v", i, err)
				}
			}
		})
	})

	t.Run("a Fetch panic reaches every key as a PanicError whose message holds the value and not the stack", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := New(Config[string, string]{Fetch: func(context.Context, []string) ([]string, []error) {
				panic("kaboom")
			}})
			h := l.Begin(context.Background())
			_, errs := h.LoadAll(context.Background(), []string{"a", "b"})
			if len(errs) != 2 {
				t.Fatalf("errs %v", errs)
			}
			for i, err := range errs {
				var pe *PanicError
				if !errors.As(err, &pe) || pe.Value != "kaboom" || len(pe.Stack) == 0 {
					t.Fatalf("key %d: %v", i, err)
				}
				if msg := err.Error(); msg != "fastloader: fetch panicked: kaboom" {
					t.Fatalf("key %d message %q", i, msg)
				}
			}
		})
	})

	t.Run("a Fetch that calls runtime.Goexit fails its batch with ErrFetchContract and frees its MaxFetches place", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			l := New(Config[string, string]{Wait: -1, MaxFetches: 1, Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				if calls.Add(1) == 1 {
					runtime.Goexit()
				}
				return []string{"val:" + keys[0]}, nil
			}})
			if _, err := l.Begin(context.Background()).Load(context.Background(), "a"); !errors.Is(err, ErrFetchContract) {
				t.Fatalf("the Load whose Fetch exited got %v", err)
			}
			if got := mustLoad(t, l.Begin(context.Background()), "b"); got != "val:b" {
				t.Fatalf("the next request's Load got %q", got)
			}
		})
	})

	t.Run("per-key errors reach only their own keys", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			bad := errors.New("bad b")
			l := New(Config[string, string]{Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				vals, errs := make([]string, len(keys)), make([]error, len(keys))
				for i, k := range keys {
					vals[i] = "val:" + k
					if k == "b" {
						errs[i] = bad
					}
				}
				return vals, errs
			}})
			h := l.Begin(context.Background())
			vals, errs := h.LoadAll(context.Background(), []string{"a", "b", "c"})
			if vals[0] != "val:a" || vals[2] != "val:c" || errs[0] != nil || errs[2] != nil || !errors.Is(errs[1], bad) {
				t.Fatalf("vals %q errs %v", vals, errs)
			}
		})
	})

	t.Run("NewMapped gives ErrNotFound only to keys a successful fetch left out", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			denied := errors.New("denied")
			l := NewMapped(Config[string, string]{}, func(_ context.Context, keys []string) (map[string]string, map[string]error, error) {
				return map[string]string{"a": "A", "x": "unrequested"}, map[string]error{"b": denied}, nil
			})
			h := l.Begin(context.Background())
			vals, errs := h.LoadAll(context.Background(), []string{"a", "b", "c"})
			if vals[0] != "A" || errs[0] != nil || !errors.Is(errs[1], denied) || !errors.Is(errs[2], ErrNotFound) {
				t.Fatalf("vals %q errs %v", vals, errs)
			}
		})
	})

	t.Run("NewMapped's top-level error reaches every key as itself, never as ErrNotFound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			down := errors.New("db down")
			l := NewMapped(Config[string, string]{}, func(context.Context, []string) (map[string]string, map[string]error, error) {
				return nil, nil, down
			})
			h := l.Begin(context.Background())
			for _, keys := range [][]string{{"solo"}, {"a", "b", "c"}} {
				_, errs := h.LoadAll(context.Background(), keys)
				if len(errs) != len(keys) {
					t.Fatalf("%v errs %v", keys, errs)
				}
				for i, err := range errs {
					if !errors.Is(err, down) || errors.Is(err, ErrNotFound) {
						t.Fatalf("%v key %d: %v", keys, i, err)
					}
				}
			}
		})
	})
}

func TestBatching(t *testing.T) {
	t.Run("Loads inside the Wait window share one Fetch, which runs exactly when Wait ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch, Wait: 10 * time.Millisecond})
			h := l.Begin(context.Background())
			var wg sync.WaitGroup
			for _, k := range []string{"a", "b", "a"} {
				wg.Go(func() { mustLoad(t, h, k) })
			}
			time.Sleep(10*time.Millisecond - time.Nanosecond)
			synctest.Wait()
			if n := len(rec.snapshot()); n != 0 {
				t.Fatalf("%d Fetch calls before Wait ended", n)
			}
			time.Sleep(time.Nanosecond)
			wg.Wait()
			calls := rec.snapshot()
			if len(calls) != 1 || len(calls[0].keys) != 2 {
				t.Fatalf("fetch calls %+v, want one call with a and b", calls)
			}
		})
	})

	t.Run("a full batch dispatches before Wait ends", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch, Wait: time.Hour, Capacity: 2})
			h := l.Begin(context.Background())
			start := time.Now()
			vals, errs := h.LoadAll(context.Background(), []string{"a", "b"})
			if errs != nil || vals[1] != "val:b" || time.Since(start) != 0 {
				t.Fatalf("vals %q errs %v after %v", vals, errs, time.Since(start))
			}
		})
	})

	t.Run("Wait < 0 dispatches every Load at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch, Wait: -1})
			h := l.Begin(context.Background())
			start := time.Now()
			mustLoad(t, h, "a")
			mustLoad(t, h, "b")
			if time.Since(start) != 0 || len(rec.snapshot()) != 2 {
				t.Fatalf("took %v with %d calls", time.Since(start), len(rec.snapshot()))
			}
		})
	})

	t.Run("a key loaded again in the same request is fetched once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch})
			h := l.Begin(context.Background())
			mustLoad(t, h, "k")
			mustLoad(t, h, "k")
			vals, _ := h.LoadAll(context.Background(), []string{"k", "j", "k"})
			if rec.fetchCounts()["k"] != 1 || vals[2] != "val:k" {
				t.Fatalf("k fetched %d times, vals %q", rec.fetchCounts()["k"], vals)
			}
		})
	})

	t.Run("Prime answers later Loads of its key without a Fetch, and a second Prime of the key changes nothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch})
			h := l.Begin(context.Background())
			h.Prime("k", "primed")
			h.Prime("k", "second prime ignored")
			if got := mustLoad(t, h, "k"); got != "primed" || len(rec.snapshot()) != 0 {
				t.Fatalf("Load %q with %d fetches", got, len(rec.snapshot()))
			}
		})
	})

	t.Run("a committer that completes a batch returns ctx.Err when its own ctx ends during Fetch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			l := New(Config[string, string]{Capacity: 1, Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				<-release
				return []string{"val:" + keys[0]}, nil
			}})
			h := l.Begin(context.Background())
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := h.Load(ctx, "k"); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Load: %v", err)
			}
			close(release)
		})
	})

	t.Run("LoadAll over 3 x Capacity keys keeps 3 Fetch calls in flight at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var inFlight, peak atomic.Int32
			l := New(Config[string, string]{Capacity: 4, Wait: time.Hour, Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				n := inFlight.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				time.Sleep(time.Millisecond)
				inFlight.Add(-1)
				vals := make([]string, len(keys))
				for i, k := range keys {
					vals[i] = "val:" + k
				}
				return vals, nil
			}})
			h := l.Begin(context.Background())
			keys := make([]string, 12)
			for i := range keys {
				keys[i] = fmt.Sprint(i)
			}
			vals, errs := h.LoadAll(context.Background(), keys)
			if errs != nil || vals[11] != "val:11" || peak.Load() != 3 {
				t.Fatalf("errs %v, last %q, peak in flight %d", errs, vals[11], peak.Load())
			}
		})
	})
}

func TestSpareBatch(t *testing.T) {
	t.Run("the first claim allocates its batch without a spare, and every rollover publishes the spare and leaves a fresh one", func(t *testing.T) {
		l := New(Config[string, string]{Fetch: echoFetch, Wait: time.Hour, Capacity: 2})
		req := l.Begin(context.Background()).req
		if req.cur.Load() != nil || req.spare.Load() != nil {
			t.Fatal("Begin allocated a batch")
		}
		for i := range 6 {
			spare := req.spare.Load()
			b, _ := req.claim(fmt.Sprint(i), 0)
			if i > 0 && i%2 == 0 && b != spare {
				t.Fatalf("claim %d rolled over to a batch other than the spare", i)
			}
			if next := req.spare.Load(); next == nil || next == req.cur.Load() {
				t.Fatalf("after claim %d the spare is %p and cur is %p", i, next, req.cur.Load())
			}
		}
	})
}

func waitPublished(t *testing.T, h Handle[string, string], key string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if found, _, _ := h.req.find(key, h.req.l.hash(key)); found != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was never published", key)
		}
		time.Sleep(10 * time.Microsecond)
	}
}

func TestInvalidate(t *testing.T) {
	ctx := context.Background()

	t.Run("a Load after Invalidate fetches the key again and gets the row written in between", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			rows := map[string]string{"k": "v1"}
			l := New(Config[string, string]{Fetch: func(ctx context.Context, keys []string) ([]string, []error) {
				rec.fetch(ctx, keys)
				vals := make([]string, len(keys))
				for i, k := range keys {
					vals[i] = rows[k]
				}
				return vals, nil
			}})
			h := l.Begin(ctx)
			before := mustLoad(t, h, "k")
			rows["k"] = "v2"
			h.Invalidate("k")
			if after := mustLoad(t, h, "k"); before != "v1" || after != "v2" || rec.fetchCounts()["k"] != 2 {
				t.Fatalf("Loads got %q then %q with %d fetches", before, after, rec.fetchCounts()["k"])
			}
		})
	})

	t.Run("Invalidate retries a key whose Load failed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			l := New(Config[string, string]{Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				calls++
				if calls == 1 {
					return nil, []error{errBadKey}
				}
				return []string{"val:" + keys[0]}, nil
			}})
			h := l.Begin(ctx)
			for range 2 {
				if _, err := h.Load(ctx, "k"); !errors.Is(err, errBadKey) {
					t.Fatalf("Load before Invalidate: %v", err)
				}
			}
			h.Invalidate("k")
			if got := mustLoad(t, h, "k"); got != "val:k" || calls != 2 {
				t.Fatalf("Load after Invalidate got %q with %d fetches", got, calls)
			}
		})
	})

	t.Run("Invalidate then Prime stores the Prime's value, and later Loads get it without a Fetch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch})
			h := l.Begin(ctx)
			mustLoad(t, h, "k")
			h.Invalidate("k")
			h.Prime("k", "written")
			if got := mustLoad(t, h, "k"); got != "written" || len(rec.snapshot()) != 1 {
				t.Fatalf("Load got %q with %d fetches", got, len(rec.snapshot()))
			}
		})
	})

	t.Run("two Invalidates of a key make the next Load fetch it once, and one of a key the request lacks does nothing", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch})
			h := l.Begin(ctx)
			h.Invalidate("k")
			mustLoad(t, h, "k")
			h.Invalidate("k")
			h.Invalidate("k")
			mustLoad(t, h, "k")
			mustLoad(t, h, "k")
			if n := rec.fetchCounts()["k"]; n != 2 {
				t.Fatalf("k fetched %d times", n)
			}
		})
	})

	t.Run("Invalidate of a key in a batch still collecting keys dispatches it at once, and Invalidate then Prime stores the Prime's value", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Wait: time.Hour})
		h := l.Begin(ctx)
		waiting := make(chan string)
		go func() { waiting <- mustLoad(t, h, "k") }()
		waitPublished(t, h, "k")
		h.Invalidate("k")
		select {
		case got := <-waiting:
			if got != "val:k" {
				t.Fatalf("the waiting Load got %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the batch Invalidate found still collecting keys never dispatched")
		}
		h.Prime("k", "written")
		if got := mustLoad(t, h, "k"); got != "written" || len(rec.snapshot()) != 1 {
			t.Fatalf("Load got %q with %d fetches", got, len(rec.snapshot()))
		}
	})
}

func TestAbandon(t *testing.T) {
	ctx := context.Background()

	t.Run("a Fetch whose only waiter left is cancelled, and the next Load of its key fetches it again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fetchStarted := make(chan struct{})
			var fetchErr error
			calls := 0
			l := New(Config[string, string]{Fetch: func(fetchCtx context.Context, keys []string) ([]string, []error) {
				calls++
				if calls == 1 {
					close(fetchStarted)
					<-fetchCtx.Done()
					fetchErr = fetchCtx.Err()
					return nil, []error{fetchErr}
				}
				return []string{"val:" + keys[0]}, nil
			}})
			h := l.Begin(ctx)
			loadCtx, cancel := context.WithCancel(ctx)
			go func() {
				<-fetchStarted
				cancel()
			}()
			if _, err := h.Load(loadCtx, "k"); !errors.Is(err, context.Canceled) {
				t.Fatalf("Load whose ctx ended: %v", err)
			}
			synctest.Wait()
			if got := mustLoad(t, h, "k"); got != "val:k" || calls != 2 || !errors.Is(fetchErr, context.Canceled) {
				t.Fatalf("next Load got %q after %d fetches, the first saw %v", got, calls, fetchErr)
			}
		})
	})

	t.Run("a Fetch keeps running for the callers still waiting when one leaves", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var fetchErr error
			l := New(Config[string, string]{Fetch: func(fetchCtx context.Context, keys []string) ([]string, []error) {
				<-release
				fetchErr = fetchCtx.Err()
				return []string{"val:" + keys[0]}, nil
			}})
			h := l.Begin(ctx)
			leaving, cancel := context.WithCancel(ctx)
			left := make(chan error)
			go func() {
				_, err := h.Load(leaving, "k")
				left <- err
			}()
			stayed := make(chan string)
			go func() { stayed <- mustLoad(t, h, "k") }()
			synctest.Wait()
			cancel()
			if err := <-left; !errors.Is(err, context.Canceled) {
				t.Fatalf("leaving Load: %v", err)
			}
			close(release)
			if got := <-stayed; got != "val:k" || fetchErr != nil {
				t.Fatalf("staying Load got %q, Fetch saw %v", got, fetchErr)
			}
		})
	})

	t.Run("a Load whose ctx ended before its batch dispatched skips Fetch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch})
			h := l.Begin(ctx)
			gone, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := h.Load(gone, "k"); !errors.Is(err, context.Canceled) {
				t.Fatalf("Load with an ended ctx: %v", err)
			}
			time.Sleep(time.Second)
			synctest.Wait()
			if n := len(rec.snapshot()); n != 0 {
				t.Fatalf("%d Fetch calls for a batch nobody waited on", n)
			}
		})
	})

	t.Run("a Prime after an abandoned Load stores its value", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch})
			h := l.Begin(ctx)
			gone, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := h.Load(gone, "k"); !errors.Is(err, context.Canceled) {
				t.Fatalf("Load with an ended ctx: %v", err)
			}
			h.Prime("k", "primed")
			if got := mustLoad(t, h, "k"); got != "primed" || len(rec.snapshot()) != 0 {
				t.Fatalf("Load after Prime got %q with %d fetches", got, len(rec.snapshot()))
			}
		})
	})

	t.Run("a LoadAll whose ctx ended leaves every batch, so each of their Fetch calls is skipped or cancelled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var completed atomic.Int32
			l := New(Config[string, string]{Capacity: 1, Fetch: func(fetchCtx context.Context, keys []string) ([]string, []error) {
				select {
				case <-fetchCtx.Done():
					return nil, []error{fetchCtx.Err()}
				case <-time.After(time.Hour):
					completed.Add(1)
					return []string{"val:" + keys[0]}, nil
				}
			}})
			h := l.Begin(ctx)
			gone, cancel := context.WithCancel(ctx)
			cancel()
			_, errs := h.LoadAll(gone, []string{"a", "b", "c"})
			for i, err := range errs {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("key %d: %v", i, err)
				}
			}
			time.Sleep(2 * time.Hour)
			synctest.Wait()
			if n := completed.Load(); n != 0 {
				t.Fatalf("%d Fetch calls ran to the end for batches nobody waited on", n)
			}
		})
	})

	t.Run("a LoadAll that panics hashing an unhashable key leaves no earlier key waiting, so no Fetch runs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var fetched atomic.Int32
			l := New(Config[any, string]{Fetch: func(_ context.Context, keys []any) ([]string, []error) {
				fetched.Add(1)
				return make([]string, len(keys)), nil
			}})
			h := l.Begin(ctx)
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("LoadAll of an unhashable key did not panic")
					}
				}()
				h.LoadAll(ctx, []any{1, []int{2}})
			}()
			time.Sleep(time.Second)
			synctest.Wait()
			if n := fetched.Load(); n != 0 {
				t.Fatalf("%d Fetch calls ran for the keys of a LoadAll that panicked", n)
			}
		})
	})
}

func TestMaxFetches(t *testing.T) {
	ctx := context.Background()

	t.Run("no more than MaxFetches Fetch calls run at once across requests", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var running, peak atomic.Int32
			l := New(Config[string, string]{Wait: -1, MaxFetches: 2, Fetch: func(_ context.Context, keys []string) ([]string, []error) {
				now := running.Add(1)
				for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
				}
				time.Sleep(time.Second)
				running.Add(-1)
				return []string{"val:" + keys[0]}, nil
			}})
			results := make(chan string, 6)
			for i := range 6 {
				h := l.Begin(ctx)
				go func() { results <- mustLoad(t, h, strconv.Itoa(i)) }()
			}
			got := make([]string, 0, 6)
			for range 6 {
				got = append(got, <-results)
			}
			slices.Sort(got)
			if want := []string{"val:0", "val:1", "val:2", "val:3", "val:4", "val:5"}; !slices.Equal(got, want) {
				t.Fatalf("results %q", got)
			}
			if n := peak.Load(); n != 2 {
				t.Fatalf("%d Fetch calls ran at once, want 2", n)
			}
		})
	})

	t.Run("a batch whose callers all leave while it waits for a place never calls Fetch, and the next Load of its key fetches it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var rec recorder
			l := New(Config[string, string]{Wait: -1, MaxFetches: 1, Fetch: func(fetchCtx context.Context, keys []string) ([]string, []error) {
				if keys[0] == "slow" {
					<-release
				}
				return rec.fetch(fetchCtx, keys)
			}})
			slow := make(chan string, 1)
			go func() { slow <- mustLoad(t, l.Begin(ctx), "slow") }()
			synctest.Wait()
			h := l.Begin(ctx)
			loadCtx, cancel := context.WithCancel(ctx)
			loadErr := make(chan error)
			go func() {
				_, err := h.Load(loadCtx, "queued")
				loadErr <- err
			}()
			synctest.Wait()
			cancel()
			if err := <-loadErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("the leaving Load got %v, want context.Canceled", err)
			}
			close(release)
			if got := <-slow; got != "val:slow" {
				t.Fatalf("the slow Load got %q", got)
			}
			synctest.Wait()
			if calls := rec.snapshot(); len(calls) != 1 || calls[0].keys[0] != "slow" {
				t.Fatalf("fetch calls %+v, want only the slow one", calls)
			}
			if got := mustLoad(t, h, "queued"); got != "val:queued" {
				t.Fatalf("the next Load got %q", got)
			}
		})
	})

	t.Run("a batch waiting for a place when its request ctx ends fails with the request ctx's error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var rec recorder
			l := New(Config[string, string]{Wait: -1, MaxFetches: 1, Fetch: func(fetchCtx context.Context, keys []string) ([]string, []error) {
				if keys[0] == "slow" {
					<-release
				}
				return rec.fetch(fetchCtx, keys)
			}})
			slow := make(chan string, 1)
			go func() { slow <- mustLoad(t, l.Begin(ctx), "slow") }()
			synctest.Wait()
			requestCtx, endRequest := context.WithCancel(ctx)
			h := l.Begin(requestCtx)
			loadErr := make(chan error)
			go func() {
				_, err := h.Load(ctx, "queued")
				loadErr <- err
			}()
			synctest.Wait()
			endRequest()
			if err := <-loadErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("the queued Load got %v, want context.Canceled", err)
			}
			close(release)
			if got := <-slow; got != "val:slow" {
				t.Fatalf("the slow Load got %q", got)
			}
			synctest.Wait()
			if calls := rec.snapshot(); len(calls) != 1 {
				t.Fatalf("fetch calls %+v, want only the slow one", calls)
			}
		})
	})
}
