package mark

import (
	"context"
	"errors"
	"fmt"
	mermaidgo "github.com/dreampuf/mermaid.go"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/kovetskiy/mark/v17/d2"
	"github.com/kovetskiy/mark/v17/diagram"
	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/internal/diagramtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiagramFailuresWalksTheTree(t *testing.T) {
	first := &diagram.Error{Diagram: diagram.D2, Title: "a", Kind: diagram.KindInvalid, Err: errors.New("a")}
	second := &diagram.Error{Diagram: diagram.Math, Title: "b", Kind: diagram.KindEngine, Err: errors.New("b")}
	third := &diagram.Error{Diagram: diagram.Mermaid, Title: "c", Kind: diagram.KindTimeout, Err: errors.New("c")}

	wrappedFirst := fmt.Errorf("line 3, col 1: d2 rendering failed: %w", first)
	tree := errors.Join(
		&FilesFailedError{Errors: []*FileError{
			{File: "a.md", Err: wrappedFirst},
			{File: "b.md", Err: errors.New("not a diagram")},
			{File: "c.md", Err: errors.Join(second, wrappedFirst)},
		}},
		third,
		second,
		wrappedFirst,
	)

	assert.Equal(t, []*diagram.Error{first, second, third}, DiagramFailures(tree))

	got, ok := DiagramFailure(tree)
	require.True(t, ok)
	assert.Same(t, first, got)
}

func TestDiagramFailuresOfNone(t *testing.T) {
	assert.Empty(t, DiagramFailures(nil))
	assert.Empty(t, DiagramFailures(context.DeadlineExceeded))
	assert.Empty(t, DiagramFailures(&FilesFailedError{Errors: []*FileError{{Err: context.Canceled}}}))

	_, ok := DiagramFailure(errors.New("x"))
	assert.False(t, ok)
}

// TestRunReportsEachFilesDiagramFailure: under ContinueOnError every file's
// failed picture reaches Run's caller, each once, with its kind and the
// sentinel behind it.
func TestRunReportsEachFilesDiagramFailure(t *testing.T) {
	server := outputServer(t)
	dir := t.TempDir()
	writeFile(t, dir, "a.md", outHeader+"<!-- Title: A -->\n\n```d2 title links\na: x\na.link: javascript:alert(1)\n```\n")
	writeFile(t, dir, "b.md", outHeader+"<!-- Title: B -->\n\nA $\\frac{a$ formula.\n")
	writeFile(t, dir, "c.md", outHeader+"<!-- Title: C -->\n\nFine.\n")
	writeFile(t, dir, "d.md", outHeader+"<!-- Title: D -->\n\n```mermaid title flow\nthis is not a mermaid diagram\n```\n")

	err := Run(context.Background(), Config{
		PublishConfig: PublishConfig{
			Rendering: RenderingConfig{
				Features:     []string{"d2", "math", "mermaid"},
				D2Output:     imageformat.SVG,
				D2Scale:      1,
				MathOutput:   imageformat.SVG,
				MermaidScale: 1,
			},
			Output: io.Discard,
		},
		Files:           filepath.Join(dir, "*.md"),
		Connection:      ConnectionConfig{BaseURL: server.URL, Username: "user", Password: "token"},
		ContinueOnError: true,
	})

	var failed *FilesFailedError
	require.ErrorAs(t, err, &failed)
	require.Len(t, failed.Errors, 3)

	failures := DiagramFailures(err)
	require.Len(t, failures, 3)

	diagramtest.RequireKind(t, failures[0], diagram.D2, "links", diagram.KindUnsafe)
	diagramtest.RequireKind(t, failures[1], diagram.Math, `\frac{a`, diagram.KindInvalid)
	diagramtest.RequireKind(t, failures[2], diagram.Mermaid, "flow", diagram.KindInvalid)

	for i, fileErr := range failed.Errors {
		assert.Same(t, failures[i], firstFailure(DiagramFailure(fileErr)), fileErr.File)
	}

	assert.ErrorIs(t, err, d2.ErrUnsafeDiagram)
	assert.ErrorIs(t, err, mermaidgo.ErrRenderException)
}

// TestConfluenceDeadlineIsNoDiagramFailure: a run whose deadline passes while
// Confluence is slow fails with the deadline, which is not a diagram's.
func TestConfluenceDeadlineIsNoDiagramFailure(t *testing.T) {
	server := outputServer(t)
	server.SetFail(func(r *http.Request) (int, string, bool) {
		<-r.Context().Done()

		return 0, "", false
	})

	dir := t.TempDir()
	writeFile(t, dir, "a.md", outHeader+"<!-- Title: A -->\n\n```d2\na -> b\n```\n")

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	err := Run(ctx, Config{
		PublishConfig: PublishConfig{
			Rendering: RenderingConfig{Features: []string{"d2"}, D2Output: imageformat.SVG, D2Scale: 1},
			Output:    io.Discard,
		},
		Files:           filepath.Join(dir, "*.md"),
		Connection:      ConnectionConfig{BaseURL: server.URL, Username: "user", Password: "token"},
		ContinueOnError: true,
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)

	assert.Empty(t, DiagramFailures(err))

	_, ok := DiagramFailure(err)
	assert.False(t, ok)
}

// firstFailure is the failure DiagramFailure found, or nil.
func firstFailure(failure *diagram.Error, _ bool) *diagram.Error { return failure }
