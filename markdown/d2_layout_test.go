package markdown

import (
	"testing"

	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A d2 diagram reaches D2Layout through diagramConfig: tala lays it out
// differently from dagre, which a diagram naming no engine is drawn by, so
// its attachment differs too. An SVG needs no browser.
func TestD2LayoutReachesTheDiagram(t *testing.T) {
	std, err := stdlib.New(t.Context(), nil)
	require.NoError(t, err)

	src := []byte("```d2\na -> b -> c\nb -> d\n```\n")
	render := func(layout string) []byte {
		options := Options{Features: []string{"d2"}, D2Output: imageformat.SVG, D2Scale: 1.0, D2Layout: layout}
		_, attachments, err := CompileMarkdown(t.Context(), src, std, "test.md", options)
		require.NoError(t, err)
		require.Len(t, attachments, 1)
		return attachments[0].FileBytes
	}

	assert.NotEqual(t, render(""), render("tala"))
	assert.Equal(t, render(""), render("dagre"))
}
