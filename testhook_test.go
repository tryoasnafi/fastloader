//go:build fastloader_testhook

package fastloader

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tryoasnafi/fastloader/internal/word"
)

func pauseOnce(t *testing.T, site hookSite) (paused <-chan struct{}, resume chan<- struct{}) {
	t.Helper()
	p, r := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	hook := func() {
		if armed.CompareAndSwap(true, false) {
			close(p)
			<-r
		}
	}
	hooks[site].Store(&hook)
	t.Cleanup(func() { hooks[site].Store(nil) })
	return p, r
}

func TestForcedInterleavings(t *testing.T) {
	t.Run("two first Loads of a key that claim slots in different batches send it to Fetch once", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 1})
		h := l.Begin(context.Background())
		paused, resume := pauseOnce(t, siteLeafCAS)
		loser := make(chan string)
		go func() { loser <- mustLoad(t, h, "k") }()
		<-paused
		loserBatch := h.req.cur.Load()
		if got := mustLoad(t, h, "k"); got != "val:k" {
			t.Fatalf("winner got %q", got)
		}
		close(resume)
		if got := <-loser; got != "val:k" {
			t.Fatalf("loser got %q", got)
		}
		<-loserBatch.done
		if n := rec.fetchCounts()["k"]; n != 1 {
			t.Fatalf("k reached Fetch %d times in calls %+v", n, rec.snapshot())
		}
	})

	t.Run("under Wait < 0, two first Loads of a key send it to Fetch once, and the loser's batch of one dead slot skips Fetch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch, Wait: -1})
			h := l.Begin(context.Background())
			paused, resume := pauseOnce(t, siteLeafCAS)
			loser := make(chan string)
			go func() { loser <- mustLoad(t, h, "k") }()
			<-paused
			if got := mustLoad(t, h, "k"); got != "val:k" {
				t.Fatalf("winner got %q", got)
			}
			close(resume)
			if got := <-loser; got != "val:k" {
				t.Fatalf("loser got %q", got)
			}
			synctest.Wait()
			if calls := rec.snapshot(); len(calls) != 1 || len(calls[0].keys) != 1 {
				t.Fatalf("fetch calls %+v, want one call with k", calls)
			}
		})
	})

	t.Run("a Load that saw a cell empty loses the leaf CAS to a Load of the same key and waits on the winner", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 1})
		h := l.Begin(context.Background())
		paused, resume := pauseOnce(t, siteLeafEmpty)
		loser := make(chan string)
		go func() { loser <- mustLoad(t, h, "k") }()
		<-paused
		loserBatch := h.req.cur.Load()
		if got := mustLoad(t, h, "k"); got != "val:k" {
			t.Fatalf("winner got %q", got)
		}
		close(resume)
		if got := <-loser; got != "val:k" {
			t.Fatalf("loser got %q", got)
		}
		<-loserBatch.done
		if n := rec.fetchCounts()["k"]; n != 1 {
			t.Fatalf("k reached Fetch %d times in calls %+v", n, rec.snapshot())
		}
	})

	t.Run("a Load that loses the leaf CAS in a slot past the first word of its batch's dead-slot set marks that slot dead, and Fetch gets the key once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 2 * slotsPerWord, Wait: time.Second})
			h := l.Begin(context.Background())
			filled := make([]string, slotsPerWord)
			for i := range filled {
				filled[i] = "p" + strconv.Itoa(i)
			}
			prefill := make(chan []error)
			go func() {
				_, errs := h.LoadAll(context.Background(), filled)
				prefill <- errs
			}()
			synctest.Wait()
			paused, resume := pauseOnce(t, siteLeafCAS)
			loser := make(chan string)
			go func() { loser <- mustLoad(t, h, "k") }()
			<-paused
			b := h.req.cur.Load()
			winner := make(chan string)
			go func() { winner <- mustLoad(t, h, "k") }()
			synctest.Wait()
			close(resume)
			if lost, won := <-loser, <-winner; lost != "val:k" || won != "val:k" {
				t.Fatalf("loser got %q, winner got %q", lost, won)
			}
			if errs := <-prefill; errs != nil {
				t.Fatalf("prefill errs %v", errs)
			}
			if dead := b.dead.Load(); dead == nil || !dead.has(slotsPerWord) {
				t.Fatalf("slot %d is not dead", slotsPerWord)
			}
			if calls := rec.snapshot(); len(calls) != 1 || len(calls[0].keys) != slotsPerWord+1 || rec.fetchCounts()["k"] != 1 {
				t.Fatalf("fetch calls %+v, want one call with every prefilled key and k once", calls)
			}
		})
	})

	t.Run("a timer that seals a batch with an uncommitted claim leaves dispatch to the last committer", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Wait: time.Millisecond})
		h := l.Begin(context.Background())
		paused, resume := pauseOnce(t, siteLeafCAS)
		result := make(chan string)
		go func() { result <- mustLoad(t, h, "k") }()
		<-paused
		b := h.req.cur.Load()
		deadline := time.Now().Add(5 * time.Second)
		for b.state.Load()&word.SealedBit == 0 {
			if time.Now().After(deadline) {
				t.Fatal("timer never sealed the batch")
			}
			time.Sleep(100 * time.Microsecond)
		}
		select {
		case <-b.done:
			t.Fatal("batch executed before its only claim committed")
		default:
		}
		close(resume)
		if got := <-result; got != "val:k" || len(rec.snapshot()) != 1 {
			t.Fatalf("Load %q with %d fetches", got, len(rec.snapshot()))
		}
	})

	t.Run("a claimer holding the spare sends its sibling to spin and allocate, and its batch is never published", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Wait: 20 * time.Millisecond})
		h := l.Begin(context.Background())
		mustLoad(t, h, "x")
		sealed, held := h.req.cur.Load(), h.req.spare.Load()
		var rollovers atomic.Int32
		count := func() { rollovers.Add(1) }
		hooks[siteRollover].Store(&count)
		t.Cleanup(func() { hooks[siteRollover].Store(nil) })
		paused, resume := pauseOnce(t, siteHoldingSpare)
		results := make(chan string, 2)
		go func() { results <- mustLoad(t, h, "a") }()
		<-paused
		go func() { results <- mustLoad(t, h, "b") }()
		deadline := time.Now().Add(5 * time.Second)
		for h.req.cur.Load() == sealed {
			if time.Now().After(deadline) {
				t.Fatal("sibling never published its own batch")
			}
			time.Sleep(10 * time.Microsecond)
		}
		if n := rollovers.Load(); n != spareSpinLimit+2 {
			t.Fatalf("%d rollovers before the sibling published, want 1 by the holder and %d by the sibling", n, spareSpinLimit+1)
		}
		close(resume)
		got := []string{<-results, <-results}
		slices.Sort(got)
		if got[0] != "val:a" || got[1] != "val:b" {
			t.Fatalf("results %q", got)
		}
		if calls := rec.snapshot(); len(calls) != 2 || len(calls[1].keys) != 2 {
			t.Fatalf("fetch calls %+v, want x, then a and b in one", calls)
		}
		if h.req.cur.Load() == held {
			t.Fatal("the held spare was published after its holder lost the CAS")
		}
		select {
		case <-held.done:
			t.Fatal("the held spare executed")
		default:
		}
	})

	t.Run("a Load that loses the child CAS descends into the winner's node, and every key stays found", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Wait: 20 * time.Millisecond})
		h := l.Begin(context.Background())
		sameHash := func(any) uint64 { return 0 }
		hashOverride.Store(&sameHash)
		t.Cleanup(func() { hashOverride.Store(nil) })
		mustLoad(t, h, "a")
		paused, resume := pauseOnce(t, siteChildCAS)
		results := make(chan string, 2)
		go func() { results <- mustLoad(t, h, "b") }()
		<-paused
		go func() { results <- mustLoad(t, h, "c") }()
		deadline := time.Now().Add(5 * time.Second)
		for h.req.root[0].child.Load() == nil {
			if time.Now().After(deadline) {
				t.Fatal("c never published a child node")
			}
			time.Sleep(10 * time.Microsecond)
		}
		won := h.req.root[0].child.Load()
		close(resume)
		got := []string{<-results, <-results}
		slices.Sort(got)
		if got[0] != "val:b" || got[1] != "val:c" {
			t.Fatalf("results %q", got)
		}
		if h.req.root[0].child.Load() != won {
			t.Fatal("the loser of the child CAS replaced the winner's node")
		}
		for _, k := range []string{"a", "b", "c"} {
			if found, _, _ := h.req.find(k, 0); found == nil || found.key != k {
				t.Fatalf("%s is no longer found", k)
			}
			if n := rec.fetchCounts()[k]; n != 1 {
				t.Fatalf("%s reached Fetch %d times", k, n)
			}
		}
	})

	t.Run("a claimer that loses a chunk's CAS writes its leaf into the winner's chunk, so both keys reach Fetch", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: inlineSlots + 2, Wait: time.Hour})
		h := l.Begin(context.Background())
		inline := make([]string, inlineSlots)
		for i := range inline {
			inline[i] = fmt.Sprint("k", i)
		}
		go h.LoadAll(context.Background(), inline)
		deadline := time.Now().Add(5 * time.Second)
		for {
			if b := h.req.cur.Load(); b != nil {
				if _, _, claimed := word.Unpack(b.state.Load()); claimed == inlineSlots {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("LoadAll never claimed the inline slots")
			}
			time.Sleep(10 * time.Microsecond)
		}
		b := h.req.cur.Load()
		paused, resume := pauseOnce(t, siteChunkCAS)
		results := make(chan string, 2)
		go func() { results <- mustLoad(t, h, "a") }()
		<-paused
		go func() { results <- mustLoad(t, h, "b") }()
		for b.chunks[0].Load() == nil {
			if time.Now().After(deadline) {
				t.Fatal("b never published its chunk")
			}
			time.Sleep(10 * time.Microsecond)
		}
		won := b.chunks[0].Load()
		close(resume)
		got := []string{<-results, <-results}
		slices.Sort(got)
		if got[0] != "val:a" || got[1] != "val:b" {
			t.Fatalf("results %q", got)
		}
		if b.chunks[0].Load() != won {
			t.Fatal("the loser of the chunk CAS replaced the winner's chunk")
		}
		for _, k := range append(inline, "a", "b") {
			if n := rec.fetchCounts()[k]; n != 1 {
				t.Fatalf("%s reached Fetch %d times", k, n)
			}
		}
	})

	t.Run("a Load that an Invalidate overtakes between its find and its insert marks its slot dead and fetches the key in a new batch", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 2, Wait: time.Hour})
		h := l.Begin(context.Background())
		paused, resume := pauseOnce(t, siteLeafCAS)
		results := make(chan string, 3)
		go func() { results <- mustLoad(t, h, "k") }()
		<-paused
		overtaken := h.req.cur.Load()
		go func() { results <- mustLoad(t, h, "k") }()
		waitPublished(t, h, "k")
		h.Invalidate("k")
		close(resume)
		if got := <-results; got != "val:k" {
			t.Fatalf("the Load that published k got %q", got)
		}
		if calls := rec.snapshot(); len(calls) != 1 || !slices.Equal(calls[0].keys, []string{"k"}) {
			t.Fatalf("fetch calls %+v, want the overtaken batch to send k once", calls)
		}
		if dead := overtaken.dead.Load(); dead == nil || !dead.has(0) {
			t.Fatal("the overtaken Load's slot is not dead")
		}
		go func() { results <- mustLoad(t, h, "j") }()
		got := []string{<-results, <-results}
		slices.Sort(got)
		if !slices.Equal(got, []string{"val:j", "val:k"}) {
			t.Fatalf("results %q", got)
		}
		if calls := rec.snapshot(); len(calls) != 2 || !slices.Equal(slices.Sorted(slices.Values(calls[1].keys)), []string{"j", "k"}) {
			t.Fatalf("fetch calls %+v, want k, then j and k", calls)
		}
	})

	t.Run("a Prime that an Invalidate overtakes between its find and its insert finds the key again and stores its value", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 1})
		h := l.Begin(context.Background())
		paused, resume := pauseOnce(t, siteLeafCAS)
		primed := make(chan struct{})
		go func() {
			h.Prime("k", "primed")
			close(primed)
		}()
		<-paused
		if got := mustLoad(t, h, "k"); got != "val:k" {
			t.Fatalf("Load before Invalidate got %q", got)
		}
		h.Invalidate("k")
		close(resume)
		<-primed
		if got := mustLoad(t, h, "k"); got != "primed" || len(rec.snapshot()) != 1 {
			t.Fatalf("Load after Prime got %q with %d fetches", got, len(rec.snapshot()))
		}
	})

	t.Run("a Load that loses the CAS on a marker to a Load of the same key waits on the winner, and its batch of one dead slot skips Fetch", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 1})
		h := l.Begin(context.Background())
		mustLoad(t, h, "k")
		h.Invalidate("k")
		paused, resume := pauseOnce(t, siteMarkerSeen)
		loser := make(chan string)
		go func() { loser <- mustLoad(t, h, "k") }()
		<-paused
		loserBatch := h.req.cur.Load()
		if got := mustLoad(t, h, "k"); got != "val:k" {
			t.Fatalf("winner got %q", got)
		}
		close(resume)
		if got := <-loser; got != "val:k" {
			t.Fatalf("loser got %q", got)
		}
		<-loserBatch.done
		if n := rec.fetchCounts()["k"]; n != 2 {
			t.Fatalf("k reached Fetch %d times in calls %+v", n, rec.snapshot())
		}
	})

	t.Run("under Wait < 0, a Load that an Invalidate overtakes between its find and its insert starts over, and its batch of one dead slot skips Fetch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var rec recorder
			l := New(Config[string, string]{Fetch: rec.fetch, Wait: -1})
			h := l.Begin(context.Background())
			paused, resume := pauseOnce(t, siteLeafCAS)
			overtaken := make(chan string)
			go func() { overtaken <- mustLoad(t, h, "k") }()
			<-paused
			if got := mustLoad(t, h, "k"); got != "val:k" {
				t.Fatalf("first Load got %q", got)
			}
			h.Invalidate("k")
			close(resume)
			if got := <-overtaken; got != "val:k" {
				t.Fatalf("overtaken Load got %q", got)
			}
			synctest.Wait()
			if calls := rec.snapshot(); len(calls) != 2 || len(calls[0].keys) != 1 || len(calls[1].keys) != 1 {
				t.Fatalf("fetch calls %+v, want two calls with k", calls)
			}
		})
	})

	t.Run("a caller that leaves after execute checked its batch, but before execute set runningBit, makes execute skip Fetch", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 1})
		h := l.Begin(context.Background())
		paused, resume := pauseOnce(t, siteRunningBit)
		ctx, cancel := context.WithCancel(context.Background())
		loadErr := make(chan error)
		go func() {
			_, err := h.Load(ctx, "k")
			loadErr <- err
		}()
		<-paused
		b := h.req.cur.Load()
		cancel()
		if err := <-loadErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("the leaving Load got %v, want context.Canceled", err)
		}
		close(resume)
		<-b.done
		if calls := rec.snapshot(); len(calls) != 0 {
			t.Fatalf("fetch calls %+v for a batch nobody waited on", calls)
		}
		if got := mustLoad(t, h, "k"); got != "val:k" {
			t.Fatalf("the next Load got %q", got)
		}
	})

	t.Run("a caller that leaves after execute set finishedBit leaves the batch's result to the next Load", func(t *testing.T) {
		var rec recorder
		l := New(Config[string, string]{Fetch: rec.fetch, Capacity: 1})
		h := l.Begin(context.Background())
		paused, resume := pauseOnce(t, siteCloseDone)
		ctx, cancel := context.WithCancel(context.Background())
		loadErr := make(chan error)
		go func() {
			_, err := h.Load(ctx, "k")
			loadErr <- err
		}()
		<-paused
		b := h.req.cur.Load()
		cancel()
		if err := <-loadErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("the leaving Load got %v, want context.Canceled", err)
		}
		close(resume)
		<-b.done
		if b.abandoned() {
			t.Fatal("a leave after finishedBit abandoned the batch")
		}
		if got := mustLoad(t, h, "k"); got != "val:k" {
			t.Fatalf("the next Load got %q", got)
		}
		if n := len(rec.snapshot()); n != 1 {
			t.Fatalf("%d fetch calls, want the next Load to reuse the first result", n)
		}
	})
}

