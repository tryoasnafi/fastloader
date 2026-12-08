/-!
# Normalizing Fetch results

The Go function `internal/normalize.Results` turns what a positional `Fetch` returned for `u`
unique keys into one result per key, and the `NewMapped` adapter does the same for a map-returning
fetch. The public API promises:

* a key never receives another key's value, and a short `vals` is never padded;
* errors reach callers as themselves, never as `ErrNotFound`;
* `ErrNotFound` only for keys a successful mapped fetch left out.

`errs` is modelled as a list of `Option E`, where `none` is a nil error.
-/

namespace Fastloader.Normalize

/-- Where a caller's error came from. -/
inductive Err (E : Type) where
  /-- An error `Fetch` returned, for this key or for the whole batch. -/
  | fetch (e : E)
  /-- `ErrFetchContract`. -/
  | contract
  /-- `ErrNotFound`. -/
  | notFound
  deriving DecidableEq

inductive Result (V E : Type) where
  | ok (v : V)
  | err (e : Err E)
  deriving DecidableEq

variable {V E : Type}

def contractAll (u : Nat) : List (Result V E) := List.replicate u (.err .contract)

/-- One result per key once the lengths passed: the key's own error, else its own value. -/
def perKey (u : Nat) (vals : List V) (errs : List (Option E)) : List (Result V E) :=
  List.ofFn (n := u) fun i =>
    match errs[i.val]? with
    | some (some e) => .err (.fetch e)
    | _ =>
      match vals[i.val]? with
      | some v => .ok v
      | none => .err .contract

/-- Every key has a non-nil error. -/
def allErr (errs : List (Option E)) : Bool := errs.all (·.isSome)

/-- `normalize.Results` in Go.
* `len(errs) == 1 && u > 1` broadcasts `errs[0]`; a nil `errs[0]` means no errors.
* Any `len(errs)` other than 0, 1 or `u` is a contract violation.
* Without a broadcast error, `len(vals)` must equal `u`, except that `len(vals) == 0` is accepted
  when every key has an error.
* A contract violation gives every key `ErrFetchContract` and no key a value. -/
def normalize (u : Nat) (vals : List V) (errs : List (Option E)) : List (Result V E) :=
  if errs.length = 1 ∧ 1 < u then
    match errs[0]? with
    | some (some e) => List.replicate u (.err (.fetch e))
    | _ => if vals.length = u then perKey u vals [] else contractAll u
  else if errs.length ≠ 0 ∧ errs.length ≠ u then contractAll u
  else if vals.length = u ∨ (vals.length = 0 ∧ errs.length = u ∧ allErr errs = true) then
    perKey u vals errs
  else contractAll u

theorem normalize_length (u : Nat) (vals : List V) (errs : List (Option E)) :
    (normalize u vals errs).length = u := by
  unfold normalize
  split
  · split <;> (try split) <;> simp [perKey, contractAll]
  · split
    · simp [contractAll]
    · split <;> simp [perKey, contractAll]

private theorem perKey_ok {u : Nat} {vals : List V} {errs : List (Option E)} {i : Nat} {v : V}
    (h : (perKey u vals errs)[i]? = some (.ok v)) : vals[i]? = some v := by
  simp only [perKey, List.getElem?_ofFn] at h
  split at h
  · simp only [Option.some.injEq] at h
    split at h
    · cases h
    · split at h
      · rename_i hv; cases h; exact hv
      · cases h
  · cases h

private theorem perKey_err {u : Nat} {vals : List V} {errs : List (Option E)} {i : Nat} {e : Err E}
    (h : (perKey u vals errs)[i]? = some (.err e)) :
    e = .contract ∨ ∃ x, e = .fetch x ∧ errs[i]? = some (some x) := by
  simp only [perKey, List.getElem?_ofFn] at h
  split at h
  · simp only [Option.some.injEq] at h
    split at h
    · rename_i x hx; cases h; exact .inr ⟨x, rfl, hx⟩
    · split at h
      · cases h
      · cases h; exact .inl rfl
  · cases h

private theorem contractAll_err {u i : Nat} {r : Result V E}
    (h : (contractAll (V := V) (E := E) u)[i]? = some r) : r = .err .contract := by
  simp only [contractAll, List.getElem?_replicate] at h
  split at h
  · cases h; rfl
  · cases h

private theorem replicate_err {u i : Nat} {x : E} {r : Result V E}
    (h : (List.replicate u (Result.err (V := V) (Err.fetch x)))[i]? = some r) : r = .err (.fetch x) := by
  simp only [List.getElem?_replicate] at h
  split at h
  · cases h; rfl
  · cases h

