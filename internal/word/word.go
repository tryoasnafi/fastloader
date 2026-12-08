// Package word packs a batch's whole dispatch state into one uint64, so every transition is a
// single atomic operation:
//
//	bit 63      sealed: no more claims
//	bits 62..32 written: committed keys, 31 bits
//	bits 31..0  claimed: claimed slots
//
// spec/tla/batch/Batch.tla model checks the protocol, and spec/lean/Fastloader/Word.lean proves
// each operation below changes only its own field.
package word

const (
	sealedShift  = 63
	writtenShift = 32

	SealedBit   uint64 = 1 << sealedShift
	WrittenOne  uint64 = 1 << writtenShift
	WrittenMask uint64 = 1<<(sealedShift-writtenShift) - 1
	ClaimedMask uint64 = 1<<writtenShift - 1

	// MaxCapacity keeps claimed and written inside their fields. One more and the last commit
	// carries into the sealed bit.
	MaxCapacity = 1<<(sealedShift-writtenShift) - 1
)

func Pack(sealed bool, written, claimed uint64) uint64 {
	w := written<<writtenShift | claimed
	if sealed {
		w |= SealedBit
	}
	return w
}

func Unpack(w uint64) (sealed bool, written, claimed uint64) {
	return w&SealedBit != 0, (w >> writtenShift) & WrittenMask, w & ClaimedMask
}

// ClaimStep is the word a successful claim CASes in: one more claimed slot, sealed when that
// slot is the last. The caller must have seen old unsealed.
func ClaimStep(capacity, old uint64) uint64 {
	n := old + 1
	if n&ClaimedMask == capacity {
		n |= SealedBit
	}
	return n
}

// Complete reports whether the batch is ready to execute: sealed, with every claimed slot
// committed. Exactly one atomic operation on a batch produces a Complete word.
func Complete(w uint64) bool {
	sealed, written, claimed := Unpack(w)
	return sealed && written == claimed
}