func TestReplayTraces(t *testing.T) {
	t.Run("every behaviour exported from Loader.tla leaves the Go Loader in the spec's state after each step", func(t *testing.T) {
		paths, err := filepath.Glob("testdata/loader-traces/*.json.gz")
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) == 0 {
			if os.Getenv("FASTLOADER_REQUIRE_TRACES") != "" {
				t.Fatal("no traces in testdata/loader-traces: run scripts/loader_traces.sh")
			}
			t.Skip("no traces in testdata/loader-traces: run scripts/loader_traces.sh")
		}
		for _, path := range paths {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			z, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			var dump struct {
				Counterexample struct {
					Action [][3]json.RawMessage `json:"action"`
				} `json:"counterexample"`
			}
			err = errors.Join(json.NewDecoder(z).Decode(&dump), f.Close())
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			tr := specTrace{Name: strings.TrimSuffix(filepath.Base(path), ".json.gz")}
			for i, action := range dump.Counterexample.Action {
				var before, after [2]json.RawMessage
				var taken struct {
					Name    string `json:"name"`
					Context struct {
						Self string `json:"self"`
					} `json:"context"`
				}
				for _, part := range []struct {
					raw  json.RawMessage
					into any
				}{{action[0], &before}, {action[1], &taken}, {action[2], &after}} {
					if err := json.Unmarshal(part.raw, part.into); err != nil {
						t.Fatalf("%s step %d: %v", path, i+1, err)
					}
				}
				var state specState
				if err := json.Unmarshal(after[1], &state); err != nil {
					t.Fatalf("%s step %d: %v", path, i+1, err)
				}
				if i == 0 {
					if err := json.Unmarshal(before[1], &tr.Init); err != nil {
						t.Fatalf("%s: %v", path, err)
					}
				}
				proc := taken.Context.Self
				if proc == "" {
					pcBefore := tr.Init.PC
					if i > 0 {
						pcBefore = tr.Steps[i-1].State.PC
					}
					var atLabel []string
					for p, label := range pcBefore {
						if label == taken.Name {
							atLabel = append(atLabel, p)
						}
					}
					if len(atLabel) != 1 {
						t.Fatalf("%s step %d: cannot tell which of %q took %s", path, i+1, atLabel, taken.Name)
					}
					proc = atLabel[0]
				}
				tr.Steps = append(tr.Steps, specStep{Proc: proc, Label: taken.Name, State: state})
			}
			t.Run(tr.Name, func(t *testing.T) { newReplay(t, &tr).run() })
		}
	})
}

