import Std.Tactic.BVDecide

/-!
# The packed batch word

The Go package `internal/word`: bit 63 is `sealed`, bits 62..32 are `written`, a 31-bit count of
committed keys, and bits 31..0 are `claimed`. A batch runs three atomic operations on the word: a
claim (`old + 1`, or'ing in `sealed` when it takes the last slot), a commit
(`state.Add(1 << 32)`) and the timer's seal (`state.Or(SealedBit)`).

Every lemma here is about the arithmetic the Go code does on a `uint64`, so each one states that
an add or an or on the whole word changes exactly one field and never carries into the next.
-/

namespace Fastloader.Word

abbrev Word := BitVec 64

def sealedBit : Word := 0x8000000000000000#64
def writtenOne : Word := 0x100000000#64
def writtenMask : Word := 0x7FFFFFFF#64
def claimedMask : Word := 0xFFFFFFFF#64
/-- `word.MaxCapacity`, the most claims the word counts. `New` stops Capacity at 65,536 for memory. -/
def maxCapacity : Word := 0x7FFFFFFF#64

def isSealed (x : Word) : Bool := (x &&& sealedBit) != 0#64
def written (x : Word) : Word := (x >>> 32) &&& writtenMask
def claimed (x : Word) : Word := x &&& claimedMask

/-- `word.Pack(sealed, written, claimed)`. -/
def pack (s : Bool) (w c : Word) : Word :=
  (if s then sealedBit else 0#64) ||| (w <<< 32) ||| c

/-- The word a successful claim CASes in: `old + 1`, sealed when that takes the last slot. -/
def claimStep (cap x : Word) : Word :=
  if claimed (x + 1#64) = cap then (x + 1#64) ||| sealedBit else x + 1#64

/-- A claim. `none` means the batch is sealed and the claimer rolls over. -/
def tryClaim (cap x : Word) : Option Word :=
  if isSealed x then none else some (claimStep cap x)

/-- `state.Add(1 << 32)`. -/
def commit (x : Word) : Word := x + writtenOne

/-- `state.Or(sealedBit)`. -/
def timerSeal (x : Word) : Word := x ||| sealedBit

/-- The condition whichever atomic operation produces it acts on: dispatch. -/
def complete (x : Word) : Bool := isSealed x && written x == claimed x

/-- Unpacking a packed word gives back its fields, for every in-range field. -/
theorem bv_unpack_pack_id (s : Bool) (w c : Word) (hw : w ≤ writtenMask) (hc : c ≤ claimedMask) :
    isSealed (pack s w c) = s ∧ written (pack s w c) = w ∧ claimed (pack s w c) = c := by
  cases s <;> simp only [isSealed, written, claimed, pack, sealedBit, writtenMask, claimedMask] at * <;>
    bv_decide

/-- A claim on a sealed word fails, so nothing claims after `sealed` is set. -/
theorem bv_try_claim_sealed (cap w c : Word) : tryClaim cap (pack true w c) = none := by
  have h : isSealed (pack true w c) = true := by
    simp only [isSealed, pack, sealedBit]; bv_decide
  simp [tryClaim, h]

/-- A claim on an open word adds one to `claimed`, leaves `written` alone, and sets `sealed`
exactly when it takes slot `cap - 1`. -/
theorem bv_try_claim (cap w c : Word) (hcap : cap ≤ maxCapacity) (hc : c < cap) (hw : w ≤ c) :
    tryClaim cap (pack false w c) = some (claimStep cap (pack false w c)) ∧
    claimed (claimStep cap (pack false w c)) = c + 1#64 ∧
    written (claimStep cap (pack false w c)) = w ∧
    (isSealed (claimStep cap (pack false w c)) = true ↔ c + 1#64 = cap) := by
  have hs : isSealed (pack false w c) = false := by
    simp only [isSealed, pack, sealedBit, maxCapacity] at *; bv_decide
  refine ⟨by simp [tryClaim, hs], ?_⟩
  simp only [claimStep, claimed, written, isSealed, pack, sealedBit, writtenMask, claimedMask,
    maxCapacity] at *
  bv_decide

/-- A commit adds one to `written` and touches neither `sealed` nor `claimed`, as long as
`written < claimed ≤ maxCapacity`. -/
theorem bv_commit_write (s : Bool) (w c : Word) (hc : c ≤ maxCapacity) (hw : w < c) :
    commit (pack s w c) = pack s (w + 1#64) c := by
  cases s <;> simp only [commit, pack, writtenOne, sealedBit, maxCapacity] at * <;> bv_decide

/-- The commit that dispatches is the one that makes `written == claimed` on a sealed word. -/
theorem bv_commit_dispatch (s : Bool) (w c : Word) (hc : c ≤ maxCapacity) (hw : w < c) :
    complete (commit (pack s w c)) = (s && (w + 1#64 == c)) := by
  cases s <;> simp only [complete, commit, isSealed, written, claimed, pack, writtenOne, sealedBit,
    writtenMask, claimedMask, maxCapacity] at * <;> bv_decide

/-- The timer's `Or` sets `sealed` and leaves both counts alone. The old word it returns tells
the timer whether the capacity path sealed first (`s`) and whether every claim is committed. -/
theorem bv_timer_seal (s : Bool) (w c : Word) (hw : w ≤ writtenMask) (hc : c ≤ claimedMask) :
    timerSeal (pack s w c) = pack true w c ∧
    isSealed (pack s w c) = s ∧
    complete (timerSeal (pack s w c)) = (w == c) := by
  cases s <;> simp only [timerSeal, complete, isSealed, written, claimed, pack, sealedBit,
    writtenMask, claimedMask] at * <;> bv_decide

/-- With `Capacity ≤ 1<<31 - 1`, `written ≤ claimed ≤ Capacity`, so both counts fit their fields
and the next claim or commit cannot carry out of them. -/
theorem bv_capacity_bound (cap w c : Word) (hcap : cap ≤ maxCapacity) (hc : c ≤ cap) (hw : w ≤ c) :
    c ≤ claimedMask ∧ w ≤ writtenMask ∧
    (c < cap → c + 1#64 ≤ claimedMask) ∧ (w < c → w + 1#64 ≤ writtenMask) := by
  simp only [maxCapacity, claimedMask, writtenMask] at *
  bv_decide

/-- The bound is tight: with a Capacity of `1<<31`, committing the last key carries into bit 63
and the word reads as sealed with `written = 0`. -/
theorem bv_capacity_tight :
    commit (pack false 0x7FFFFFFF#64 0x80000000#64) = pack true 0#64 0x80000000#64 := by
  decide

end Fastloader.Word
