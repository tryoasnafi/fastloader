// Package normalize checks what Fetch returned against the keys it was given, and fails the whole
// batch rather than hand a key another key's value.
package normalize

import "fmt"

// Results checks Fetch's result lengths for u unique keys and returns per-key vals and errs, or
// one error for every key. Lengths that break the Fetch contract give an error wrapping contract.
// spec/lean/Fastloader/Normalize.lean proves the same rules never hand a key another key's value.
func Results[V any](u int, vals []V, errs []error, contract error) ([]V, []error, error) {
	if len(errs) == 1 && u > 1 {
		if errs[0] != nil {
			return nil, nil, errs[0]
		}
		if len(vals) != u {
			return nil, nil, contractErr(contract, u, len(vals), len(errs))
		}
		return vals, nil, nil
	}
	if len(errs) != 0 && len(errs) != u {
		return nil, nil, contractErr(contract, u, len(vals), len(errs))
	}
	if len(vals) == u || (len(vals) == 0 && len(errs) == u && allErr(errs)) {
		return vals, errs, nil
	}
	return nil, nil, contractErr(contract, u, len(vals), len(errs))
}

func allErr(errs []error) bool {
	for _, err := range errs {
		if err == nil {
			return false
		}
	}
	return true
}

func contractErr(contract error, u, vals, errs int) error {
	return fmt.Errorf("%w: %d keys, %d values, %d errors", contract, u, vals, errs)
}
