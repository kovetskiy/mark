package util

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kovetskiy/mark/v17"
	"github.com/kovetskiy/mark/v17/d2"
	"github.com/kovetskiy/mark/v17/export"
	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/internal/rendercheck"
	markdown "github.com/kovetskiy/mark/v17/markdown"
	"github.com/kovetskiy/mark/v17/mermaid"
	"github.com/kovetskiy/mark/v17/metadata"

	"github.com/urfave/cli/v3"
)

// KnownFeatures are the feature names --features accepts besides "none".
//
// Deprecated: markdown owns the list, and the command line reads it from there;
// use markdown.KnownFeatures. Changing this copy changes nothing.
var KnownFeatures = markdown.KnownFeatures()

// noFeatures is the --features value that switches off every optional
// feature. An empty list cannot say that: urfave reads an empty
// MARK_FEATURES or features = [] as no value at all, and keeps the defaults.
const noFeatures = rendercheck.NoFeatures

// EnabledFeatures is the --features list mark compiles with: none of them for
// "none", which checkPublishFlags has made sure stands alone.
func EnabledFeatures(command *cli.Command) []string {
	features := command.StringSlice("features")
	if slices.Equal(features, []string{noFeatures}) {
		return []string{}
	}

	return features
}

// globalFlags are the flags every command shares, on the root and persistent,
// so they work before or after the command's name. Their settings in the file
// are held until the file is known; see configFile.hold.
func globalFlags(config *configFile) []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:        "config",
			Aliases:     []string{"c"},
			Value:       ConfigFilePath(),
			Usage:       "use the specified configuration file.",
			TakesFile:   true,
			Sources:     cli.NewValueSourceChain(cli.EnvVar("MARK_CONFIG")),
			Destination: config.path,
		},
		&cli.StringFlag{
			Name:    "username",
			Aliases: []string{"u"},
			Value:   "",
			Usage:   "use specified username to authenticate with Confluence.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_USERNAME"), config.hold(config.value("username"))),
		},
		&cli.StringFlag{
			Name:    "password",
			Aliases: []string{"p"},
			Value:   "",
			Usage:   "use specified token to authenticate with Confluence. Specify - as password to read password from stdin, or your Personal access token. Username is not mandatory if personal access token is provided. For more info please see: https://developer.atlassian.com/server/confluence/confluence-server-rest-api/#authentication.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PASSWORD"), config.hold(config.value("password"))),
		},
		&cli.StringFlag{
			Name:    "password-command",
			Value:   "",
			Usage:   "run the specified command and use the first line of its stdout as the token to authenticate with Confluence. Runs without a shell. Mutually exclusive with password.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PASSWORD_COMMAND"), config.hold(config.value("password-command"))),
		},
		&cli.StringFlag{
			Name:    "base-url",
			Aliases: []string{"b"},
			Value:   "",
			Usage:   "base URL for Confluence. Alternative to the base-url config file key.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_BASE_URL"), config.hold(config.value("base-url"))),
		},
		&cli.BoolFlag{
			Name:    "insecure-skip-tls-verify",
			Value:   false,
			Usage:   "skip TLS certificate verification (useful for self-signed certificates)",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_INSECURE_SKIP_TLS_VERIFY"), config.hold(config.value("insecure-skip-tls-verify"))),
		},
		&cli.StringFlag{
			Name:    "log-level",
			Value:   "info",
			Usage:   "set the log level. Possible values: TRACE, DEBUG, INFO, WARNING, ERROR, FATAL.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_LOG_LEVEL"), config.hold(config.value("log-level"))),
		},
		&cli.StringFlag{
			Name:    "color",
			Value:   "auto",
			Usage:   "display logs in color. Possible values: auto, never.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_COLOR"), config.hold(config.value("color"))),
		},
	}
}

