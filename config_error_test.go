package mark

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/page"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestConfigErrorsNameFieldsOnly: each setting Run refuses before anything is
// published is a *ConfigError naming the field, the other settings involved
// and the flag that sets it, and its message names Config fields and no flag.
func TestConfigErrorsNameFieldsOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.md", markdownWithTitle("A"))
	writeFile(t, dir, "b.md", markdownWithTitle("B"))
	doc := Document{Path: "doc.md", Content: []byte(markdownWithTitle("Doc"))}

	cases := map[string]struct {
		change func(*Config)
		field  string
		fields []string
	}{
		"offline without compile": {
			func(c *Config) { c.Mode.Offline = true }, "Mode.Offline", []string{"Mode.CompileOnly"},
		},
		"unknown content appearance": {
			func(c *Config) { c.Page.ContentAppearance = "wide" }, "Page.ContentAppearance", nil,
		},
		"unknown mermaid engine": {
			func(c *Config) { c.Rendering.MermaidEngine = "ink" }, "Rendering.MermaidEngine", nil,
		},
		"unknown d2 output": {
			func(c *Config) { c.Rendering.D2Output = "gif" }, "Rendering.D2Output", nil,
		},
		"unknown d2 layout": {
			func(c *Config) { c.Rendering.D2Layout = "circle" }, "Rendering.D2Layout", nil,
		},
		"missing attachment root": {
			func(c *Config) { c.Rendering.AttachmentRoot = "no-such-directory" }, "Rendering.AttachmentRoot", nil,
		},
		"mermaid bundle as png": {
			func(c *Config) { c.Rendering.MermaidBundle = true },
			"Rendering.MermaidBundle", []string{"Rendering.MermaidOutput"},
		},
		"unknown feature": {
			func(c *Config) { c.Rendering.Features = []string{"nonesuch"} }, "Rendering.Features", nil,
		},
		"negative d2 scale": {
			func(c *Config) {
				c.Rendering.Features = []string{"d2"}
				c.Rendering.D2Scale = -1
			}, "Rendering.D2Scale", nil,
		},
		"negative mermaid scale": {
			func(c *Config) {
				c.Rendering.Features = []string{"mermaid"}
				c.Rendering.MermaidScale = -1
			}, "Rendering.MermaidScale", nil,
		},
		"infinite math scale": {
			func(c *Config) {
				c.Rendering.Features = []string{"math"}
				c.Rendering.MathScale = math.Inf(1)
			}, "Rendering.MathScale", nil,
		},
		"unknown image alignment": {
			func(c *Config) { c.Rendering.ImageAlign = "middle" }, "Rendering.ImageAlign", nil,
		},
		"negative image width": {
			func(c *Config) { c.Rendering.ImageMaxWidth = -1 }, "Rendering.ImageMaxWidth", nil,
		},
		"unknown report format": {
			func(c *Config) { c.Report.OutputFormat = "yaml" }, "Report.OutputFormat", nil,
		},
		"unknown orphan action": {
			func(c *Config) { c.Tracking.OnOrphan = "shred" }, "Tracking.OnOrphan", nil,
		},
		"unusable manifest prefix": {
			func(c *Config) { c.Tracking.ManifestPrefix = "not a key" }, "Tracking.ManifestPrefix", nil,
		},
		"orphan action without tracking": {
			func(c *Config) { c.Tracking.OnOrphan = "delete" }, "Tracking.OnOrphan", []string{"Tracking.TrackPages"},
		},
		"parents from paths without a root": {
			func(c *Config) {
				c.Files = ""
				c.Paths = []string{filepath.Join(dir, "a.md")}
				c.ParentsFromPath = true
			}, "ParentsFromPath", []string{"Paths", "ParentsFromPathRoot", "Files"},
		},
		"partial without tracking": {
			func(c *Config) { c.Tracking.Partial = true }, "Tracking.Partial", []string{"Tracking.TrackPages"},
		},
		"partial removal of a pattern": {
			func(c *Config) {
				c.Tracking.TrackPages = true
				c.Tracking.Partial = true
				c.Tracking.OnOrphan = "archive"
			}, "Tracking.OnOrphan", []string{"Tracking.Partial", "Files", "Paths"},
		},
		"rename similarity out of range": {
			func(c *Config) { c.Tracking.RenameSimilarity = 2 }, "Tracking.RenameSimilarity", nil,
		},
		"rename similarity without tracking": {
			func(c *Config) { c.Tracking.RenameSimilarity = 0.5 },
			"Tracking.RenameSimilarity", []string{"Tracking.TrackPages"},
		},
		"no overwrite without tracking": {
			func(c *Config) { c.Tracking.NoOverwrite = true }, "Tracking.NoOverwrite", []string{"Tracking.TrackPages"},
		},
		"optional manifest page without one": {
			func(c *Config) {
				c.Tracking.TrackPages = true
				c.Tracking.ManifestPageOptional = true
			}, "Tracking.ManifestPageOptional", []string{"Tracking.ManifestPage"},
		},
		"manifest page without tracking": {
			func(c *Config) { c.Tracking.ManifestPage = "Home" }, "Tracking.ManifestPage", []string{"Tracking.TrackPages"},
		},
		"manifest prefix without tracking": {
			func(c *Config) { c.Tracking.ManifestPrefix = "team.docs" },
			"Tracking.ManifestPrefix", []string{"Tracking.TrackPages"},
		},
		"document scope without tracking": {
			func(c *Config) { c.DocumentScope = "documents://adr" }, "DocumentScope", []string{"Tracking.TrackPages"},
		},
		"document keys without partial": {
			func(c *Config) {
				c.Tracking.TrackPages = true
				c.DocumentKeys = []string{"a.md"}
			}, "DocumentKeys", []string{"Tracking.Partial", "DocumentScope"},
		},
		"document keys holding an empty key": {
			func(c *Config) {
				c.Tracking.TrackPages = true
				c.Tracking.Partial = true
				c.DocumentScope = "documents://adr"
				c.DocumentKeys = []string{""}
			}, "DocumentKeys", nil,
		},
		"document keys with nothing to publish": {
			func(c *Config) {
				c.Files = ""
				c.Tracking.TrackPages = true
				c.Tracking.Partial = true
				c.DocumentScope = "documents://adr"
				c.DocumentKeys = []string{"a.md"}
			}, "DocumentKeys", nil,
		},
		"documents alone without a hierarchy root": {
			func(c *Config) {
				c.Files = ""
				c.Documents = []Document{doc}
				c.ParentsFromPath = true
			}, "ParentsFromPath", []string{"Documents", "ParentsFromPathRoot", "Files"},
		},
		"document from an FS under a directory root": {
			func(c *Config) {
				c.Rendering.AttachmentRoot = attachment.Boundary(dir)
				c.Documents = []Document{{Path: "doc.md", Content: doc.Content, FS: fstest.MapFS{}}}
			}, "Rendering.AttachmentRoot", nil,
		},
		"unscoped documents removing orphans": {
			func(c *Config) {
				c.Files = ""
				c.Tracking.TrackPages = true
				c.Tracking.OnOrphan = "delete"
				c.Documents = []Document{doc}
			}, "Tracking.OnOrphan", []string{"DocumentScope"},
		},
		"one page for many files": {
			func(c *Config) { c.Page.PageID = "123" }, "Page.PageID", []string{"Files"},
		},
		"one page for many files and paths": {
			func(c *Config) {
				c.Page.PageID = "123"
				c.Paths = []string{filepath.Join(dir, "a.md")}
			}, "Page.PageID", []string{"Files", "Paths"},
		},
		"one page for many documents": {
			func(c *Config) {
				c.Files = ""
				c.Page.PageID = "123"
				c.Documents = []Document{doc, {Path: "other.md", Content: doc.Content}}
			}, "Page.PageID", nil,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			config := Config{Files: filepath.Join(dir, "*.md")}
			tc.change(&config)

			err := Run(context.Background(), config)

			var refused *ConfigError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, tc.field, refused.Field)
			assert.Equal(t, tc.fields, refused.Fields)
			assert.True(t, strings.HasPrefix(err.Error(), tc.field+" "), err.Error())
			assert.NotContains(t, err.Error(), "--", "a library message names no flag")

			// Every setting in the message is named as SettingName names it.
			config.SettingName = func(field string) string { return "<" + field + ">" }
			err = Run(context.Background(), config)
			require.ErrorAs(t, err, &refused)
			assert.True(t, strings.HasPrefix(err.Error(), "<"+tc.field+"> "), err.Error())
			for _, field := range tc.fields {
				assert.Contains(t, err.Error(), "<"+field+">")
			}
		})
	}
}

