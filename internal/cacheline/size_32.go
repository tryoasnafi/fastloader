//go:build arm || mips || mipsle || mips64 || mips64le

package cacheline

// 32-bit ARM and MIPS have 32-byte lines, as in internal/cpu.
const Size = 32
