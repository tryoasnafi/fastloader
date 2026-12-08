package normalize

import (
	"errors"
	"slices"
	"testing"
)

func TestResults(t *testing.T) {
	boom := errors.New("boom")
	contract := errors.New("contract")
	for _, tc := range []struct {
		name     string
		u        int
		vals     []string
		errs     []error
		wantVals []string
		wantErrs []error
		wantErr  error
	}{
		{name: "a value per key and no errors returns the values", u: 3, vals: []string{"a", "b", "c"}, wantVals: []string{"a", "b", "c"}},
		{name: "short vals is a contract violation, never padded", u: 3, vals: []string{"a", "b"}, wantErr: contract},
		{name: "long vals is a contract violation", u: 2, vals: []string{"a", "b", "c"}, wantErr: contract},
		{name: "one error broadcasts", u: 3, errs: []error{boom}, wantErr: boom},
		{name: "one nil error means no errors", u: 3, vals: []string{"a", "b", "c"}, errs: []error{nil}, wantVals: []string{"a", "b", "c"}},
		{name: "one nil error with short vals is a contract violation", u: 3, vals: []string{"a"}, errs: []error{nil}, wantErr: contract},
		{name: "two errors for three keys is a contract violation", u: 3, vals: []string{"a", "b", "c"}, errs: []error{boom, boom}, wantErr: contract},
		{name: "no vals is fine when every key has an error", u: 2, errs: []error{boom, boom}, wantErrs: []error{boom, boom}},
		{name: "no vals with a nil error is a contract violation", u: 2, errs: []error{boom, nil}, wantErr: contract},
		{name: "a single key with a single error keeps it per key", u: 1, errs: []error{boom}, wantErrs: []error{boom}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vals, errs, err := Results(tc.u, tc.vals, tc.errs, contract)
			if !errors.Is(err, tc.wantErr) || !slices.Equal(vals, tc.wantVals) || !slices.Equal(errs, tc.wantErrs) {
				t.Fatalf("got %q %v %v, want %q %v %v", vals, errs, err, tc.wantVals, tc.wantErrs, tc.wantErr)
			}
		})
	}
}
