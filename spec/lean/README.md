# Lean proofs for fastloader

Proofs about the pure parts of fastloader: the batch word (`internal/word`) and Fetch result normalization (`internal/normalize`). No dependencies beyond Lean core, Lean 4.34.0.

```bash
cd spec/lean && lake build
```

A clean build means every theorem below is proved. `grep -rn 'sorry\|admit\|native_decide' Fastloader/` finds nothing.

| Theorem | File | What it proves |
|---|---|---|
| `bv_unpack_pack_id` | `Word.lean` | Unpacking a packed word gives back sealed, written and claimed for every in-range field |
| `bv_try_claim_sealed` | `Word.lean` | A claim on a sealed word fails, so nothing claims after `sealed` is set |
| `bv_try_claim` | `Word.lean` | `old + 1` (plus `SealedBit` on the last slot) adds one to `claimed`, leaves `written`, and seals exactly at slot `cap - 1` |
| `bv_commit_write` | `Word.lean` | `state.Add(1 << 32)` adds one to `written` and touches nothing else while `written < claimed ≤ 1<<31 - 1` |
| `bv_commit_dispatch` | `Word.lean` | The commit dispatches exactly when the word is sealed and `written + 1 == claimed` |
| `bv_timer_seal` | `Word.lean` | `state.Or(SealedBit)` sets `sealed`, keeps both counts, and the old word tells the timer what to do |
| `bv_capacity_bound` | `Word.lean` | With Capacity at most `1<<31 - 1`, both counts fit their fields and the next claim or commit cannot carry |
| `bv_capacity_tight` | `Word.lean` | With Capacity `1<<31`, the last commit carries into bit 63, so `word.MaxCapacity` cannot be raised |
| `normalize_fail_closed` | `Normalize.lean` | For every length combination: one result per key; a value only from a full-length `vals`, at the key's own position; every error is `ErrFetchContract` or one Fetch returned |
| `normalize_no_not_found` | `Normalize.lean` | Positional normalize never returns `ErrNotFound` |
| `normalize_err_propagates` | `Normalize.lean` | A per-key error reaches its key as itself |
| `mapped_not_found_iff` | `Normalize.lean` | `NewMapped` gives `ErrNotFound` exactly when there is no top-level error, no key error and no value |
| `mapped_value_own_key`, `mapped_err_is_fetch_err` | `Normalize.lean` | `NewMapped` values and errors come from the key's own map entries or the top-level error |

The `example` in `Normalize.lean` pins the case an earlier design got wrong, padding a short `vals` so a key received another key's value: 2 values for 3 keys with no errors now fails all 3 keys with `ErrFetchContract`.

## Trust and limits

- `#print axioms` shows `propext` and `Quot.sound` for the normalize theorems. The `Word.lean` theorems also depend on `bv_decide`'s `_native` axioms, meaning they trust Lean's compiled LRAT proof checker as well as the kernel.
- The proofs cover these Lean functions, not the Go code. Go tests check the Go functions against the same cases: `internal/word/word_test.go` and `internal/normalize/normalize_test.go`.