type specTrace struct {
	Name  string
	Init  specState
	Steps []specStep
}

type specSetup struct {
	Calls    map[string]specCall `json:"calls"`
	Hash     map[string]uint64   `json:"hash"`
	Capacity int                 `json:"capacity"`
}

type specCall struct {
	Op     string   `json:"op"`
	Keys   []string `json:"keys"`
	Leaves bool     `json:"leaves"`
}

type specStep struct {
	Proc  string
	Label string
	State specState
}

type specState struct {
	Rq       specRequest           `json:"rq"`
	Nodes    []map[string]specCell `json:"nodes"`
	Setup    specSetup             `json:"setup"`
	Batches  []specBatch           `json:"batches"`
	FetchLog []specFetch           `json:"fetchLog"`
	PC       map[string]string     `json:"pc"`
	Results  map[string][]string   `json:"results"`
	W        map[string]int        `json:"w"`
	Refs     map[string][][2]int   `json:"refs"`
}

type specRequest struct {
	Cur   int `json:"cur"`
	Spare int `json:"spare"`
}

type specCell struct {
	Leaf  [2]int `json:"leaf"`
	Child int    `json:"child"`
}

type specBatch struct {
	Installed  bool              `json:"installed"`
	Sealed     bool              `json:"sealed"`
	Written    int               `json:"written"`
	Claimed    int               `json:"claimed"`
	Keys       map[string]string `json:"keys"`
	Dead       []int             `json:"dead"`
	Fired      bool              `json:"fired"`
	Done       bool              `json:"done"`
	Prime      bool              `json:"prime"`
	Marker     bool              `json:"marker"`
	Dispatches int               `json:"dispatches"`
	Waiters    int               `json:"waiters"`
	Abandoned  bool              `json:"abandoned"`
	Started    bool              `json:"started"`
	Cancelled  bool              `json:"cancelled"`
}

