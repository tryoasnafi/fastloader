// Package cacheline pads struct fields onto cache lines of their own, so a field written on the
// hot path never shares a line with fields other cores only read.
//
// Size is set per architecture in the size_*.go files, with the same table as Rust's crossbeam
// CachePadded. Go's own internal/cpu.CacheLinePadSize cannot be imported, and
// golang.org/x/sys/cpu.CacheLinePad would add a dependency and pads amd64 to only 64 bytes.
package cacheline

// Pad is one cache line of padding. Put one between a hot field and its neighbours.
type Pad struct{ _ [Size]byte }
