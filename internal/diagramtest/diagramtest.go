// Package diagramtest asserts what a picture's failure was classified as, for
// the tests of the packages that draw them.
package diagramtest

import (
	"errors"
	"testing"

	"github.com/kovetskiy/mark/v17/diagram"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// RequireKind asserts that err is the failure of the picture name, titled
// title, of kind, and the only one in it.
func RequireKind(t testing.TB, err error, name, title string, kind diagram.Kind) {
	t.Helper()

	var failure *diagram.Error
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, name, failure.Diagram)
	assert.Equal(t, title, failure.Title)
	assert.Equal(t, kind, failure.Kind, "%v", err)

	var inner *diagram.Error
	assert.False(t, errors.As(failure.Err, &inner), "%v is wrapped as a failure twice", err)
}

// RequireNoFailure asserts that err is an error, and not a picture's failure:
// the caller stopped it, or refused its settings.
func RequireNoFailure(t testing.TB, err error) {
	t.Helper()

	require.Error(t, err)

	var failure *diagram.Error
	assert.False(t, errors.As(err, &failure), "%v is not the picture's failure", err)
}
