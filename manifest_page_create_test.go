package mark

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kovetskiy/mark/v17/confluence/confluencetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createManifestConfig is optionalManifestConfig creating the missing
// manifest page instead.
func createManifestConfig(server *confluencetest.Server, dir string, out io.Writer) Config {
	config := optionalManifestConfig(server, dir, out)
	config.Tracking.ManifestPageOptional = false
	config.Tracking.ManifestPageCreate = true
	return config
}

// pageCreates counts the pages created on server, apart from properties.
func pageCreates(server *confluencetest.Server) int {
	creates := 0
	for _, request := range server.Requests() {
		if request.Method == http.MethodPost && strings.TrimSuffix(request.Path, "/") == "/rest/api/content" {
			creates++
		}
	}

	return creates
}

// TestManifestPageCreateTracksTheFirstRun: the missing manifest page is
// created at the top level of the space and holds the mapping of the run that
// created it, so the next run follows a retitled document to its page.
func TestManifestPageCreateTracksTheFirstRun(t *testing.T) {
	server, _ := docsSpace(t)
	dir := t.TempDir()
	writeFile(t, dir, "guide.md", "<!-- Space: DOCS -->\n<!-- Parent: Parent -->\n<!-- Title: Guide -->\n\nA guide.\n")

	var out bytes.Buffer
	config := createManifestConfig(server, dir, &out)
	require.NoError(t, Run(context.Background(), config))
	assert.Empty(t, parseReport(t, &out).Untracked)

	handbook := mustFind(t, server, "Handbook")
	assert.Empty(t, server.Page(handbook).ParentID)
	assert.Contains(t, server.Page(handbook).Body, "page manifest of space DOCS")
	assert.Positive(t, manifestShards(server, handbook))
	guide := mustFind(t, server, "Guide")

	writeFile(t, dir, "guide.md", "<!-- Space: DOCS -->\n<!-- Parent: Parent -->\n<!-- Title: Guide Renamed -->\n\nA guide.\n")
	out.Reset()
	require.NoError(t, Run(context.Background(), config))

	assert.Equal(t, guide, mustFind(t, server, "Guide Renamed"))
	assert.Empty(t, pageIDTitled(t, server, "Guide"))
	assert.Equal(t, handbook, mustFind(t, server, "Handbook"))
}

// TestManifestPageCreateDocumentOfTheSameTitle: a document titled as the
// manifest page creates its page as any document does, under its parent, and
// the mapping is kept on it rather than on a page created beside it.
func TestManifestPageCreateDocumentOfTheSameTitle(t *testing.T) {
	const handbookDoc = "<!-- Space: DOCS -->\n<!-- Parent: Parent -->\n<!-- Title: Handbook -->\n\nThe handbook.\n"
	const guideDoc = "<!-- Space: DOCS -->\n<!-- Parent: Handbook -->\n<!-- Title: Guide -->\n\nA guide.\n"

	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{"alone", map[string]string{"handbook.md": handbookDoc}},
		// Sorted first, so the manifest page is its parent before its document.
		{"after a child", map[string]string{"handbook.md": handbookDoc, "a-guide.md": guideDoc}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := docsSpace(t)
			parent := mustFind(t, server, "Parent")
			dir := t.TempDir()
			for name, content := range tc.files {
				writeFile(t, dir, name, content)
			}

			var out bytes.Buffer
			require.NoError(t, Run(context.Background(), createManifestConfig(server, dir, &out)))

			parsed := parseReport(t, &out)
			assert.Empty(t, parsed.Untracked)
			assert.Empty(t, parsed.Errors)
			assert.Equal(t, len(tc.files), pageCreates(server), "only the documents' pages are created")

			handbook := mustFind(t, server, "Handbook")
			assert.Equal(t, 1, countPagesTitled(t, server, "Handbook"))
			assert.Equal(t, parent, server.Page(handbook).ParentID)
			assert.Contains(t, server.Page(handbook).Body, "The handbook.")
			assert.Positive(t, manifestShards(server, handbook))
		})
	}
}

// TestManifestPageCreateDryRun: a dry run creates nothing, and previews the
// space as tracked, as the real run would be, rather than as untracked.
func TestManifestPageCreateDryRun(t *testing.T) {
	for _, mode := range []ModeConfig{{DryRun: true}, {CompileOnly: true}} {
		server, api := docsSpace(t)
		dir := t.TempDir()
		writeFile(t, dir, "guide.md", "<!-- Space: DOCS -->\n<!-- Title: Guide -->\n\nA guide.\n")

		var out bytes.Buffer
		config := createManifestConfig(server, dir, &out)
		config.Mode = mode
		require.NoError(t, Run(context.Background(), config))

		assert.Empty(t, parseReport(t, &out).Untracked)
		assert.Equal(t, 0, pageCreates(server))

		spaceID, err := api.GetSpaceID(context.Background(), "DOCS")
		require.NoError(t, err)
		assert.Equal(t, 0, manifestShards(server, spaceID))
	}
}

// TestManifestPageCreateRefusals: the settings it cannot work with are
// refused before anything is published.
func TestManifestPageCreateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		page     string
		optional bool
		want     string
	}{
		{"no page", " ", false,
			"--manifest-page-create (Tracking.ManifestPageCreate) requires --manifest-page (Tracking.ManifestPage)"},
		{"optional", "Handbook", true,
			"--manifest-page-create (Tracking.ManifestPageCreate) cannot be combined with --manifest-page-optional"},
		{"id", "12345", false,
			`--manifest-page-create (Tracking.ManifestPageCreate) needs --manifest-page (Tracking.ManifestPage) to be a title, and "12345"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := docsSpace(t)
			dir := t.TempDir()
			writeFile(t, dir, "guide.md", "<!-- Space: DOCS -->\n<!-- Title: Guide -->\n\nA guide.\n")

			config := createManifestConfig(server, dir, io.Discard)
			config.Tracking.ManifestPage = tc.page
			config.Tracking.ManifestPageOptional = tc.optional

			err := Run(context.Background(), config)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Equal(t, 0, pageCreates(server))
		})
	}
}
