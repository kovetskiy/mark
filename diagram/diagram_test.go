package diagram

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestErrorKeepsTheCause(t *testing.T) {
	cause := errors.New("parse error on line 2")
	err := Wrap(context.Background(), Mermaid, "flow", KindInvalid, cause)

	assert.Equal(t, "parse error on line 2", err.Error())
	assert.ErrorIs(t, err, cause)

	var failure *Error
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, Error{Diagram: Mermaid, Title: "flow", Kind: KindInvalid, Err: cause}, *failure)
}

func TestErrorWithoutCause(t *testing.T) {
	assert.Equal(t, "d2: engine failure", (&Error{Diagram: D2, Kind: KindEngine}).Error())
}

func TestWrapLeavesWhatTheCallerStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cause := errors.New("x")
	assert.Same(t, cause, Wrap(ctx, D2, "a", KindInvalid, cause))
	assert.NoError(t, Wrap(context.Background(), D2, "a", KindInvalid, nil))
}