// publishFlags are the flags of "mark publish".
func publishFlags(config *configFile) []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:      "files",
			Aliases:   []string{"f"},
			Value:     "",
			Usage:     "use specified markdown file(s) for converting to html. Supports file globbing patterns (needs to be quoted).",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_FILES"), config.value("files")),
		},
		&cli.StringFlag{
			Name:      "files-from",
			Usage:     "read markdown file paths to publish from this file, one per line, or from standard input for \"-\". Each is taken as written, with no glob meaning, beside any --files pattern. A path that does not exist is not published but still named, so with --partial a deleted file listed there is looked for: pipe in git diff --no-renames --name-only -- '*.md', which names a renamed file under its old path too; every listed file that exists is published, so limit the list to Markdown.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_FILES_FROM"), config.value("files-from")),
		},
		&cli.BoolFlag{
			Name:    "continue-on-error",
			Value:   false,
			Usage:   "don't exit if an error occurs while processing a file, continue processing remaining files.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_CONTINUE_ON_ERROR"), config.value("continue-on-error")),
		},
		&cli.BoolFlag{
			Name:    "compile-only",
			Value:   false,
			Usage:   "show resulting HTML and don't update Confluence page content. With --output-format json or github, the HTML is shown only when --report-file is set, so that the report on standard output stands alone.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_COMPILE_ONLY"), config.value("compile-only")),
		},
		&cli.BoolFlag{
			Name:    "dry-run",
			Aliases: []string{"n"},
			Value:   false,
			Usage:   "resolve page and ancestry, show resulting HTML and exit. With --changes-only, say which pages would change and show the HTML of only those. With --output-format json or github, the HTML is shown only when --report-file is set, so that the report on standard output stands alone.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_DRY_RUN"), config.value("dry-run")),
		},
		&cli.BoolFlag{
			Name:    "edit-lock",
			Value:   false,
			Aliases: []string{"k"},
			Usage:   "lock page editing to current user only to prevent accidental manual edits over Confluence Web UI.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_EDIT_LOCK"), config.value("edit-lock")),
		},
		&cli.BoolFlag{
			Name:    "drop-h1",
			Value:   false,
			Usage:   "don't include the first H1 heading in Confluence output.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_DROP_H1"), config.value("drop-h1")),
		},
		&cli.BoolFlag{
			Name:    "strip-linebreaks",
			Value:   false,
			Aliases: []string{"L"},
			Usage:   "remove linebreaks inside of tags, to accommodate non-standard Confluence behavior",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_STRIP_LINEBREAKS"), config.value("strip-linebreaks")),
		},
		&cli.BoolFlag{
			Name:    "title-from-h1",
			Value:   false,
			Usage:   "extract page title from a leading H1 heading. If no H1 heading on a page exists, then title must be set in the page metadata. Mutually exclusive with --title-from-filename.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_TITLE_FROM_H1"), config.value("title-from-h1")),
		},
		&cli.BoolFlag{
			Name:    "title-from-filename",
			Value:   false,
			Usage:   "use the filename (without extension) as the Confluence page title if no explicit page title is set in the metadata. Mutually exclusive with --title-from-h1.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_TITLE_FROM_FILENAME"), config.value("title-from-filename")),
		},
		&cli.BoolFlag{
			Name:    "parents-from-path",
			Value:   false,
			Usage:   "place each page under a page named after every directory between the file pattern's root and the file itself. An index.md or README.md is the page for its own directory rather than a page inside it. A document that names its own Parent is left alone.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PARENTS_FROM_PATH"), config.value("parents-from-path")),
		},
		&cli.StringFlag{
			Name:    "parents-from-path-root",
			Value:   "",
			Usage:   "the directory --parents-from-path measures from. Taken from the --files pattern when not given, which is everything before its first wildcard.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PARENTS_FROM_PATH_ROOT"), config.value("parents-from-path-root")),
		},
		&cli.BoolFlag{
			Name:    "title-append-generated-hash",
			Value:   false,
			Usage:   "appends a short hash generated from the path of the page (space, parents, and title) to the title",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_TITLE_APPEND_GENERATED_HASH"), config.value("title-append-generated-hash")),
		},
		&cli.BoolFlag{
			Name:    "folder-title-append-generated-hash",
			Value:   false,
			Usage:   "appends a short hash generated from the path of the folder (space, parents, and title) to the title of every folder mark creates. A folder that already exists under its plain title is still used.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_FOLDER_TITLE_APPEND_GENERATED_HASH"), config.value("folder-title-append-generated-hash")),
		},
		&cli.BoolFlag{
			Name:    "minor-edit",
			Value:   false,
			Usage:   "don't send notifications while updating Confluence page.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MINOR_EDIT"), config.value("minor-edit")),
		},
		&cli.BoolFlag{
			Name:    "watch",
			Value:   true,
			Usage:   "let the publishing account watch the pages mark creates or edits, as Confluence makes it (default: true, which leaves Confluence's own behaviour alone); --watch=false stops it watching them, though pages it watched already stay watched.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_WATCH"), config.value("watch")),
		},
		&cli.StringFlag{
			Name:    "version-message",
			Value:   "",
			Usage:   "add a message to the page version, to explain the edit (default: \"\")",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_VERSION_MESSAGE"), config.value("version-message")),
		},
		&cli.StringFlag{
			Name:    "url",
			Aliases: []string{"l"},
			Value:   "",
			Usage:   "edit the Confluence page at this URL, as a browser shows it: .../pages/viewpage.action?pageId=ID, .../spaces/KEY/pages/ID/Title or a short .../x/... link. The instance is taken from it too, context path included, unless a base URL is set, which must name the same instance. Without it, each file must name its page with Space and Title metadata headers.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PAGE_URL"), config.value("url")),
		},
		&cli.BoolFlag{
			Name:    "ci",
			Value:   false,
			Usage:   "run on CI mode. It won't fail if files are not found.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_CI"), config.value("ci")),
		},
		&cli.StringFlag{
			Name:    "space",
			Aliases: []string{"s"},
			Value:   "",
			Usage:   "use specified space key. If the space key is not specified, it must be set in the page metadata.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_SPACE"), config.value("space")),
		},
		&cli.StringFlag{
			Name:    "parents",
			Value:   "",
			Usage:   "A list containing the parents of the document separated by parents-delimiter (default: '/'). These will be prepended to the ones defined in the document itself.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PARENTS"), config.value("parents")),
		},
		&cli.StringFlag{
			Name:    "parents-delimiter",
			Value:   "/",
			Usage:   "The delimiter used for the parents list",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PARENTS_DELIMITER"), config.value("parents-delimiter")),
		},
		&cli.BoolFlag{
			Name:    "direct-parent",
			Value:   false,
			Usage:   "move a page that is below its last Parent but not directly under it. Without it, a page anywhere below its declared parents is left where it is.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_DIRECT_PARENT"), config.value("direct-parent")),
		},
		&cli.StringFlag{
			Name:  "content-appearance",
			Value: "",
			Usage: "default content appearance for pages without a Content-Appearance header. Possible values: full-width (Wide), default (Narrow), max (Max).",
			Sources: cli.NewValueSourceChain(
				cli.EnvVar("MARK_CONTENT_APPEARANCE"),
				config.value("content-appearance"),
			),
		},
		&cli.FloatFlag{
			Name:    "mermaid-scale",
			Value:   mark.DefaultRendering().MermaidScale,
			Usage:   "defines the scaling factor for mermaid renderings: the pixels of a png, and the size the page displays an svg at.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MERMAID_SCALE"), config.value("mermaid-scale")),
		},
		&cli.StringFlag{
			Name:  "mermaid-engine",
			Value: string(mark.DefaultRendering().MermaidEngine),
			Usage: "what mermaid diagrams are drawn by: chrome (the default, a headless browser running mermaid.js) or merman (experimental, a native reimplementation that needs no browser and must be installed separately).",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MERMAID_ENGINE"),
				config.value("mermaid-engine")),
		},
		&cli.StringFlag{
			Name:    "mermaid-output",
			Value:   string(mark.DefaultRendering().MermaidOutput),
			Usage:   "image a mermaid diagram is published as: png (rasterised, and scaled by --mermaid-scale) or svg (vector and sharp at any zoom, where the instance displays an SVG attachment).",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MERMAID_OUTPUT"), config.value("mermaid-output")),
		},
		&cli.BoolFlag{
			Name:    "mermaid-bundle",
			Value:   false,
			Usage:   "keep the diagram's own source inside the SVG published for it, in its <desc> element, so the drawing can be edited again from the attachment. Needs --mermaid-output=svg.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MERMAID_BUNDLE"), config.value("mermaid-bundle")),
		},
		&cli.StringFlag{
			Name:    "math-output",
			Value:   string(mark.DefaultRendering().MathOutput),
			Usage:   "image a formula is published as with --features=math: png (rasterised through the same headless Chrome mermaid uses) or svg (vector and sharp at any zoom, where the instance displays an SVG attachment).",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MATH_OUTPUT"), config.value("math-output")),
		},
		&cli.FloatFlag{
			Name:    "math-scale",
			Value:   mark.DefaultRendering().MathScale,
			Usage:   "defines the scaling factor for PNG formula renderings; ignored when --math-output is svg.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MATH_SCALE"), config.value("math-scale")),
		},
		&cli.StringFlag{
			Name:      "include-path",
			Value:     "",
			Usage:     "Path for shared includes, used as a fallback if the include doesn't exist in the current directory.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_INCLUDE_PATH"), config.value("include-path")),
		},
		&cli.BoolFlag{
			Name:    "changes-only",
			Value:   false,
			Usage:   "Avoids re-uploading pages that haven't changed since the last run.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_CHANGES_ONLY"), config.value("changes-only")),
		},
		&cli.StringFlag{
			Name:  "output-format",
			Value: "url",
			Usage: "how to report what the run did: \"url\" prints the address of each published page (the default), \"json\" prints one object describing the whole run, \"github\" prints GitHub Actions workflow commands so that failures appear against the file that caused them.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_OUTPUT_FORMAT"),
				config.value("output-format")),
		},
		&cli.StringFlag{
			Name:      "report-file",
			Value:     "",
			Usage:     "write the --output-format report to this file, created or emptied as the run starts, rather than to standard output, so that it is never mixed with the page URLs or the HTML of --compile-only and --dry-run, which stay on standard output in every format. \"-\" is standard output, as without the flag. GitHub reads the github format's annotations only from a step's standard output, so print the file in a later step for them to appear.",
			TakesFile: true,
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_REPORT_FILE"),
				config.value("report-file")),
		},
		&cli.StringFlag{
			Name:  "on-orphan",
			Value: "report",
			Usage: "what to do about a page whose source file is gone: \"report\" says so and does nothing (the default), \"archive\" archives the page (Confluence Cloud only), \"delete\" moves it to the trash. Requires --track-pages.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_ON_ORPHAN"),
				config.value("on-orphan")),
		},
		&cli.StringFlag{
			Name:  "orphan-under",
			Value: "",
			Usage: "limit --on-orphan, and the reporting it does, to pages below this page or folder, given by title or id. Without it, every tracked page the --files pattern would have published is in scope.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_ORPHAN_UNDER"),
				config.value("orphan-under")),
		},
		&cli.BoolFlag{
			Name:  "partial",
			Value: false,
			Usage: "--files and --files-from name only some of the files another run publishes, such as the paths a change touched, deleted ones included: deleted and renamed files are looked for among the tracked files they name, and the rest are left alone. A page keeps the pattern its file was tracked under, so the run publishing them all still notices a deleted file. With --on-orphan archive or delete, name the files with --files-from, or --files as one file: a wildcard is refused. Requires --track-pages.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PARTIAL"),
				config.value("partial")),
		},
		&cli.StringSliceFlag{
			Name:  "check-links",
			Usage: "fail on links that do not resolve. Repeat or comma-separate any of: \"internal\" (relative links to other files in the repository), \"confluence\" (ac: links naming a page by title), \"external\" (requests each URL to see whether it answers), or \"all\".",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_CHECK_LINKS"),
				config.value("check-links")),
		},
		&cli.StringFlag{
			Name:      "global-properties",
			Value:     "",
			Usage:     "path to a YAML or JSON file of Confluence content properties to set on every page. A Property header or properties front matter in a document wins over the file for that page.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_GLOBAL_PROPERTIES"), config.value("global-properties")),
		},
		&cli.BoolFlag{
			Name:    "append-labels",
			Value:   false,
			Usage:   "add the labels a document asks for without removing any others, so that labels applied in Confluence survive a publish. Without it, a page ends up with exactly the labels its Label headers name.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_APPEND_LABELS"), config.value("append-labels")),
		},
		&cli.BoolFlag{
			Name:    "check-links-warn-only",
			Value:   false,
			Usage:   "report links that do not resolve without failing the run. Only meaningful together with --check-links.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_CHECK_LINKS_WARN_ONLY"), config.value("check-links-warn-only")),
		},
		&cli.StringFlag{
			Name:      "links-staged-root",
			Value:     "",
			Usage:     "the directory the documents being published were copied or generated into. A relative link that names no file beside a document is then looked for at the same place under --links-source-root, both when it is checked and when it is rewritten. Requires --links-source-root.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_LINKS_STAGED_ROOT"), config.value("links-staged-root")),
		},
		&cli.StringFlag{
			Name:      "links-source-root",
			Value:     "",
			Usage:     "the directory --links-staged-root was made from, where the documents' relative links were written. Requires --links-staged-root.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_LINKS_SOURCE_ROOT"), config.value("links-source-root")),
		},
		&cli.BoolFlag{
			Name:    "links-source-root-check-only",
			Value:   false,
			Usage:   "look under --links-source-root only to check a link, not to rewrite it: a link to a file found only there passes --check-links internal and is left as written, rather than pointed at a page read from a file the build has yet to give its headers. Requires --links-source-root.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_LINKS_SOURCE_ROOT_CHECK_ONLY"), config.value("links-source-root-check-only")),
		},
		&cli.BoolFlag{
			Name:    "no-overwrite",
			Value:   false,
			Usage:   "Leave alone any page that has been edited in Confluence since mark last published it, instead of overwriting the edit. Requires --track-pages, which is where the last published version is remembered.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_NO_OVERWRITE"), config.value("no-overwrite")),
		},
		&cli.BoolFlag{
			Name:    "track-pages",
			Value:   false,
			Usage:   "Remember which page each file publishes to, so renaming a file or changing its title updates the existing page instead of creating a second one. Stores the mapping in Confluence (a space property on Cloud, a homepage content property on Server/Data Center, or the page --manifest-page names); nothing is written to the repository.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_TRACK_PAGES"), config.value("track-pages")),
		},
		&cli.StringFlag{
			Name:    "manifest-page",
			Value:   "",
			Usage:   "keep the --track-pages mapping as content properties of this page, given by title or id, instead of as space properties. Needs only the right to edit that page where a space property needs space administration, and works with a scoped API token. Requires --track-pages.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MANIFEST_PAGE"), config.value("manifest-page")),
		},
		&cli.BoolFlag{
			Name:    "manifest-page-optional",
			Value:   false,
			Usage:   "publish to a space where the --manifest-page page does not exist untracked, with a warning, instead of failing. The mapping is saved if the run publishes that page itself. With --no-overwrite, every existing page in such a space is skipped on every run until the page exists. Requires --manifest-page.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MANIFEST_PAGE_OPTIONAL"), config.value("manifest-page-optional")),
		},
		&cli.BoolFlag{
			Name:    "manifest-page-create",
			Value:   false,
			Usage:   "track a space where the --manifest-page page does not exist from the first run, and create the page at its top level when the mapping is saved, unless the run published it. A dry run only says it would. Requires --manifest-page, given as a title; excludes --manifest-page-optional.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MANIFEST_PAGE_CREATE"), config.value("manifest-page-create")),
		},
		&cli.StringFlag{
			Name:    "manifest-prefix",
			Value:   "mark.manifest",
			Usage:   "name the --track-pages mapping's properties under this prefix, so that two projects publishing into one space keep manifests of their own instead of sharing, and reporting each other's files as gone. Letters, digits, '_', '-' and dots. Requires --track-pages.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_MANIFEST_PREFIX"), config.value("manifest-prefix")),
		},
		&cli.BoolFlag{
			Name:    "preserve-comments",
			Value:   false,
			Usage:   "Fetch and preserve inline comments on existing Confluence pages.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PRESERVE_COMMENTS"), config.value("preserve-comments")),
		},
		&cli.StringFlag{
			Name:    "d2-output",
			Value:   string(mark.DefaultRendering().D2Output),
			Usage:   "image a d2 diagram is published as: png (rasterised) or svg (vector and sharp at any zoom, with whatever the diagram references inlined into it, where the instance displays an SVG attachment).",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_D2_OUTPUT"), config.value("d2-output")),
		},
		&cli.BoolFlag{
			Name:  "d2-bundle-remote",
			Value: false,
			Usage: "let a d2 diagram have mark fetch the URLs it names, and publish what comes back inside the drawing, as svg or png. Off by default, which refuses a diagram that names a URL: the request is made by the document rather than by you, to any address it likes.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_D2_BUNDLE_REMOTE"),
				config.value("d2-bundle-remote")),
		},
		&cli.StringFlag{
			Name:    "d2-layout",
			Usage:   "the engine every d2 diagram is laid out with, dagre or tala, in place of the one a diagram names in vars.d2-config.layout-engine. Unset, a diagram's own choice stands, and dagre is the default.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_D2_LAYOUT"), config.value("d2-layout")),
		},
		&cli.FloatFlag{
			Name:    "d2-scale",
			Value:   mark.DefaultRendering().D2Scale,
			Usage:   "defines the scaling factor for d2 renderings: the pixels of a png, and the size the page displays an svg at.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_D2_SCALE"), config.value("d2-scale")),
		},
		&cli.StringSliceFlag{
			Name:  "features",
			Value: markdown.DefaultFeatures(),
			Usage: "Enables optional features, replacing the defaults (" +
				strings.Join(markdown.DefaultFeatures(), ", ") + ") rather than adding to them; " +
				noFeatures + " switches every one off. " +
				"Current features: " + strings.Join(markdown.KnownFeatures(), ", "),
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_FEATURES"), config.value("features")),
		},
		&cli.BoolFlag{
			Name:  "attach-referenced",
			Value: false,
			Usage: "upload a local file that a link points at, and link to the attachment. Without it the link is published as the path the document wrote, which means nothing once the page is on Confluence. Images are attached either way.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_ATTACH_REFERENCED"),
				config.value("attach-referenced")),
		},
		&cli.StringFlag{
			Name:      "attachment-root",
			Value:     "",
			Usage:     "narrows the default boundary, the document's directory or the working directory, that every file a document names (Attachment: headers, images, linked files, files macros name, d2 imports) has to resolve inside, with symlinks followed: \"document\" for the document's own directory, or a path, which must exist. A file has to be inside both, so a path never allows more than the default. Includes, macro templates and a --page-header's images keep their own rules.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_ATTACHMENT_ROOT"), config.value("attachment-root")),
		},
		&cli.StringFlag{
			Name:    "image-align",
			Value:   "",
			Usage:   "set image alignment (left, center, right). Can be overridden per-file via the Image-Align header.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_IMAGE_ALIGN"), config.value("image-align")),
		},
		&cli.IntFlag{
			Name:    "image-max-width",
			Value:   0,
			Usage:   "display attached images and rendered diagrams at most this many pixels wide; the attachment keeps its full resolution. An image sized in pixels, with an img width attribute or a height, keeps its size. 0 is no limit.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_IMAGE_MAX_WIDTH"), config.value("image-max-width")),
		},
		&cli.StringFlag{
			Name:      "page-header",
			Value:     "",
			Usage:     "path to a template placed at the top of every page: Markdown if it has a Markdown extension such as .md, storage format otherwise. It is given .Path, .EscapedPath, .Title and .Space.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_PAGE_HEADER"), config.value("page-header")),
		},
	}
}

