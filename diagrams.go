package mark

import (
	"errors"

	"github.com/kovetskiy/mark/v17/diagram"
)

// DiagramFailures returns every diagram and formula that failed in err, each
// once and in the order the tree reaches them: through every file of a
// *FilesFailedError and every error errors.Join holds, where errors.As stops
// at the first.
func DiagramFailures(err error) []*diagram.Error {
	var failures []*diagram.Error

	found := map[*diagram.Error]bool{}

	var walk func(err error)
	walk = func(err error) {
		//nolint:errorlint // the walk unwraps one level at a time; errors.As would stop at the first failure
		switch err := err.(type) {
		case *diagram.Error:
			if !found[err] {
				found[err] = true
				failures = append(failures, err)
			}

		case interface{ Unwrap() error }:
			walk(err.Unwrap())

		case interface{ Unwrap() []error }:
			for _, wrapped := range err.Unwrap() {
				walk(wrapped)
			}
		}
	}

	walk(err)

	return failures
}

// DiagramFailure returns the first diagram or formula that failed in err, as
// errors.As finds it.
func DiagramFailure(err error) (*diagram.Error, bool) {
	var failure *diagram.Error
	if errors.As(err, &failure) {
		return failure, true
	}

	return nil, false
}