type specFetch struct {
	Count map[string]int `json:"count"`
}

var specLabelAtSite = map[hookSite]string{
	siteFind: "Find", siteClaim: "Claim", siteRollover: "Rollover", siteLeafCAS: "LeafCAS",
	siteChildCAS: "ChildCAS", siteDeadSlot: "DeadSlot", siteCommit: "Commit",
	siteWaitAll: "WaitAll", sitePrimeDrop: "PrimeDrop", siteSeal: "Seal", siteInvalidate: "Invalidate",
	siteJoin: "Join",
}

const (
	stopCallReturned = "the call returned"
	stopFinished     = "finished"
)

type actor struct {
	name     string
	at       string
	resume   chan struct{}
	finished chan struct{}
	results  []string
	ctx      context.Context
	cancel   context.CancelFunc
}

type arrival struct {
	a    *actor
	site string
}

type replay struct {
	t       *testing.T
	tr      *specTrace
	l       *Loader[string, string]
	h       Handle[string, string]
	rec     *recorder
	arrived chan arrival
	running *actor
	free    atomic.Bool
	actors  map[string]*actor
	timers  map[*batch[string, string]]func()
	batches map[int]*results[string, string]
	batchOf map[*results[string, string]]*batch[string, string]
	markers map[int]*leaf[string, string]
	nodes   map[int]*node[string, string]
	async   bool
	execs   chan execArrival
	parked  map[*batch[string, string]]execArrival
	fetchOf map[int]int
}

