package markdown

import (
	"context"
	"testing"

	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ImageFit publishes a local image without a display width, so that Confluence
// shows it at its own size and shrinks it to fit a narrower column, while an
// image its author sized keeps that size.
func TestImageFit(t *testing.T) {
	doc := imageDocument(t, "wide.png", "sized.png", "tall.png", "half.png") // testdata/test.png, 1000 px wide

	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	src := "![wide](wide.png)\n\n<img src=\"sized.png\" width=\"700\">\n\n" +
		"<img src=\"tall.png\" height=\"300\">\n\n<img src=\"half.png\" width=\"50%\">\n"

	out, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{ImageFit: true})
	require.NoError(t, err)
	require.NoError(t, CheckWellFormed(out))

	assert.Contains(t, out, `ac:original-width="1000" ac:original-height="631" ac:alt="wide"`)
	assert.Contains(t, out, `ac:width="700"><ri:attachment ri:filename="sized.png"`)
	assert.Contains(t, out, `ac:width="1000" ac:height="300"><ri:attachment ri:filename="tall.png"`)
	assert.Contains(t, out, `ac:width="500"><ri:attachment ri:filename="half.png"`)

	without, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{})
	require.NoError(t, err)
	assert.Contains(t, without, `ac:custom-width="true" ac:width="1000" ac:alt="wide"`, "without ImageFit the image keeps its own width")
}

// A breakout layout widens an image past its column, which a fitted image,
// with no width to bound it, must not be given: it keeps the alignment.
func TestImageFitGivesNoBreakoutLayout(t *testing.T) {
	doc := imageDocument(t, "wide.png") // 1000 px, "wide" when given a width

	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	src := []byte("![wide](wide.png)\n")

	sized, _, err := CompileMarkdown(t.Context(), src, std, doc, Options{ImageAlign: "center"})
	require.NoError(t, err)
	require.Contains(t, sized, `ac:layout="wide"`)

	fit, _, err := CompileMarkdown(t.Context(), src, std, doc, Options{ImageAlign: "center", ImageFit: true})
	require.NoError(t, err)
	assert.Contains(t, fit, `ac:align="center" ac:layout="center" ac:original-width="1000"`)
}

// A diagram reaches ImageFit through diagramConfig: a d2 SVG, which needs no
// browser, keeps its original size but is given no display width.
func TestImageFitDiagrams(t *testing.T) {
	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	src := []byte("```d2\na -> b -> c -> d -> e\n```\n")
	options := Options{Features: []string{"d2"}, D2Output: imageformat.SVG, D2Scale: 1.0}

	sized, _, err := CompileMarkdown(t.Context(), src, std, "test.md", options)
	require.NoError(t, err)
	require.Contains(t, sized, `ac:width="`)

	options.ImageFit = true
	fit, _, err := CompileMarkdown(t.Context(), src, std, "test.md", options)
	require.NoError(t, err)
	require.NoError(t, CheckWellFormed(fit))

	assert.Contains(t, fit, `ac:original-width="`)
	assert.NotContains(t, fit, `ac:width="`)
	assert.NotContains(t, fit, `ac:custom-width="true"`)
}