// exportFlags are the flags of "mark export". Like the publish flags, each
// reads the configuration file the "config" flag names.
//
// "space" is the same setting as publish's: the space a page is looked up in by
// title. A configuration file that names one for publishing therefore serves
// both, and --page-id and --url, which say which space the page is in
// themselves, leave it alone.
func exportFlags(config *configFile) []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "page-id",
			Value:   "",
			Usage:   "export the page or blog post with this id.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PAGE_ID"), config.value("page-id")),
		},
		&cli.StringFlag{
			Name:    "url",
			Aliases: []string{"l"},
			Value:   "",
			Usage:   "export the page at this address, as a browser shows it: /spaces/KEY/pages/ID/... on Cloud, /display/KEY/Title or /pages/viewpage.action?pageId=ID on Server and Data Center, or a short /x/... link on either. Also gives the base URL when --base-url is not set.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_PAGE_URL"), config.value("url")),
		},
		&cli.StringFlag{
			Name:    "space",
			Aliases: []string{"s"},
			Value:   "",
			Usage:   "the space key --title looks the page up in.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_SPACE"), config.value("space")),
		},
		&cli.StringFlag{
			Name:    "title",
			Aliases: []string{"t"},
			Value:   "",
			Usage:   "export the page or blog post with this title in --space.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_TITLE"), config.value("title")),
		},
		&cli.StringFlag{
			Name:      "output",
			Aliases:   []string{"o"},
			Value:     "",
			Usage:     "write the Markdown to this file rather than to standard output (\"-\").",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_OUTPUT"), config.value("output")),
		},
		&cli.StringFlag{
			Name:      "attachments-dir",
			Value:     "",
			Usage:     "write the attachments the page shows or links to into this directory. Defaults to the directory of --output, or the working directory; a directory of their own changes their names when the document is published back, since mark names an attachment after its path.",
			TakesFile: true,
			Sources:   cli.NewValueSourceChain(cli.EnvVar("MARK_ATTACHMENTS_DIR"), config.value("attachments-dir")),
		},
		&cli.BoolFlag{
			Name:    "overwrite",
			Value:   false,
			Usage:   "replace the Markdown file and attachments if they are already there. Without it, the export fails before writing anything.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_OVERWRITE"), config.value("overwrite")),
		},
		&cli.StringFlag{
			Name:    "format",
			Value:   string(export.FormatMark),
			Usage:   "what to write: \"mark\", a document mark publishes back to the page, or \"okf\", an Open Knowledge Format concept, and with --recursive a bundle of them, for agents and knowledge catalogs to read.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_FORMAT"), config.value("format")),
		},
		&cli.StringFlag{
			Name:    "metadata",
			Value:   string(export.MetadataComments),
			Usage:   "how a \"mark\" document spells the metadata that names its page: \"comments\", HTML comment headers, \"frontmatter\", YAML front matter, which mark publishes only with the frontmatter feature (--features=mermaid,mention,frontmatter), or \"none\", the body alone, which cannot be published back by itself: --recursive refuses it on the command line, and sets aside one from MARK_METADATA or the configuration file with a warning. --format okf ignores it.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_METADATA"), config.value("metadata")),
		},
		&cli.BoolFlag{
			Name:    "no-attachments",
			Value:   false,
			Usage:   "write the Markdown only, and download no attachments. The document still refers to them where they would have been written.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_NO_ATTACHMENTS"), config.value("no-attachments")),
		},
		// The same setting as publish's, from the same variable and key, so
		// that a page exported with the configuration it was published with
		// reads the widths the cap set as the cap's.
		&cli.IntFlag{
			Name:    "image-max-width",
			Value:   0,
			Usage:   "the --image-max-width the page was published with: an image displayed at that width, narrower than its own, is written without a width, so that publishing it back caps it again. 0 reads every width as the author's.",
			Sources: cli.NewValueSourceChain(cli.EnvVar("MARK_IMAGE_MAX_WIDTH"), config.value("image-max-width")),
		},
		// Typed for the run, as --recursive is on the page commands: the
		// name is the same flag's there, and a configuration file setting it
		// for one would read as setting it for all.
		&cli.BoolFlag{
			Name:    "recursive",
			Aliases: []string{"r"},
			Usage:   "export the pages beneath it too, into the directory --output names: the page to index.md there, and each page beneath it to index.md in a directory of its own named after its title.",
		},
		&cli.IntFlag{
			Name:    "depth",
			Aliases: []string{"d"},
			Usage:   "with --recursive, export this many levels, counting the page itself; 0 is every level.",
		},
		&cli.BoolFlag{
			Name: "relative-links",
			Usage: "with --recursive, write a link between two exported pages, or a URL of one pasted into a page, as a " +
				"relative link between their files, which a repository host can follow, rather than as ac:Title or the URL. " +
				"Published back, such a link becomes a link to the page's address rather than Confluence's own page link.",
		},
	}
}

