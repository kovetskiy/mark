package mark

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kovetskiy/mark/v17/report"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lateLabel is a document whose Label header is below its opening comments:
// published, with a stranded-header warning on line 7.
const lateLabel = outHeader + "<!-- Title: A -->\n\nText.\n\n<!-- Label: late -->\n"

func failOnWarnings(allowed ...report.WarningKind) func(*Config) {
	return func(config *Config) {
		config.Report.FailOnWarnings = true
		config.Report.AllowedWarnings = allowed
	}
}

// TestFailOnWarningsFailsTheRunAfterTheReport: a warning fails the run with a
// *WarningsError naming it, and the report written first says so, without
// listing the warning again among its errors: the github format annotates it
// once.
func TestFailOnWarningsFailsTheRunAfterTheReport(t *testing.T) {
	for _, format := range []report.Format{report.FormatJSON, report.FormatGitHub} {
		t.Run(string(format), func(t *testing.T) {
			out, err := runReport(t, format, map[string]string{"a.md": lateLabel}, failOnWarnings())

			var warningsErr *WarningsError
			require.ErrorAs(t, err, &warningsErr)
			require.Len(t, warningsErr.Warnings, 1)

			warning := warningsErr.Warnings[0]
			assert.Equal(t, report.WarningStrandedHeader, warning.Kind)
			assert.Equal(t, 7, warning.Line)
			assert.Equal(t,
				"1 warning failed the run:\n  "+warning.File+":7: stranded-header: "+warning.Message,
				err.Error())

			if format == report.FormatGitHub {
				assert.Len(t, commandLines(out, "::warning"), 1, out)
				assert.Empty(t, errorLines(out), out)

				return
			}

			var got report.Report
			require.NoError(t, json.Unmarshal([]byte(out), &got), out)
			require.Len(t, got.Pages, 1)
			assert.Equal(t, report.StatusPublished, got.Pages[0].Status)
			assert.Equal(t, []report.Warning{warning}, got.Pages[0].WarningDetails)
			assert.Empty(t, got.Errors, "the warnings are in the report already")
			assert.Equal(t, 1, got.FailedOnWarnings)
		})
	}
}

// TestFailOnWarningsPublishesEveryDocument: a warned document does not stop
// the ones after it, in a real run or a dry run; the run fails at the end.
func TestFailOnWarningsPublishesEveryDocument(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mode   ModeConfig
		status report.Status
	}{
		{"publish", ModeConfig{}, report.StatusPublished},
		{"dry run", ModeConfig{DryRun: true}, report.StatusWouldPublish},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runReport(t, report.FormatJSON, map[string]string{
				"a.md": lateLabel,
				"b.md": outHeader + "<!-- Title: B -->\n\nText.\n",
			}, func(config *Config) {
				failOnWarnings()(config)
				config.Mode = tc.mode
			})
			require.ErrorAs(t, err, new(*WarningsError))

			var got report.Report
			require.NoError(t, json.Unmarshal([]byte(out), &got), out)
			require.Len(t, got.Pages, 2)
			for _, page := range got.Pages {
				assert.Equal(t, tc.status, page.Status, page.File)
			}
			assert.Equal(t, 1, got.FailedOnWarnings)
		})
	}
}

// TestFailOnWarningsAllowsAKind: a warning of an allowed kind does not fail
// the run, and is still reported; an empty entry, as a stray comma leaves,
// is passed over.
func TestFailOnWarningsAllowsAKind(t *testing.T) {
	out, err := runReport(t, report.FormatJSON, map[string]string{"a.md": lateLabel},
		failOnWarnings(report.WarningRename, " ", report.WarningStrandedHeader, ""))
	require.NoError(t, err)

	var got report.Report
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	require.Len(t, got.Pages, 1)
	assert.Len(t, got.Pages[0].WarningDetails, 1)
	assert.Zero(t, got.FailedOnWarnings)
}

// TestFailOnWarningsCountsWhatTheReportLists: a warning with no kind, which
// no kind allows, fails the run, and so does one about a document the run
// stopped before reaching, which the report lists apart.
func TestFailOnWarningsCountsWhatTheReportLists(t *testing.T) {
	results := report.New()
	results.AddPage(report.Page{File: "a.md", Status: report.StatusPublished, Warnings: []string{"kindless"}})

	run := &publishRun{results: results, warnings: map[string]*report.Warnings{}}
	run.warningsFor("b.md").Add(report.WarningPlacement, "unreached")
	run.flushWarnings()

	config := ReportConfig{FailOnWarnings: true}
	allowed := map[report.WarningKind]bool{}
	for _, kind := range report.WarningKinds() {
		allowed[kind] = true
	}
	assert.Equal(t, []report.Warning{{File: "a.md", Message: "kindless"}},
		config.warningsError(results, allowed, nil).Warnings)

	delete(allowed, report.WarningPlacement)
	got := config.warningsError(results, allowed, nil)
	require.NotNil(t, got)
	assert.Equal(t, []report.Warning{
		{File: "a.md", Message: "kindless"},
		{Kind: report.WarningPlacement, File: "b.md", Message: "unreached"},
	}, got.Warnings)
	assert.Equal(t, got.Warnings[1:], results.Unprocessed)
}

