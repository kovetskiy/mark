package util

import (
	"os"
	"path/filepath"
	"testing"

	mark "github.com/kovetskiy/mark/v17"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// warnedDocument is a document whose Label header is below its opening
// comments, which compiles with a stranded-header warning.
func warnedDocument(t *testing.T) string {
	t.Helper()

	document := filepath.Join(t.TempDir(), "page.md")
	require.NoError(t, os.WriteFile(document,
		[]byte("<!-- Space: DOCS -->\n<!-- Title: Page -->\n\nBody.\n\n<!-- Label: late -->\n"), 0o600))

	return document
}

// TestFailOnWarningsFlag: --fail-on-warnings fails a run with a warning,
// naming it.
func TestFailOnWarningsFlag(t *testing.T) {
	noDefaultConfig(t)
	document := warnedDocument(t)

	_, _, err := runMark(t, "--color", "never", "publish", "--compile-only",
		"--fail-on-warnings", "--files", document)

	var warningsErr *mark.WarningsError
	require.ErrorAs(t, err, &warningsErr)
	assert.ErrorContains(t, err, "1 warning failed the run:\n  "+document+":6: stranded-header: ")
}

// TestAllowWarningFromTheConfigurationFile: --allow-warning, given in the
// file as a comma-separated value with a stray comma, lets its kind through.
func TestAllowWarningFromTheConfigurationFile(t *testing.T) {
	noDefaultConfig(t)
	config := writeConfig(t, t.TempDir(), "mark.toml",
		"fail-on-warnings = true\nallow-warning = \"rename,stranded-header,\"\n")

	_, _, err := runMark(t, "-c", config, "--color", "never", "publish", "--compile-only",
		"--files", warnedDocument(t))
	require.NoError(t, err)
}

// TestAllowWarningFlagRefusesAnUnknownKind names the flag.
func TestAllowWarningFlagRefusesAnUnknownKind(t *testing.T) {
	noDefaultConfig(t)

	_, _, err := runMark(t, "--color", "never", "publish", "--compile-only",
		"--fail-on-warnings", "--allow-warning", "no-such-kind", "--files", warnedDocument(t))
	require.ErrorContains(t, err, "--allow-warning")
}