// exportPageFlags each name the page "mark export" exports.
var exportPageFlags = []string{"page-id", "url", "title"}

// exportPage is those of exportPageFlags that name the page to export, by
// their values. One given on the command line sets aside those from the
// environment or the configuration file, and so does --space for a page id or
// URL, which ignore it: a MARK_PAGE_URL that a CI job sets for publishing must
// not collide with the page a command line names.
func exportPage(cmd *cli.Command) map[string]string {
	page := map[string]string{}
	for _, name := range commandLineFirst(cmd, exportPageFlags, func(name string) bool { return cmd.String(name) != "" }) {
		page[name] = cmd.String(name)
	}

	if fromCommandLine(cmd, "space") {
		for _, name := range []string{"page-id", "url"} {
			if !fromCommandLine(cmd, name) {
				delete(page, name)
			}
		}
	}

	return page
}

// CheckExportFlags validates the flags of "mark export": the page has to be
// named exactly one way.
func CheckExportFlags(ctx context.Context, command *cli.Command) (context.Context, error) {
	page := exportPage(command)
	var named []string
	for _, name := range exportPageFlags {
		if page[name] != "" {
			named = append(named, flagName(command, name))
		}
	}

	if !rendercheck.IsImageMaxWidth(command.Int("image-max-width")) {
		return ctx, fmt.Errorf(
			"invalid value for --image-max-width: %d (expected 0 for no limit, or a width in pixels)",
			command.Int("image-max-width"),
		)
	}

	format, err := export.ParseFormat(command.String("format"))
	if err != nil {
		return ctx, fmt.Errorf("--format: %w", err)
	}
	spelling, err := export.ParseMetadata(command.String("metadata"))
	if err != nil {
		return ctx, fmt.Errorf("--metadata: %w", err)
	}

	switch {
	case len(named) == 0 && command.Bool("recursive") && command.String("space") != "":
		// The whole space.
	case len(named) == 0:
		return ctx, errors.New("name the page to export with --page-id, --url, or --space and --title; or the space alone with --recursive")
	case len(named) > 1:
		return ctx, fmt.Errorf("%s each name a page; give only one of them", strings.Join(named, " and "))
	case page["title"] != "" && command.String("space") == "":
		return ctx, errors.New("--title needs --space: a title names a page only within a space")
	case command.IsSet("depth") && !command.Bool("recursive"):
		return ctx, errors.New("--depth limits --recursive, and does nothing without it")
	case command.Bool("relative-links") && !command.Bool("recursive"):
		return ctx, errors.New("--relative-links links the pages of a --recursive export, and does nothing without it")
	case command.Bool("relative-links") && format == export.FormatOKF:
		return ctx, errors.New("--relative-links is what --format okf does already")
	case command.Int("depth") < 0:
		return ctx, errors.New("--depth counts levels, and cannot be negative")
	case command.Bool("recursive") && format != export.FormatOKF && spelling == export.MetadataNone && fromCommandLine(command, "metadata"):
		return ctx, fmt.Errorf("--metadata none: %w", export.ErrTreeWithoutMetadata)
	case command.Bool("recursive") && (command.String("output") == "" || command.String("output") == "-"):
		return ctx, errors.New("--recursive writes a directory: name it with --output")
	case command.Bool("recursive") && command.String("attachments-dir") != "" && fromCommandLine(command, "attachments-dir"):
		return ctx, errors.New("--recursive writes each page's attachments where it keeps them, so --attachments-dir does not apply")
	}

	return ctx, nil
}

