//go:build !amd64 && !arm64 && !ppc64 && !ppc64le && !s390x && !arm && !mips && !mipsle && !mips64 && !mips64le

package cacheline

// Every other architecture, riscv64, loong64 and wasm among them, has 64-byte lines.
const Size = 64