type execArrival struct {
	b      *batch[string, string]
	site   hookSite
	resume chan struct{}
}

func newReplay(t *testing.T, tr *specTrace) *replay {
	r := &replay{
		t: t, tr: tr, rec: &recorder{}, arrived: make(chan arrival), actors: map[string]*actor{},
		timers: map[*batch[string, string]]func(){}, batches: map[int]*results[string, string]{},
		batchOf: map[*results[string, string]]*batch[string, string]{},
		markers: map[int]*leaf[string, string]{},
		nodes:   map[int]*node[string, string]{},
		execs:   make(chan execArrival), parked: map[*batch[string, string]]execArrival{},
		fetchOf: map[int]int{},
	}
	for _, call := range tr.Init.Setup.Calls {
		r.async = r.async || call.Leaves
	}
	r.l = New(Config[string, string]{Fetch: r.rec.fetch, Wait: time.Hour, Capacity: tr.Init.Setup.Capacity})
	r.h = r.l.Begin(context.Background())
	r.nodes[1] = &r.h.req.root
	noSpareSpins := 0
	spareSpinOverride.Store(&noSpareSpins)
	specHash := func(key any) uint64 { return tr.Init.Setup.Hash[key.(string)] }
	hashOverride.Store(&specHash)
	recordTimer := func(b any, fire func()) { r.timers[b.(*batch[string, string])] = fire }
	timerHook.Store(&recordTimer)
	for site, label := range specLabelAtSite {
		stop := func() { r.pause(label) }
		hooks[site].Store(&stop)
	}
	if r.async {
		stopExecute := func(site hookSite, b any) {
			if r.free.Load() {
				return
			}
			resume := make(chan struct{})
			r.execs <- execArrival{b.(*batch[string, string]), site, resume}
			<-resume
		}
		executeHook.Store(&stopExecute)
	}
	t.Cleanup(func() {
		spareSpinOverride.Store(nil)
		hashOverride.Store(nil)
		timerHook.Store(nil)
		executeHook.Store(nil)
		for site := range specLabelAtSite {
			hooks[site].Store(nil)
		}
	})
	return r
}