// checkEmptyFeatures refuses an empty MARK_FEATURES or features = [], which
// urfave takes for no value at all and answers with the defaults: whoever
// wrote them meant something, and it was not that. A --features on the
// command line wins over both.
func checkEmptyFeatures(command *cli.Command) error {
	if command.IsSet("features") {
		return nil
	}

	if value, ok := os.LookupEnv("MARK_FEATURES"); ok && strings.TrimSpace(value) == "" {
		return emptyFeatures("MARK_FEATURES")
	}

	path := command.String("config")
	if path == "" {
		return nil
	}

	// A file that cannot be read or parsed has been reported by
	// configFile.check already.
	values, err := readConfigFile(path)
	if err != nil {
		return nil //nolint:nilerr // reported by configFile.check
	}

	if value, ok := values["features"]; ok && isEmptyValue(value) {
		return emptyFeatures(fmt.Sprintf("features in configuration file %q", path))
	}

	return nil
}

// checkEmptyWatch refuses an empty MARK_WATCH or watch = "", which urfave
// reads as false: for the one bool flag that defaults to true, that would stop
// the account watching without anybody asking. A --watch=false typed on the
// command line has asked, so it sets the empty value aside; where no probe can
// show that, the empty value is refused.
func checkEmptyWatch(command *cli.Command) error {
	if command.Bool("watch") {
		return nil
	}

	for _, flag := range command.Flags {
		watch, ok := flag.(*cli.BoolFlag)
		if !ok || watch.Name != "watch" {
			continue
		}
		if typedOnCommandLine(watch) {
			return nil
		}
		if value, source, found := watch.Sources.LookupWithSource(); found && value == "" {
			return fmt.Errorf("%s is empty: set --watch to true or false, or leave it out for the default (true)", source)
		}
	}

	return nil
}

