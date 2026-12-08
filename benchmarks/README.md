# Benchmarks

Compares fastloader with [graph-gophers/dataloader](https://github.com/graph-gophers/dataloader) v7.2.0 and [vikstrous/dataloadgen](https://github.com/vikstrous/dataloadgen) v0.0.10. This is a separate module, so their dependencies never reach fastloader's `go.mod`.

All three get a 1 ms Wait and a Capacity of 64. fastloader shares one Loader and calls `Begin` per request. The other two get a new Loader per request, because each keeps its cache in the Loader.

| Benchmark | One op |
|---|---|
| `Hit` | A Load of a key the request already loaded, from every core at once |
| `FullBatch` | A new request whose `LoadAll` of 64 new keys fills one batch, so nothing waits for the timer |
| `FanOut` | A new request where 20 goroutines load the authors of 20 posts by 5 authors, the N+1 case the [README](../README.md) shows, Wait included |

`fetches/op` is the number of Fetch calls per op. It should read 1 for every library in `FullBatch` and `FanOut`, which shows all three batched the same keys.

```bash
cd benchmarks
go test -run '^$' -bench . -benchmem -count 10 > new.txt
benchstat -col /impl new.txt   # go install golang.org/x/perf/cmd/benchstat@latest
```

Results depend on the machine, so this directory records none. Run them on the hardware you deploy to.
