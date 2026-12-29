package includes

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"text/template"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessIncludesDirect(t *testing.T) {
	tempDir := t.TempDir()
	templatePath := filepath.Join(tempDir, "header.md")
	err := os.WriteFile(templatePath, []byte("# Header from Include\n\nHello {{ .name }}"), 0644)
	require.NoError(t, err)

	input := []byte("<!-- Include: header.md\nname: World -->")

	tmpl, output, recurse, err := ProcessIncludes(tempDir, "", input, template.New("test"))
	require.NoError(t, err)
	_ = tmpl
	_ = recurse
	assert.Contains(t, string(output), "Header from Include")
	assert.Contains(t, string(output), "Hello World")
}

func TestProcessIncludesCircularLoop(t *testing.T) {
	tempDir := t.TempDir()

	// a.md includes b.md
	aPath := filepath.Join(tempDir, "a.md")
	require.NoError(t, os.WriteFile(aPath, []byte("<!-- Include: b.md -->"), 0644))

	// b.md includes a.md
	bPath := filepath.Join(tempDir, "b.md")
	require.NoError(t, os.WriteFile(bPath, []byte("<!-- Include: a.md -->"), 0644))

	input := []byte("<!-- Include: a.md -->")

	_, _, _, err := ProcessIncludes(tempDir, "", input, template.New("test"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "circular include detected")
}

func TestLoadTemplateScopedBySubdirectory(t *testing.T) {
	tempDir := t.TempDir()

	dirA := filepath.Join(tempDir, "dirA")
	dirB := filepath.Join(tempDir, "dirB")
	require.NoError(t, os.MkdirAll(dirA, 0755))
	require.NoError(t, os.MkdirAll(dirB, 0755))

	require.NoError(t, os.WriteFile(filepath.Join(dirA, "header.md"), []byte("Header A"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "header.md"), []byte("Header B"), 0644))

	tmpl := template.New("stdlib")

	tmpl, err := LoadTemplate(tempDir, "", "dirA/header.md", "", "", tmpl)
	require.NoError(t, err)

	tmpl, err = LoadTemplate(tempDir, "", "dirB/header.md", "", "", tmpl)
	require.NoError(t, err)

	// Rendered through the includes, since what the entry is called is an
	// implementation detail and what it holds is not.
	tmpl, a, _, err := ProcessIncludes(tempDir, "", []byte("<!-- Include: dirA/header.md -->\n"), tmpl)
	require.NoError(t, err)

	_, b, _, err := ProcessIncludes(tempDir, "", []byte("<!-- Include: dirB/header.md -->\n"), tmpl)
	require.NoError(t, err)

	assert.Contains(t, string(a), "Header A")
	assert.Contains(t, string(b), "Header B")
}

// TestSameNameInDifferentDirectories is the bug the test above only half
// covered. One template set is shared by every document in a run, and the cache
// key was the name the directive wrote -- so "partial.md" beside one document
// was the same entry as "partial.md" beside another, and the first one read was
// served to every document that asked. A repository keeping a partial per
// directory published the first one on every page, silently.
func TestSameNameInDifferentDirectories(t *testing.T) {
	tempDir := t.TempDir()

	dirA := filepath.Join(tempDir, "a")
	dirB := filepath.Join(tempDir, "b")
	require.NoError(t, os.MkdirAll(dirA, 0755))
	require.NoError(t, os.MkdirAll(dirB, 0755))

	require.NoError(t, os.WriteFile(filepath.Join(dirA, "partial.md"), []byte("CONTENT-FROM-A"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "partial.md"), []byte("CONTENT-FROM-B"), 0644))

	// One set, as a run has: the documents are in different directories and
	// each writes the same name.
	tmpl := template.New("stdlib")

	tmpl, fromA, _, err := ProcessIncludes(dirA, "", []byte("<!-- Include: partial.md -->\n"), tmpl)
	require.NoError(t, err)

	_, fromB, _, err := ProcessIncludes(dirB, "", []byte("<!-- Include: partial.md -->\n"), tmpl)
	require.NoError(t, err)

	assert.Contains(t, string(fromA), "CONTENT-FROM-A")
	assert.Contains(t, string(fromB), "CONTENT-FROM-B",
		"each document includes the file beside it, not the first one read")
}

func TestProcessIncludesInlineCodeTemplateVar(t *testing.T) {
	tests := []struct {
		name    string
		content string
		data    string
	}{
		{
			name:    "simple_var",
			content: "Inline: `{{ .var }}`",
			data:    "var: hello",
		},
		{
			name:    "nil_map_access",
			content: "Inline: `{{ .data.key }}`",
			data:    "",
		},
		{
			name:    "nil_slice_range",
			content: "Inline: `{{ range .items }}{{ . }}{{ end }}`",
			data:    "",
		},
		{
			name:    "nil_slice_index",
			content: "Inline: `{{ index .items 0 }}`",
			data:    "",
		},
		{
			name:    "nil_func_call",
			content: "Inline: `{{ len .items }}`",
			data:    "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			templatePath := filepath.Join(tempDir, tt.name+".md")
			err := os.WriteFile(templatePath, []byte(tt.content), 0644)
			require.NoError(t, err)

			input := []byte("<!-- Include: " + tt.name + ".md\n" + tt.data + " -->")

			tmpl, output, recurse, err := ProcessIncludes(tempDir, "", input, template.New("test"))
			_ = tmpl
			_ = recurse
			t.Logf("[%s] err: %v, output: %s", tt.name, err, string(output))
		})
	}
}

