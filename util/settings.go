package util

// publishFlagOf is the mark publish flag that sets each mark.Config field, by
// its path from the Config, so that a run names its settings as flags.
var publishFlagOf = map[string]string{
	"Files":               "--files",
	"Paths":               "--files-from",
	"ParentsFromPath":     "--parents-from-path",
	"ParentsFromPathRoot": "--parents-from-path-root",

	"Mode.CompileOnly": "--compile-only",

	"Page.PageID":            "--url",
	"Page.Space":             "--space",
	"Page.TitleFromH1":       "--title-from-h1",
	"Page.TitleFromFilename": "--title-from-filename",
	"Page.ContentAppearance": "--content-appearance",

	"Links.CheckLinks":          "--check-links",
	"Links.CheckLinksWarnOnly":  "--check-links-warn-only",
	"Links.StagedRoot":          "--links-staged-root",
	"Links.SourceRoot":          "--links-source-root",
	"Links.SourceRootCheckOnly": "--links-source-root-check-only",

	"Rendering.MermaidEngine":  "--mermaid-engine",
	"Rendering.MermaidOutput":  "--mermaid-output",
	"Rendering.MermaidBundle":  "--mermaid-bundle",
	"Rendering.MermaidScale":   "--mermaid-scale",
	"Rendering.D2Output":       "--d2-output",
	"Rendering.D2Layout":       "--d2-layout",
	"Rendering.D2Scale":        "--d2-scale",
	"Rendering.MathOutput":     "--math-output",
	"Rendering.MathScale":      "--math-scale",
	"Rendering.Features":       "--features",
	"Rendering.ImageAlign":     "--image-align",
	"Rendering.ImageMaxWidth":  "--image-max-width",
	"Rendering.AttachmentRoot": "--attachment-root",

	"Report.OutputFormat": "--output-format",

	"Tracking.TrackPages":           "--track-pages",
	"Tracking.ManifestPage":         "--manifest-page",
	"Tracking.ManifestPageOptional": "--manifest-page-optional",
	"Tracking.ManifestPrefix":       "--manifest-prefix",
	"Tracking.OnOrphan":             "--on-orphan",
	"Tracking.OrphanUnder":          "--orphan-under",
	"Tracking.Partial":              "--partial",
	"Tracking.NoOverwrite":          "--no-overwrite",
}

// publishFlagName is mark.PublishConfig.SettingName for the command line;
// a field no flag sets keeps its path.
func publishFlagName(field string) string {
	return publishFlagOf[field]
}
