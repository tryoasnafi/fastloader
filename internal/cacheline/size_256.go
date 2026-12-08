//go:build s390x

package cacheline

// IBM Z has 256-byte lines.
const Size = 256