// emptyFeatures reports an empty --features, MARK_FEATURES or features = [].
func emptyFeatures(source string) error {
	return fmt.Errorf(
		"%s is empty: use %q to switch off every optional feature, or leave it out for the defaults (%s)",
		source, noFeatures, strings.Join(markdown.DefaultFeatures(), ", "),
	)
}

func isEmptyValue(value any) bool {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	}

	return false
}

// titleFrom is whether the title comes from a leading H1 and whether from the
// file's name. One given on the command line sets aside the other from the
// environment or the configuration file.
func titleFrom(command *cli.Command) (h1, filename bool) {
	from := commandLineFirst(command, []string{"title-from-h1", "title-from-filename"}, command.Bool)
	return slices.Contains(from, "title-from-h1"), slices.Contains(from, "title-from-filename")
}

// missingManifestPage is whether a missing manifest page is done without and
// whether it is created. One given on the command line sets aside the other
// from the environment or the configuration file.
func missingManifestPage(command *cli.Command) (optional, create bool) {
	from := commandLineFirst(command, []string{"manifest-page-optional", "manifest-page-create"}, command.Bool)
	return slices.Contains(from, "manifest-page-optional"), slices.Contains(from, "manifest-page-create")
}

// checkPublishFlags validates combinations and values of the publish flags.
func checkPublishFlags(context context.Context, command *cli.Command) (context.Context, error) {
	if h1, filename := titleFrom(command); h1 && filename {
		return context, fmt.Errorf("flags %s and %s are mutually exclusive. Please specify only one",
			flagName(command, "title-from-h1"), flagName(command, "title-from-filename"))
	}

	if _, err := metadata.ParseContentAppearance(command.String("content-appearance")); err != nil {
		return context, fmt.Errorf("invalid value for --content-appearance: %w", err)
	}

	if err := checkEmptyFeatures(command); err != nil {
		return context, err
	}

	if err := checkEmptyWatch(command); err != nil {
		return context, err
	}

	features := command.StringSlice("features")
	if slices.Contains(features, "") && !slices.Contains(features, noFeatures) {
		return context, emptyFeatures("--features")
	}

	// The rule mark.Config is held to, so that a list the command line
	// accepts is one the library does.
	if err := rendercheck.Features(features, markdown.KnownFeatures()); err != nil {
		return context, fmt.Errorf("invalid value for --features: %w", err)
	}

	imageAlign := strings.TrimSpace(command.String("image-align"))
	if imageAlign != "" {
		if _, ok := rendercheck.ImageAlign(imageAlign); !ok {
			return context, fmt.Errorf(
				"invalid value for --image-align: %q (expected: left, center, or right)",
				imageAlign,
			)
		}
	}

	if !rendercheck.IsImageMaxWidth(command.Int("image-max-width")) {
		return context, fmt.Errorf(
			"invalid value for --image-max-width: %d (expected 0 for no limit, or a width in pixels)",
			command.Int("image-max-width"),
		)
	}

	outputs, err := imageOutputs(command)
	if err != nil {
		return context, err
	}

	if err := d2.ValidateLayout(command.String("d2-layout")); err != nil {
		return context, fmt.Errorf("invalid value for --d2-layout: %w", err)
	}

	// A scale of zero renders nothing and a negative one renders nonsense, and
	// both reach Chrome as a screenshot request that fails somewhere further in
	// with nothing to point at the setting. Asked of IsSet as well, so that a
	// command built without the flag -- which is what the tests around this one
	// do -- is left alone.
	//
	// The same for mermaid and math. Zero is refused on the command line even
	// though a library Config reads it as the default: a flag nobody set never
	// reaches here, so a zero is one somebody typed, and it is no scale.
	for _, name := range []string{"d2-scale", "mermaid-scale", "math-scale"} {
		if scale := command.Float(name); command.IsSet(name) && !rendercheck.IsScale(scale) {
			return context, fmt.Errorf(
				"invalid value for --%s: %v (expected: a finite number greater than 0)",
				name, scale,
			)
		}
	}

	// A bundle that goes nowhere is worth saying out loud rather than dropping:
	// it was asked for on purpose, and it silently does not happen. Asked of its
	// value rather than of IsSet, because false is exactly what a bundle nobody
	// asked for looks like -- so mermaid-bundle = false contradicts a PNG in no
	// way at all.
	//
	// The scale is not checked against the format: it applies to both,
	// multiplying the pixels of a PNG and the size the page shows an SVG at.
	if outputs["mermaid-output"] == imageformat.PNG && command.Bool("mermaid-bundle") {
		return context, errors.New(
			"--mermaid-bundle needs --mermaid-output=svg: there is nowhere in a PNG to keep the diagram's source",
		)
	}

	// Checked as written, and asked of IsSet as well, so that a value somebody
	// emptied is not read as one nobody set.
	mermaidEngine := command.String("mermaid-engine")
	if mermaid.CheckEngine(mermaid.EngineKind(mermaidEngine)) != nil || (mermaidEngine == "" && command.IsSet("mermaid-engine")) {
		return context, fmt.Errorf(
			"invalid value for --mermaid-engine: %q (expected: %s or %s)",
			mermaidEngine, mermaid.EngineChrome, mermaid.EngineMerman,
		)
	}

	return context, nil
}

// imageOutputFlags pick the image each kind of picture is published as.
var imageOutputFlags = []string{"mermaid-output", "d2-output", "math-output"}

// imageOutputs reads each of imageOutputFlags once, trimmed and lowercased, so
// that the value the check accepts is the value published.
//
// IsSet is asked as well as the value, because a flag carrying a default is
// empty only when somebody emptied it -- d2-output = "" in the configuration
// file, or MARK_D2_OUTPUT exported with nothing in it -- and that is no format.
// A command that does not carry a flag has neither, and is left with the zero
// value, which means PNG.
func imageOutputs(command *cli.Command) (map[string]imageformat.Format, error) {
	outputs := make(map[string]imageformat.Format, len(imageOutputFlags))

	for _, name := range imageOutputFlags {
		value := command.String(name)
		if value == "" && !command.IsSet(name) {
			continue
		}

		output, err := imageformat.Parse(value)
		if err != nil {
			return nil, fmt.Errorf("invalid value for --%s: %q (expected: svg or png)", name, value)
		}

		outputs[name] = output
	}

	return outputs, nil
}
