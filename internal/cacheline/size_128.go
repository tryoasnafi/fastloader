//go:build amd64 || arm64 || ppc64 || ppc64le

package cacheline

// Some arm64 cores and POWER have 128-byte lines. x86 has 64-byte lines, but its spatial
// prefetcher pulls them in adjacent pairs, so a 64-byte pad still shares a pair. sync.Pool and
// Rust's crossbeam CachePadded pad to 128 on these architectures for the same reasons.
const Size = 128
