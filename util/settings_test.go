package util

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	mark "github.com/kovetskiy/mark/v17"
	"github.com/kovetskiy/mark/v17/report"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRefusedSettingsNameFlags: a setting mark refuses is named on the command
// line by its flag, and so are the others involved, while what the user typed
// comes through as typed.
func TestRefusedSettingsNameFlags(t *testing.T) {
	noDefaultConfig(t)

	cases := map[string]struct {
		args []string
		want string
	}{
		"manifest prefix without tracking": {
			[]string{"--manifest-prefix", "team.docs"},
			"--manifest-prefix requires --track-pages: it names the page manifest's properties",
		},
		"partial without tracking": {
			[]string{"--partial"},
			"--partial requires --track-pages: it is about the page manifest, which only --track-pages keeps",
		},
		"orphan action without tracking": {
			[]string{"--on-orphan", "delete"},
			"--on-orphan delete requires --track-pages",
		},
		"partial removal of a pattern": {
			[]string{"--track-pages", "--partial", "--on-orphan", "archive", "--files", "Files/*.md"},
			`--on-orphan archive with --partial and the --files pattern "Files/*.md" needs the files named in --files-from, ` +
				"or --files as one file: a partial run",
		},
		"a staged root alone": {
			[]string{"--links-staged-root", "."},
			"--links-staged-root requires --links-source-root: ",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			args := append([]string{"--color", "never", "publish", "--compile-only", "--files", "*.md"}, tc.args...)
			_, _, err := runMark(t, args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)

			var refused *mark.ConfigError
			assert.ErrorAs(t, err, &refused)
		})
	}
}

// TestDocumentFailureNamesFlags: a file that fails under --continue-on-error
// names the settings involved by flag in the report's reason and in the log,
// not only in the error the run ends with.
func TestDocumentFailureNamesFlags(t *testing.T) {
	noDefaultConfig(t)

	dir := t.TempDir()
	document := filepath.Join(dir, "page.md")
	require.NoError(t, os.WriteFile(document, []byte("<!-- Title: Page -->\n\nBody.\n"), 0o600))
	reportFile := filepath.Join(dir, "report.json")

	_, logged, err := runMark(t, "--color", "never", "publish", "--compile-only", "--continue-on-error",
		"--output-format", "json", "--report-file", reportFile, "--files", document)
	require.Error(t, err)
	assert.Contains(t, logged, "--space is not set")
	assert.NotContains(t, logged, "Page.Space")

	written, err := os.ReadFile(reportFile)
	require.NoError(t, err)
	var parsed report.Report
	require.NoError(t, json.Unmarshal(written, &parsed), string(written))
	require.Len(t, parsed.Pages, 1)
	assert.Equal(t, "--space is not set, and the document has no Space header", parsed.Pages[0].Reason)
}

// TestPublishFlagsNameConfigFields: every entry of the table is a field of
// mark.Config and a flag of mark publish.
func TestPublishFlagsNameConfigFields(t *testing.T) {
	var names []string
	for _, flag := range publishFlags(&configFile{}) {
		for _, name := range flag.Names() {
			names = append(names, "--"+name)
		}
	}

	for field, flag := range publishFlagOf {
		assert.True(t, slices.Contains(names, flag), "%s for %s is not a mark publish flag", flag, field)

		value := reflect.ValueOf(mark.Config{})
		for part := range strings.SplitSeq(field, ".") {
			value = value.FieldByName(part)
			require.True(t, value.IsValid(), "%s (%s) is not a mark.Config field", field, flag)
		}
	}
}

// TestPublishFlagsCoverNamedFields: every setting mark names through
// SettingName has a flag in the table, so the command line never names a
// setting by its Config path; the fields here have no flag of mark publish.
func TestPublishFlagsCoverNamedFields(t *testing.T) {
	libraryOnly := []string{"Documents", "DocumentScope", "DocumentKeys", "Mode.Offline", "Tracking.RenameSimilarity"}

	sources, err := filepath.Glob(filepath.Join("..", "*.go"))
	require.NoError(t, err)

	named := regexp.MustCompile(`\b(?:refuse|refuseLink|setting|name)\("([A-Z][A-Za-z0-9.]*)"|\{"([A-Z][A-Za-z0-9]*\.[A-Z][A-Za-z0-9]*)", [a-z]`)

	found := 0
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}

		text, err := os.ReadFile(source)
		require.NoError(t, err)

		for _, match := range named.FindAllStringSubmatch(string(text), -1) {
			field := match[1] + match[2]
			found++
			if slices.Contains(libraryOnly, field) {
				continue
			}
			assert.Contains(t, publishFlagOf, field, "%s names %s, which publishFlagOf has no flag for", source, field)
		}
	}

	require.NotZero(t, found, "the pattern no longer finds the settings mark names")
}