func (r *replay) pause(site string) {
	if r.free.Load() {
		return
	}
	a := r.running
	r.arrived <- arrival{a, site}
	<-a.resume
}

func (r *replay) await(a *actor, what string) string {
	select {
	case arr := <-r.arrived:
		if arr.a != a {
			r.t.Fatalf("%s: %s stopped at %s while %s was running", what, arr.a.name, arr.site, a.name)
		}
		return arr.site
	case <-time.After(5 * time.Second):
		r.t.Fatalf("%s: %s never reached its next step", what, a.name)
		return ""
	}
}

func (r *replay) start(name string) *actor {
	a := &actor{name: name, resume: make(chan struct{}), finished: make(chan struct{})}
	a.ctx, a.cancel = context.WithCancel(context.Background())
	r.actors[name] = a
	r.running = a
	call := r.tr.Init.Setup.Calls[name]
	go func() {
		defer close(a.finished)
		var got []string
		switch call.Op {
		case "load":
			v, err := r.h.Load(a.ctx, call.Keys[0])
			got = []string{outcome(v, err)}
		case "loadall":
			vals, errs := r.h.LoadAll(a.ctx, call.Keys)
			for i, v := range vals {
				var err error
				if errs != nil {
					err = errs[i]
				}
				got = append(got, outcome(v, err))
			}
		case "prime":
			r.h.Prime(call.Keys[0], "val:"+call.Keys[0])
		case "invalidate":
			r.h.Invalidate(call.Keys[0])
		}
		a.results = got
		r.pause(stopCallReturned)
	}()
	a.at = r.await(a, "starting "+name)
	return a
}

func outcome(v string, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	return v
}

func (r *replay) run() {
	prev := &r.tr.Init
	for i := range r.tr.Steps {
		step := &r.tr.Steps[i]
		what := fmt.Sprintf("step %d, %s %s", i+1, step.Proc, step.Label)
		site := step.Label
		if step.Label == "WaitAll" && prev.W[step.Proc] > len(prev.Refs[step.Proc]) {
			site = stopCallReturned
		}
		if step.Proc == "timer" {
			r.backgroundStep(prev, &step.State, what)
		} else {
			a := r.actors[step.Proc]
			if a == nil {
				a = r.start(step.Proc)
			}
			if a.at != site {
				r.t.Fatalf("%s: the spec starts this step at %s, but Go's %s is stopped at %s", what, site, a.name, a.at)
			}
			if got, had := step.State.Results[a.name], prev.Results[a.name]; len(got) > len(had) && got[len(got)-1] == specCtxErr {
				a.cancel()
			}
			r.running = a
			a.resume <- struct{}{}
			if site != stopCallReturned {
				a.at = r.await(a, what)
			} else {
				select {
				case <-a.finished:
					a.at = stopFinished
				case <-time.After(5 * time.Second):
					r.t.Fatalf("%s: %s never returned", what, a.name)
				}
			}
		}
		deadline := time.Now().Add(5 * time.Second)
		for len(r.rec.snapshot()) < len(step.State.FetchLog) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Microsecond)
		}
		for x, sb := range step.State.Batches {
			if gr := r.batches[x+1]; sb.Done && gr != nil {
				select {
				case <-gr.done:
				case <-time.After(time.Until(deadline)):
				}
			}
		}
		if err := r.compare(&step.State); err != nil {
			r.t.Fatalf("%s: %v", what, err)
		}
		prev = &step.State
	}
	for name, call := range r.tr.Init.Setup.Calls {
		if a, want := r.actors[name], prev.Results[name]; call.Op != "prime" && call.Op != "invalidate" && prev.PC[name] == "Done" && fmt.Sprint(a.results) != fmt.Sprint(want) {
			r.t.Fatalf("%s returned %q, spec %q", name, a.results, want)
		}
	}
	r.l.wait = time.Millisecond
	timerHook.Store(nil)
	r.free.Store(true)
	for _, ea := range r.parked {
		close(ea.resume)
	}
	clear(r.parked)
	for _, fire := range r.timers {
		fire()
	}
	for _, a := range r.actors {
		if a.at != stopFinished {
			a.resume <- struct{}{}
		}
	}
	for _, a := range r.actors {
		for running := true; running; {
			select {
			case <-a.finished:
				running = false
			case ea := <-r.execs:
				close(ea.resume)
			case <-time.After(5 * time.Second):
				r.t.Fatalf("%s never finished after the trace ended", a.name)
			}
		}
	}
}

