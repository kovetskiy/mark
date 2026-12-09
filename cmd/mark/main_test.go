package main

import (
	"context"
	"errors"
	"testing"

	mark "github.com/kovetskiy/mark/v17"
	"github.com/kovetskiy/mark/v17/report"
	"github.com/stretchr/testify/assert"
)

func TestRunError(t *testing.T) {
	signal := errors.New("interrupt")
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(signal)

	warnings := &mark.WarningsError{Warnings: []report.Warning{{Kind: report.WarningRename, Message: "m"}}}
	filesFailed := &mark.FilesFailedError{Errors: []*mark.FileError{{File: "a.md", Err: context.Canceled}}}

	assert.Equal(t, signal, runError(ctx, context.Canceled), "the signal is named")
	assert.Equal(t, filesFailed, runError(ctx, filesFailed), "the files that failed are kept")

	err := runError(ctx, errors.Join(context.Canceled, warnings))
	assert.ErrorIs(t, err, signal)
	assert.ErrorAs(t, err, new(*mark.WarningsError))

	other := errors.New("other")
	assert.Equal(t, other, runError(ctx, other), "not a cancellation")
	assert.Equal(t, context.Canceled, runError(context.Background(), context.Canceled), "no signal")
}
