package d2

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/kovetskiy/mark/v17/diagram"
	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/internal/diagramtest"
	"github.com/stretchr/testify/require"
)

func TestFailureKinds(t *testing.T) {
	dir := t.TempDir()
	document := filepath.Join(dir, "page.md")
	require.NoError(t, os.WriteFile(document, []byte("# page\n"), 0o600))

	svg := Options{Output: imageformat.SVG, Scale: 1}
	inDocument := svg
	inDocument.InputPath = document

	for _, tc := range []struct {
		name    string
		source  string
		options Options
		kind    diagram.Kind
	}{
		{"does not parse", "a -> {\n", svg, diagram.KindInvalid},
		{"does not compile", "a.width: wide\n", svg, diagram.KindInvalid},
		{"names a missing file", "a: {icon: ./missing.png}\n", inDocument, diagram.KindInvalid},
		{"links to code", "a: click me\na.link: javascript:alert(1)\n", svg, diagram.KindUnsafe},
		{"imports a missing file", "x: @missing\n", inDocument, diagram.KindInvalid},
		{"imports with no document", "x: @other\n", svg, diagram.KindInvalid},
		{"names a file with no document", "a: {icon: ./icon.png}\n", svg, diagram.KindInvalid},
		{"names a URL", "a: {icon: https://example.com/a.png}\n", svg, diagram.KindUnsafe},
		{"has no browser", "a -> b\n", Options{Scale: 1}, diagram.KindEngine},
		{"is too large", "a -> b\n", Options{Browser: browser, Scale: 1000}, diagram.KindRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Render(context.Background(), tc.name, []byte(tc.source), tc.options)
			diagramtest.RequireKind(t, err, diagram.D2, tc.name, tc.kind)
		})
	}
}

// TestBrowserMissingIsTheEngine: a browser whose executable is not there
// fails with the same fs.ErrNotExist a missing image does, and is not the
// diagram's fault.
func TestBrowserMissingIsTheEngine(t *testing.T) {
	launch := &fs.PathError{Op: "fork/exec", Path: "/nowhere/chrome", Err: syscall.ENOENT}

	err := classify(context.Background(), "a", fmt.Errorf("unable to start the browser: %w", launch))
	diagramtest.RequireKind(t, err, diagram.D2, "a", diagram.KindEngine)
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// TestFailedFetchIsRefused: with remote bundling on, an image the server
// will not give, that is not an image, or that is larger than a diagram may
// carry is refused, as an image the browser cannot load is for mermaid.
func TestFailedFetchIsRefused(t *testing.T) {
	// A GIF header claiming 65535x65535 pixels, past maxRemoteImageSide.
	huge := []byte("GIF89a\xff\xff\xff\xff\x00\x00\x00")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/text.png":
			_, _ = w.Write([]byte("plain text, not a picture"))
		case "/huge.gif":
			_, _ = w.Write(huge)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	for _, path := range []string{"/missing.png", "/text.png", "/huge.gif"} {
		source := []byte("a: {shape: image; icon: " + server.URL + path + "}\n")

		for _, options := range []Options{
			{Output: imageformat.SVG, Scale: 1, BundleRemote: true},
			{Browser: browser, Scale: 1, BundleRemote: true},
		} {
			_, err := Render(context.Background(), path, source, options)
			diagramtest.RequireKind(t, err, diagram.D2, path, diagram.KindRefused)
		}
	}
}

func TestOptionsRefusedAreNotFailures(t *testing.T) {
	_, err := Render(t.Context(), "gif", []byte("a -> b"), Options{Output: "gif", Scale: 1})
	diagramtest.RequireNoFailure(t, err)

	for _, scale := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		for _, output := range []imageformat.Format{imageformat.SVG, imageformat.PNG} {
			_, err = Render(t.Context(), "scale", []byte("a -> b"), Options{Output: output, Browser: browser, Scale: scale})
			require.ErrorContains(t, err, "d2 scale")
			diagramtest.RequireNoFailure(t, err)
		}
	}

	_, err = Render(t.Context(), "elk", []byte("a -> b"), Options{Output: imageformat.SVG, Scale: 1, Layout: "graphviz"})
	diagramtest.RequireNoFailure(t, err)
}

// TestOwnTimeoutIsATimeout: a layout that outruns renderTimeout, under a
// caller still waiting for it, is the diagram's timeout.
func TestOwnTimeoutIsATimeout(t *testing.T) {
	original := renderTimeout
	t.Cleanup(func() { renderTimeout = original })
	renderTimeout = time.Nanosecond

	_, err := Render(context.Background(), "slow", []byte("a -> b\n"), Options{Output: imageformat.SVG, Scale: 1})
	diagramtest.RequireKind(t, err, diagram.D2, "slow", diagram.KindTimeout)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// TestCallerStoppingIsNotAFailure: the caller's context ending, its deadline
// included, is the caller stopping the run, not the diagram failing.
func TestCallerStoppingIsNotAFailure(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()

	for _, ctx := range []context.Context{cancelled, expired} {
		for _, options := range []Options{
			{Output: imageformat.SVG, Scale: 1},
			{Browser: browser, Scale: 1},
		} {
			_, err := Render(ctx, "stopped", []byte("a -> b\n"), options)
			require.ErrorIs(t, err, ctx.Err())
			diagramtest.RequireNoFailure(t, err)
		}
	}
}