// specCtxErr is what Loader.tla records for a caller whose ctx ended while it waited.
const specCtxErr = "error: context canceled"

// backgroundStep runs a step of the spec's timer process: a timer fires, or a batch's execute
// starts or finishes.
func (r *replay) backgroundStep(prev, st *specState, what string) {
	for x, sb := range st.Batches {
		var was specBatch
		if x < len(prev.Batches) {
			was = prev.Batches[x]
		}
		gr := r.batches[x+1]
		gb := r.batchOf[gr]
		switch {
		case sb.Fired && !was.Fired:
			fire, ok := r.timers[gb]
			if gb == nil || !ok {
				r.t.Fatalf("%s: the spec fires batch %d's timer, which Go never armed", what, x+1)
			}
			delete(r.timers, gb)
			if !r.async {
				fire()
				continue
			}
			// onTimer runs execute when its seal dispatches, and execute stops at siteStart.
			fired := make(chan struct{})
			go func() {
				fire()
				close(fired)
			}()
			if sb.Dispatches > was.Dispatches {
				r.waitParked(gb, siteStart, what)
				continue
			}
			select {
			case <-fired:
			case <-time.After(5 * time.Second):
				r.t.Fatalf("%s: batch %d's timer never returned", what, x+1)
			}
		case sb.Started && !was.Started:
			r.resumeExecute(gb, siteStart, what)
			r.waitParked(gb, siteFinish, what)
			r.fetchOf[x+1] = len(st.FetchLog) - 1
		case sb.Done && !was.Done && was.Started:
			r.resumeExecute(gb, siteFinish, what)
		case sb.Done && !was.Done && gb != nil:
			r.resumeExecute(gb, siteStart, what)
		}
	}
}

// waitParked returns once gb's execute goroutine is stopped at site.
func (r *replay) waitParked(gb *batch[string, string], site hookSite, what string) {
	deadline := time.After(5 * time.Second)
	for {
		if ea, ok := r.parked[gb]; ok {
			if ea.site != site {
				r.t.Fatalf("%s: a batch's execute is stopped at %s, the spec's step needs it at %s",
					what, siteName(ea.site), siteName(site))
			}
			return
		}
		select {
		case ea := <-r.execs:
			r.parked[ea.b] = ea
		case <-deadline:
			r.t.Fatalf("%s: a batch's execute never reached %s", what, siteName(site))
		}
	}
}

func (r *replay) resumeExecute(gb *batch[string, string], site hookSite, what string) {
	r.waitParked(gb, site, what)
	ea := r.parked[gb]
	delete(r.parked, gb)
	close(ea.resume)
}

func siteName(site hookSite) string {
	if site == siteStart {
		return "the start of execute"
	}
	return "the return of Fetch"
}