func TestMultipleIncludesExecute(t *testing.T) {
	tempDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "t1.md"), []byte("Template One: {{ .v1 }}"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "t2.md"), []byte("Template Two: {{ .v2 }}"), 0644))

	input := []byte("<!-- Include: t1.md\nv1: A -->\n<!-- Include: t2.md\nv2: B -->")

	tmpl, output, recurse, err := ProcessIncludes(tempDir, "", input, template.New("test"))
	require.NoError(t, err)
	_ = tmpl
	_ = recurse
	t.Logf("output: %s", string(output))
}

func TestMultipleIncludesWithInlineCode(t *testing.T) {
	tempDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "header.md"), []byte("# Header"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(tempDir, "footer.md"), []byte("# Footer"), 0644))

	input := []byte("<!-- Include: header.md -->\n\nCode snippet: `{{ .unknown.field }}`\n\n<!-- Include: footer.md -->")

	tmpl := template.New("test")
	var recurse bool
	var err error
	for {
		tmpl, input, recurse, err = ProcessIncludes(tempDir, "", input, tmpl)
		require.NoError(t, err)
		if !recurse {
			break
		}
	}

	output := string(input)
	assert.Contains(t, output, "# Header")
	assert.Contains(t, output, "`{{ .unknown.field }}`")
	assert.Contains(t, output, "# Footer")
}

// LoadTemplate returned the whole template set from its cache-hit path, so a
// caller doing tmpl.Execute (as macro.Apply does) rendered an arbitrary member
// of the set instead of the requested template. Which one it picked depended on
// map iteration order, making the failure intermittent.
func TestLoadTemplateReturnsRequestedTemplateOnCacheHit(t *testing.T) {
	templates := template.New("test")
	_, err := templates.New("tpl/wanted").Parse(`WANTED`)
	require.NoError(t, err)
	_, err = templates.New("tpl/other").Parse(`OTHER`)
	require.NoError(t, err)

	// Second call hits the Lookup path, which is the one that regressed.
	for range 2 {
		loaded, err := LoadTemplate("", "", "tpl/wanted.md", "{{", "}}", templates)
		require.NoError(t, err)

		var buf bytes.Buffer
		require.NoError(t, loaded.Execute(&buf, nil))
		assert.Equal(t, "WANTED", buf.String(),
			"Execute on the returned template must render the requested one")
	}
}

// findIncludeDirectiveBounds searched for "-->" from the start of the opener, so
// the two markers could overlap: "<!-->" matched a closer at offset 2, produced a
// five-byte comment, and panicked slicing comment[4:len-3] as [4:2]. Any document
// containing "<!-->" crashed the CLI.
func TestParseIncludeDirectiveDegenerateComments(t *testing.T) {
	for _, in := range []string{
		"<!-->",
		"<!--->",
		"<!---->",
		"<!--",
		"<!-- -->",
		"text <!--> more",
	} {
		t.Run(in, func(t *testing.T) {
			// Must not panic; a non-Include comment simply yields no directive.
			dir, err := ParseIncludeDirective([]byte(in))
			assert.NoError(t, err)
			assert.Nil(t, dir)
		})
	}
}

