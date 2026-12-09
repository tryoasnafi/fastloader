package fastloader

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
)

var errBadKey = errors.New("bad key")

type modelResult struct {
	val string
	err error
}

type modelRequest struct {
	name      string
	ctx       context.Context
	cancel    context.CancelFunc
	published map[string]modelResult
}

func referenceFetch(key string) modelResult {
	if key == "k7" {
		return modelResult{err: errBadKey}
	}
	return modelResult{val: "val:" + key}
}

func (req *modelRequest) load(key string) modelResult {
	if r, ok := req.published[key]; ok {
		return r
	}
	r := referenceFetch(key)
	if req.ctx.Err() != nil {
		r = modelResult{err: req.ctx.Err()}
	}
	req.published[key] = r
	return r
}

func (req *modelRequest) invalidate(key string) {
	delete(req.published, key)
}

func (req *modelRequest) prime(key, val string) {
	if _, ok := req.published[key]; !ok {
		req.published[key] = modelResult{val: val}
	}
}

func sameResult(got modelResult, want modelResult) bool {
	if want.err != nil {
		return errors.Is(got.err, want.err)
	}
	return got.err == nil && got.val == want.val
}

func FuzzLoaderOperations(f *testing.F) {
	f.Add([]byte{2, 1, 2, 1, 4, 3, 2, 3, 0, 5, 2, 3})
	f.Add([]byte{3, 7, 3, 7, 2, 7, 1, 2, 0, 2, 7})
	f.Add([]byte{2, 3, 0, 2, 3, 5, 3, 1, 2, 3, 5, 0, 1, 5})
	f.Add([]byte{2, 7, 6, 7, 2, 7, 4, 7, 6, 7, 4, 7, 2, 7, 1, 6, 7, 2, 7})
	f.Add([]byte{7, 3, 2, 3, 7, 3, 7, 4, 4, 4, 2, 4, 3, 7, 4, 5, 7, 5})
	f.Fuzz(func(t *testing.T, ops []byte) {
		synctest.Test(t, func(t *testing.T) {
			var active, wrongCtx string
			l := New(Config[string, string]{Capacity: 2, Fetch: func(ctx context.Context, keys []string) ([]string, []error) {
				if tagOf(ctx) != active {
					wrongCtx = fmt.Sprintf("Fetch(%q) under %q while %q loaded", keys, tagOf(ctx), active)
				}
				vals, errs := make([]string, len(keys)), make([]error, len(keys))
				for i, k := range keys {
					r := referenceFetch(k)
					vals[i], errs[i] = r.val, r.err
				}
				return vals, errs
			}})
			requests := 0
			begin := func() (*modelRequest, Handle[string, string]) {
				requests++
				req := &modelRequest{name: fmt.Sprint("r", requests), published: map[string]modelResult{}}
				req.ctx, req.cancel = context.WithCancel(requestCtx(req.name))
				return req, l.Begin(req.ctx)
			}
			cur, h := begin()
			var prev *modelRequest
			var prevHandle Handle[string, string]
			arg := func(i int) string { return fmt.Sprint("k", int(ops[i%len(ops)])%20) }
			load := func(i int, req *modelRequest, h Handle[string, string], key string) {
				active = req.name
				v, err := h.Load(context.Background(), key)
				if want := req.load(key); !sameResult(modelResult{v, err}, want) {
					t.Fatalf("op %d %s Load(%s) = %q %v, want %q %v", i, req.name, key, v, err, want.val, want.err)
				}
			}
			for i := 0; i < len(ops); i++ {
				switch ops[i] % 8 {
				case 0:
					prev, prevHandle = cur, h
					cur, h = begin()
				case 1:
					cur.cancel()
				case 2:
					i++
					load(i, cur, h, arg(i))
				case 3:
					keys := []string{arg(i + 1), arg(i + 2), arg(i + 3)}[:1+int(ops[i]/6)%3]
					i += len(keys)
					active = cur.name
					vals, errs := h.LoadAll(context.Background(), keys)
					for j, key := range keys {
						var err error
						if errs != nil {
							err = errs[j]
						}
						if want := cur.load(key); !sameResult(modelResult{vals[j], err}, want) {
							t.Fatalf("op %d LoadAll %q key %d = %q %v, want %q %v", i, keys, j, vals[j], err, want.val, want.err)
						}
					}
				case 4:
					i++
					key := arg(i)
					h.Prime(key, "primed:"+key)
					cur.prime(key, "primed:"+key)
				case 5:
					if prev == nil {
						continue
					}
					load(i, prev, prevHandle, "k0")
					prevHandle.Prime("k1", "primed:k1")
					prev.prime("k1", "primed:k1")
				case 6:
					i++
					h.Invalidate(arg(i))
					cur.invalidate(arg(i))
				case 7:
					i++
					key := arg(i)
					gone, cancel := context.WithCancel(context.Background())
					cancel()
					active = cur.name
					v, err := h.Load(gone, key)
					want, ok := cur.published[key]
					if !ok {
						want = modelResult{err: context.Canceled}
					}
					if !sameResult(modelResult{v, err}, want) {
						t.Fatalf("op %d Load(%s) after its ctx ended = %q %v, want %q %v", i, key, v, err, want.val, want.err)
					}
				}
				if wrongCtx != "" {
					t.Fatal(wrongCtx)
				}
			}
		})
	})
}