// TestFailOnWarningsPassesOverAnUnsynchronizedDocument: the warnings of a
// document that opted out of being published do not fail the run, as the
// github format does not annotate them; the json report still lists them.
func TestFailOnWarningsPassesOverAnUnsynchronizedDocument(t *testing.T) {
	draft := outHeader + "<!-- Title: A -->\n<!-- Synchronized: false -->\n\nText.\n\n<!-- Label: late -->\n"

	out, err := runReport(t, report.FormatGitHub, map[string]string{"a.md": draft}, failOnWarnings())
	require.NoError(t, err)
	assert.Empty(t, out)

	out, err = runReport(t, report.FormatJSON, map[string]string{"a.md": draft}, failOnWarnings())
	require.NoError(t, err)
	assert.Contains(t, out, `"kind": "stranded-header"`)
}

// TestFailOnWarningsWithoutWarnings: a run with nothing to warn about passes.
func TestFailOnWarningsWithoutWarnings(t *testing.T) {
	_, err := runReport(t, report.FormatURL, map[string]string{
		"a.md": outHeader + "<!-- Title: A -->\n\nText.\n",
	}, failOnWarnings())
	require.NoError(t, err)
}

// TestFailOnWarningsNamesTheSource: a warning is named by its document's
// source, as the report names it, without the line of the file mark read.
func TestFailOnWarningsNamesTheSource(t *testing.T) {
	_, err := runReport(t, report.FormatURL, map[string]string{"a.md": lateLabel}, func(config *Config) {
		failOnWarnings()(config)
		config.Report.SourcePath = func(string) string { return "templates/a.md.tmpl" }
	})

	var warningsErr *WarningsError
	require.ErrorAs(t, err, &warningsErr)
	require.Len(t, warningsErr.Warnings, 1)
	assert.Equal(t, "templates/a.md.tmpl", warningsErr.Warnings[0].Source)
	assert.True(t, strings.HasPrefix(err.Error(), "1 warning failed the run:\n  templates/a.md.tmpl: stranded-header: "), err.Error())
}

// TestAllowedWarningsRefusals: a kind report.WarningKinds does not list, or
// AllowedWarnings without FailOnWarnings, is refused before anything is
// published.
func TestAllowedWarningsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		adjust func(*Config)
		want   string
	}{
		{
			name:   "unknown kind",
			adjust: failOnWarnings("no-such-kind"),
			want:   `unknown warning kind "no-such-kind"`,
		},
		{
			name: "without FailOnWarnings",
			adjust: func(config *Config) {
				config.Report.AllowedWarnings = []report.WarningKind{report.WarningRename}
			},
			want: "requires Report.FailOnWarnings",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := outputServer(t)
			dir := t.TempDir()
			writeFile(t, dir, "a.md", lateLabel)

			config := publishConfig(server.URL, dir+"/*.md")
			config.Report.OutputFormat = report.FormatJSON
			tc.adjust(&config)

			err := Run(t.Context(), config)
			require.ErrorContains(t, err, tc.want)
			assert.Zero(t, server.CountRequests("POST", "/content"), "nothing is published")
		})
	}
}

// TestFailOnWarningsJoinsTheFilesThatFailed: under ContinueOnError the run's
// own *FilesFailedError and the *WarningsError are both returned, and the
// warnings of the document that failed are among them, as the report has
// them.
func TestFailOnWarningsJoinsTheFilesThatFailed(t *testing.T) {
	out, err := runReport(t, report.FormatJSON, map[string]string{
		"a.md":   lateLabel,
		"bad.md": outHeader + "<!-- Title: Bad -->\n<!-- Attachment: missing.png -->\n\nText.\n\n<!-- Label: late -->\n",
	}, func(config *Config) {
		failOnWarnings()(config)
		config.ContinueOnError = true
	})

	var failed *FilesFailedError
	require.ErrorAs(t, err, &failed)
	require.Len(t, failed.Errors, 1)

	var warningsErr *WarningsError
	require.ErrorAs(t, err, &warningsErr)
	require.Len(t, warningsErr.Warnings, 2)
	assert.True(t, strings.HasSuffix(warningsErr.Warnings[0].File, "a.md"))
	assert.True(t, strings.HasSuffix(warningsErr.Warnings[1].File, "bad.md"))

	var got report.Report
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.Equal(t, report.StatusFailed, got.Pages[1].Status)
	assert.Empty(t, got.Errors, "the failed file and the warnings are each in the report already")
}

// TestWarningsErrorMessage: a line names a file only when the warning has one,
// and a line only when it is known.
func TestWarningsErrorMessage(t *testing.T) {
	err := &WarningsError{Warnings: []report.Warning{
		{Kind: report.WarningUnknownKey, File: "a.md", Line: 3, Message: "one"},
		{Kind: report.WarningPlacement, File: "b.md", Message: "two"},
		{Kind: report.WarningAttachment, Message: "three"},
	}}

	assert.Equal(t,
		"3 warnings failed the run:\n  a.md:3: unknown-key: one\n  b.md: placement: two\n  attachment: three",
		err.Error())
	assert.True(t, errors.As(error(err), new(*WarningsError)))
}
