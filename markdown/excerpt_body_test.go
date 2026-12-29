package markdown

import (
	"testing"

	"github.com/kovetskiy/mark/v17/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExcerptBodyRendersMarkup(t *testing.T) {
	src := "<!-- Macro: <section>(.*?)</section>\n" +
		"     Template: ac:excerpt\n     Body: ${1} -->\n\n" +
		"<section><strong>Hello</strong></section>\n"

	std, err := stdlib.New(t.Context(), nil)
	require.NoError(t, err)

	out, _, err := CompileMarkdown(t.Context(), []byte(src), std, "test.md", Options{})
	require.NoError(t, err)
	assert.Regexp(t, `(?s)<ac:rich-text-body>\s*<strong>Hello</strong>\s*</ac:rich-text-body>`, out)
	assert.NotContains(t, out, "&lt;strong&gt;")
}

func TestExcerptBodyRendersMarkdown(t *testing.T) {
	src := "<!-- Macro: :excerpt:\n     Template: ac:excerpt\n" +
		"     Body: '**Hello**'\n-->\n\n:excerpt:\n"

	std, err := stdlib.New(t.Context(), nil)
	require.NoError(t, err)

	out, _, err := CompileMarkdown(t.Context(), []byte(src), std, "test.md", Options{})
	require.NoError(t, err)
	assert.Regexp(t, `(?s)<ac:rich-text-body>.*<strong>Hello</strong>.*</ac:rich-text-body>`, out)
}