func (r *replay) compare(st *specState) error {
	req := r.h.req
	if err := r.bindBatch(st.Rq.Cur, req.cur.Load(), "cur"); err != nil {
		return err
	}
	if err := r.bindBatch(st.Rq.Spare, req.spare.Load(), "spare"); err != nil {
		return err
	}
	for nd, cells := range st.Nodes {
		gn := r.nodes[nd+1]
		if gn == nil {
			return fmt.Errorf("spec node %d hangs under no cell Go has", nd+1)
		}
		for x := range gn {
			want, c := cells[strconv.Itoa(x)], &gn[x]
			where := fmt.Sprintf("node %d cell %d", nd+1, x)
			lf := c.leaf.Load()
			switch {
			case want.Leaf[0] == 0 && lf != nil:
				return fmt.Errorf("%s holds a leaf for %q, spec none", where, lf.key)
			case want.Leaf[0] != 0 && lf == nil:
				return fmt.Errorf("%s holds no leaf, spec batch %d slot %d", where, want.Leaf[0], want.Leaf[1])
			case lf != nil:
				sb := &st.Batches[want.Leaf[0]-1]
				wantKey := sb.Keys[strconv.Itoa(want.Leaf[1])]
				if lf.slot != want.Leaf[1] || lf.key != wantKey || lf.hash != st.Setup.Hash[lf.key] {
					return fmt.Errorf("%s leaf is slot %d key %q hash %d, spec slot %d key %q",
						where, lf.slot, lf.key, lf.hash, want.Leaf[1], wantKey)
				}
				if sb.Marker != (lf.r == nil) {
					return fmt.Errorf("%s holds a marker %v, spec %v", where, lf.r == nil, sb.Marker)
				}
				bound := bind(r.batches, want.Leaf[0], lf.r, where)
				if sb.Marker {
					bound = bind(r.markers, want.Leaf[0], lf, where)
				}
				if bound != nil {
					return bound
				}
			}
			if err := bind(r.nodes, want.Child, c.child.Load(), where+" child"); err != nil {
				return err
			}
		}
	}
	for x, sb := range st.Batches {
		gr := r.batches[x+1]
		if gr == nil || !sb.Installed {
			continue
		}
		closed := false
		select {
		case <-gr.done:
			closed = true
		default:
		}
		if closed != sb.Done {
			return fmt.Errorf("batch %d done is %v, spec %v", x+1, closed, sb.Done)
		}
		gb := r.batchOf[gr]
		if sb.Prime {
			if gb != nil {
				return fmt.Errorf("batch %d is a claimable batch, spec a Prime of %q", x+1, sb.Keys["0"])
			}
			continue
		}
		sealed, written, claimed := word.Unpack(gb.state.Load())
		if sealed != sb.Sealed || int(written) != sb.Written || int(claimed) != sb.Claimed {
			return fmt.Errorf("batch %d word is sealed %v written %d claimed %d, spec sealed %v written %d claimed %d",
				x+1, sealed, written, claimed, sb.Sealed, sb.Written, sb.Claimed)
		}
		for s := range int(claimed) {
			if key := gb.slotLeaf(s).key; key != sb.Keys[strconv.Itoa(s)] {
				return fmt.Errorf("batch %d slot %d holds %q, spec %q", x+1, s, key, sb.Keys[strconv.Itoa(s)])
			}
		}
		var dead []int
		if deadSlots := gb.dead.Load(); deadSlots != nil {
			for s := range int(claimed) {
				if deadSlots.has(s) {
					dead = append(dead, s)
				}
			}
		}
		slices.Sort(sb.Dead)
		if !slices.Equal(dead, sb.Dead) {
			return fmt.Errorf("batch %d dead slots are %v, spec %v", x+1, dead, sb.Dead)
		}
		ww := gr.waiters.Load()
		count, abandoned, running := int(ww&waiterCount), ww&abandonedBit != 0, ww&runningBit != 0
		if count != sb.Waiters || abandoned != sb.Abandoned || running != sb.Started {
			return fmt.Errorf("batch %d waiters word counts %d, abandoned %v, running %v; spec %d, %v, %v",
				x+1, count, abandoned, running, sb.Waiters, sb.Abandoned, sb.Started)
		}
	}
	calls := r.rec.snapshot()
	for id, call := range r.fetchOf {
		cancelled := context.Cause(calls[call].ctx) == errAbandoned
		if want := st.Batches[id-1].Cancelled; cancelled != want {
			return fmt.Errorf("batch %d Fetch ctx cancelled by a leave %v, spec %v", id, cancelled, want)
		}
	}
	if len(calls) != len(st.FetchLog) {
		return fmt.Errorf("Go made %d Fetch calls, spec %d", len(calls), len(st.FetchLog))
	}
	for i, sf := range st.FetchLog {
		counts := map[string]int{}
		for _, k := range calls[i].keys {
			counts[k]++
		}
		for k, n := range sf.Count {
			if counts[k] != n {
				return fmt.Errorf("Fetch call %d has %q %d times, spec %d (keys %q)", i+1, k, counts[k], n, calls[i].keys)
			}
		}
	}
	return nil
}

func (r *replay) bindBatch(id int, gb *batch[string, string], role string) error {
	if gb == nil {
		return bind(r.batches, id, nil, role)
	}
	r.batchOf[&gb.results] = gb
	return bind(r.batches, id, &gb.results, role)
}

func bind[T any](bound map[int]*T, id int, got *T, role string) error {
	if id == 0 || got == nil {
		if id != 0 || got != nil {
			return fmt.Errorf("%s is %p, spec %d", role, got, id)
		}
		return nil
	}
	if have, ok := bound[id]; ok {
		if have != got {
			return fmt.Errorf("%s is not the Go object bound to spec %d", role, id)
		}
		return nil
	}
	for other, have := range bound {
		if have == got {
			return fmt.Errorf("%s is spec %d in Go, but the spec has %d there", role, other, id)
		}
	}
	bound[id] = got
	return nil
}
