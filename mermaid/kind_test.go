package mermaid

import (
	"context"
	"errors"
	"testing"
	"time"

	mermaid "github.com/dreampuf/mermaid.go"
	"github.com/kovetskiy/mark/v17/diagram"
	"github.com/kovetskiy/mark/v17/internal/diagramtest"
	"github.com/kovetskiy/mark/v17/internal/lazy"
	"github.com/stretchr/testify/require"
)

// idleRenderer stands in for a started engine; the render under test never
// draws with it.
type idleRenderer struct{ mermaid.Renderer }

func (idleRenderer) Cancel() {}

// stubEngine is an engine whose renderer is an idleRenderer, so that render's
// classification is tested without a browser, or a renderTimeout changed for
// the test being handed to one.
func stubEngine(t *testing.T) *Engine {
	t.Helper()

	e, _ := useEngine(t, EngineChrome)
	e.renderer = lazy.New(func(context.Context) (mermaid.Renderer, error) {
		return idleRenderer{}, nil
	}, mermaid.Renderer.Cancel, errClosed)

	return e
}

// TestOwnTimeoutIsATimeout: a render that outruns renderTimeout, under a
// caller that is still waiting, is the diagram's timeout.
func TestOwnTimeoutIsATimeout(t *testing.T) {
	original := renderTimeout
	t.Cleanup(func() { renderTimeout = original })
	renderTimeout = 50 * time.Millisecond

	err := stubEngine(t).render(context.Background(), "slow", func(ctx context.Context, _ mermaid.Renderer) error {
		<-ctx.Done()

		return ctx.Err()
	})
	diagramtest.RequireKind(t, err, diagram.Mermaid, "slow", diagram.KindTimeout)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// TestCallerDeadlineIsNotATimeout: the caller's own deadline passing is the
// caller stopping the run, however it reaches the render.
func TestCallerDeadlineIsNotATimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := stubEngine(t).render(ctx, "slow", func(ctx context.Context, _ mermaid.Renderer) error {
		<-ctx.Done()

		return ctx.Err()
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	diagramtest.RequireNoFailure(t, err)
}

// TestCallerCancelInARenderIsNotAFailure: a render failing for any reason
// once the caller has stopped it is put down to the caller.
func TestCallerCancelInARenderIsNotAFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	err := stubEngine(t).render(ctx, "cancelled", func(context.Context, mermaid.Renderer) error {
		cancel()

		return mermaid.ErrRenderException
	})
	require.ErrorIs(t, err, mermaid.ErrRenderException)
	diagramtest.RequireNoFailure(t, err)
}

// TestUnexplainedFailureIsTheEngine: a failure nothing classifies says the
// renderer broke rather than the diagram.
func TestUnexplainedFailureIsTheEngine(t *testing.T) {
	cause := errors.New("websocket: close 1006")

	err := stubEngine(t).render(context.Background(), "odd", func(context.Context, mermaid.Renderer) error {
		return cause
	})
	diagramtest.RequireKind(t, err, diagram.Mermaid, "odd", diagram.KindEngine)
	require.ErrorIs(t, err, cause)
}