// TestConfigErrorKeepsItsCause: a refusal with a cause beyond the setting
// unwraps to it, and says it once.
func TestConfigErrorKeepsItsCause(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.md", markdownWithTitle("A"))

	config := Config{Files: filepath.Join(dir, "*.md")}
	config.Tracking = TrackingConfig{TrackPages: true, Partial: true, OnOrphan: "archive"}

	err := Run(context.Background(), config)
	require.ErrorIs(t, err, ErrPartialPattern)
	assert.Equal(t, 1, strings.Count(err.Error(), ErrPartialPattern.Error()), err.Error())
}

// TestConfigErrorMessage: the message is the setting as named, then Reason,
// then the cause, leaving out what is empty; and errors.Is reaches the cause.
func TestConfigErrorMessage(t *testing.T) {
	cause := page.ErrScopeNotFound

	cases := map[string]struct {
		err  error
		want string
	}{
		"field alone":           {&ConfigError{Field: "Page.Space"}, "Page.Space"},
		"field and reason":      {&ConfigError{Field: "Page.Space", Reason: "is not set"}, "Page.Space is not set"},
		"field and cause":       {&ConfigError{Field: "Page.Space", Err: cause}, "Page.Space: " + cause.Error()},
		"reason and cause":      {&ConfigError{Field: "Page.Space", Reason: "is bad", Err: cause}, "Page.Space is bad: " + cause.Error()},
		"fields are not listed": {&ConfigError{Field: "A", Fields: []string{"B"}, Reason: "requires B"}, "A requires B"},
		"named":                 {namer(strings.ToUpper).refuse("a", cause, "needs %s", setting("b")), "A needs B: " + cause.Error()},
		"unnamed falls back":    {namer(func(string) string { return "" }).refuse("a", nil, "is bad"), "a is bad"},
		"link error":            {&LinkConfigError{Field: "Links.SourceRoot", Flag: "--links-source-root", Reason: "is bad", Err: cause}, "Links.SourceRoot is bad: " + cause.Error()},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.EqualError(t, tc.err, tc.want)

			var refused *ConfigError
			require.ErrorAs(t, tc.err, &refused)
			assert.Equal(t, tc.want, refused.Error())
			assert.Equal(t, strings.Contains(tc.want, cause.Error()), errors.Is(tc.err, cause))
		})
	}
}