/-- The fail-closed guarantee. Every key gets exactly one result. A key that gets a value got
its own position's value from a full-length `vals`. A key that gets an error got
`ErrFetchContract` or an error `Fetch` returned for it or for the whole batch, and never
`ErrNotFound`. -/
theorem normalize_fail_closed (u : Nat) (vals : List V) (errs : List (Option E)) :
    (normalize u vals errs).length = u ∧
    (∀ (i : Nat) (v : V), (normalize u vals errs)[i]? = some (.ok v) →
      vals.length = u ∧ vals[i]? = some v) ∧
    (∀ (i : Nat) (e : Err E), (normalize u vals errs)[i]? = some (.err e) →
      e = .contract ∨
      ∃ x, e = .fetch x ∧ (errs[i]? = some (some x) ∨ (errs.length = 1 ∧ errs[0]? = some (some x)))) := by
  refine ⟨normalize_length u vals errs, ?_, ?_⟩
  · intro i v h
    unfold normalize at h
    split at h
    · split at h
      · exact absurd (replicate_err h) (by simp)
      · split at h
        · rename_i hl; exact ⟨hl, perKey_ok h⟩
        · exact absurd (contractAll_err h) (by simp)
    · split at h
      · exact absurd (contractAll_err h) (by simp)
      · split at h
        · rename_i hcase
          have hv := perKey_ok h
          refine ⟨?_, hv⟩
          rcases hcase with hl | ⟨h0, -, -⟩
          · exact hl
          · simp [List.length_eq_zero_iff.mp h0] at hv
        · exact absurd (contractAll_err h) (by simp)
  · intro i e h
    unfold normalize at h
    split at h
    · rename_i hb
      split at h
      · rename_i x hx
        have := replicate_err h; cases this
        exact .inr ⟨x, rfl, .inr ⟨hb.1, hx⟩⟩
      · split at h
        · rcases perKey_err h with h' | ⟨x, -, hx⟩
          · exact .inl h'
          · simp at hx
        · have := contractAll_err h; cases this; exact .inl rfl
    · split at h
      · have := contractAll_err h; cases this; exact .inl rfl
      · split at h
        · rcases perKey_err h with h' | ⟨x, hx, hx'⟩
          · exact .inl h'
          · exact .inr ⟨x, hx, .inl hx'⟩
        · have := contractAll_err h; cases this; exact .inl rfl

/-- Positional normalize never produces `ErrNotFound`. -/
theorem normalize_no_not_found (u : Nat) (vals : List V) (errs : List (Option E)) (i : Nat) :
    (normalize u vals errs)[i]? ≠ some (.err .notFound) := by
  intro h
  rcases (normalize_fail_closed u vals errs).2.2 i .notFound h with h' | ⟨x, hx, -⟩
  · cases h'
  · cases hx

/-- A Fetch that returns 2 values for 3 keys, with no errors, fails every key instead of padding the missing value. -/
example : normalize (V := Nat) (E := Unit) 3 [10, 20] [] = contractAll 3 := by decide

/-- A per-key error reaches its own key as itself when the lengths are right. -/
theorem normalize_err_propagates (u : Nat) (vals : List V) (errs : List (Option E)) (i : Nat)
    (hl : errs.length = u) (hv : vals.length = u) (x : E) (hx : errs[i]? = some (some x)) :
    (normalize u vals errs)[i]? = some (.err (.fetch x)) := by
  have hiu : i < u := by
    have := (List.getElem?_eq_some_iff.mp hx).1; omega
  unfold normalize
  have hnb : ¬ (errs.length = 1 ∧ 1 < u) := by omega
  have hnc : ¬ (errs.length ≠ 0 ∧ errs.length ≠ u) := by omega
  simp only [hnb, hnc, ite_false, hv, true_or, ite_true, perKey]
  simp [hiu, hx]

/-- `NewMapped`'s adapter: a top-level error goes to every key, a key in `keyErrs`
gets its error, a key in `vals` gets its value, and every other key gets `ErrNotFound`. Maps are
modelled as functions. -/
def normalizeMapped {K : Type} (keys : List K) (vals : K → Option V) (keyErrs : K → Option E)
    (err : Option E) : List (Result V E) :=
  keys.map fun k =>
    match err, keyErrs k, vals k with
    | some e, _, _ => .err (.fetch e)
    | none, some e, _ => .err (.fetch e)
    | none, none, some v => .ok v
    | none, none, none => .err .notFound

theorem mapped_not_found_iff {K : Type} (keys : List K) (vals : K → Option V) (keyErrs : K → Option E)
    (err : Option E) (i : Nat) (hi : i < (normalizeMapped keys vals keyErrs err).length) :
    (normalizeMapped keys vals keyErrs err)[i] = .err .notFound ↔
      err = none ∧ keyErrs (keys[i]'(by simpa [normalizeMapped] using hi)) = none ∧
      vals (keys[i]'(by simpa [normalizeMapped] using hi)) = none := by
  simp only [normalizeMapped, List.getElem_map]
  split <;> simp_all

theorem mapped_value_own_key {K : Type} (keys : List K) (vals : K → Option V) (keyErrs : K → Option E)
    (err : Option E) (i : Nat) (hi : i < (normalizeMapped keys vals keyErrs err).length) (v : V)
    (h : (normalizeMapped keys vals keyErrs err)[i] = .ok v) :
    vals (keys[i]'(by simpa [normalizeMapped] using hi)) = some v := by
  simp only [normalizeMapped, List.getElem_map] at h
  split at h <;> simp_all

theorem mapped_err_is_fetch_err {K : Type} (keys : List K) (vals : K → Option V) (keyErrs : K → Option E)
    (err : Option E) (i : Nat) (hi : i < (normalizeMapped keys vals keyErrs err).length) (x : E)
    (h : (normalizeMapped keys vals keyErrs err)[i] = .err (.fetch x)) :
    err = some x ∨ (err = none ∧ keyErrs (keys[i]'(by simpa [normalizeMapped] using hi)) = some x) := by
  simp only [normalizeMapped, List.getElem_map] at h
  split at h <;> simp_all

end Fastloader.Normalize