// LoadTemplate cached parsed templates by path alone, so the same file included
// twice with different Delims: reused the first parse and silently discarded the
// second set of delimiters -- wrong output, no error.
func TestLoadTemplateDistinguishesDelims(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "t.md"), []byte(`VAL={{ .Var }}`), 0o600))

	templates := template.New("test")

	// "none" is how ParseIncludeDirective spells "leave the body literal".
	literal, err := LoadTemplate(dir, "", "t.md", "\x00", "\x01", templates)
	require.NoError(t, err)
	var lb bytes.Buffer
	require.NoError(t, literal.Execute(&lb, map[string]any{"Var": "first"}))
	assert.Equal(t, `VAL={{ .Var }}`, lb.String(), "Delims: none must leave the body literal")

	// Same path, default delimiters: must be parsed separately, not served from
	// the first entry.
	rendered, err := LoadTemplate(dir, "", "t.md", "", "", templates)
	require.NoError(t, err)
	var rb bytes.Buffer
	require.NoError(t, rendered.Execute(&rb, map[string]any{"Var": "second"}))
	assert.Equal(t, `VAL=second`, rb.String(), "the second Delims set must take effect")
}

// A "<!--" quoted in code opens nothing, but it was paired with the next "-->"
// in the document and the scan resumed after that closer -- so when the closer
// belonged to a real directive further on, the directive was passed over and
// never expanded.
func TestIncludeDirectiveAfterStrayOpener(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "inc.md"), []byte("FRAGMENT"), 0o600))

	for name, doc := range map[string]string{
		"in a code span": "Write `<!--` to open a comment.\n\n<!-- Include: inc.md -->\n",
		"in a fence":     "```\n<!--\n```\n\n<!-- Include: inc.md -->\n",
		"two of them":    "`<!--` and `<!--`\n\n<!-- Include: inc.md -->\n",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, []string{"inc.md"}, DirectiveTargets([]byte(doc)))

			_, out, modified, err := ProcessIncludes(dir, "", []byte(doc), template.New("test"))
			require.NoError(t, err)
			assert.True(t, modified)
			assert.Contains(t, string(out), "FRAGMENT")
			assert.NotContains(t, string(out), "Include:")
		})
	}
}

// A footnote's or a definition's later paragraph is indented like a code block
// and is not one, so an include written there is expanded with the others.
func TestProcessIncludesInContinuationParagraphs(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "part.md"), []byte("PART BODY"), 0o600))

	for name, input := range map[string]string{
		"footnote":   "Text[^1].\n\n[^1]: first\n\n    <!-- Include: part.md -->\n",
		"definition": "Term\n: first\n\n    <!-- Include: part.md -->\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, output, _, err := ProcessIncludes(dir, "", []byte(input), template.New("test"))
			require.NoError(t, err)

			assert.Contains(t, string(output), "PART BODY")
			assert.NotContains(t, string(output), "Include:")
		})
	}

	t.Run("an indented block is still a sample", func(t *testing.T) {
		input := "Write:\n\n    <!-- Include: part.md -->\n"

		_, output, _, err := ProcessIncludes(dir, "", []byte(input), template.New("test"))
		require.NoError(t, err)

		assert.Equal(t, input, string(output))
	})
}

func TestProcessIncludesStripsBOM(t *testing.T) {
	dir := t.TempDir()
	// UTF-8 BOM followed by CRLF content, as Windows editors save it.
	content := []byte("\xef\xbb\xbf# Heading\r\n\r\nBody.\r\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bom.md"), content, 0o600))

	_, output, modified, err := ProcessIncludes(dir, "", []byte("<!-- Include: bom.md -->\n"), template.New("test"))
	require.NoError(t, err)
	assert.True(t, modified)
	assert.Equal(t, "# Heading\n\nBody.\n\n", string(output))
}
