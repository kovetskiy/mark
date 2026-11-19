// Package markdown compiles Markdown to Confluence storage format.
package markdown

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"text/template"

	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/includes"
	"github.com/kovetskiy/mark/v17/internal/logctx"
	"github.com/kovetskiy/mark/v17/internal/syntax"
	"github.com/kovetskiy/mark/v17/macro"
	cparser "github.com/kovetskiy/mark/v17/parser"
	crenderer "github.com/kovetskiy/mark/v17/renderer"
	"github.com/kovetskiy/mark/v17/report"
	"github.com/kovetskiy/mark/v17/stdlib"
	ctransformer "github.com/kovetskiy/mark/v17/transformer"
	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/extension"
	"github.com/yuin/goldmark/v2/parser"
	"github.com/yuin/goldmark/v2/renderer/html"
	"github.com/yuin/goldmark/v2/util"
)

// rendererOptions collects the options of each renderer in turn, the later
// ones replacing the earlier for any node kind both name. An extension cannot
// hand html.New further extensions to run, so this is how one extension
// carries several renderers.
func rendererOptions(cfg *html.Config, renderers []html.Extension) []html.Option {
	var opts []html.Option
	for _, r := range renderers {
		opts = append(opts, r.RendererOptions(cfg)...)
	}

	return opts
}

// markdownExtension is what goldmark is given to compile with.
type markdownExtension interface {
	parser.Extension
	html.Extension
}

// compileMarkdownWithExtension builds the goldmark converter around ext and
// renders markdown with it, returning the page and the tree it was rendered
// from.
func compileMarkdownWithExtension(ctx context.Context, markdown []byte, ext markdownExtension, logMessage string, opts ...Options) (string, ast.Node, error) {
	disableHeadingIDs := len(opts) > 0 && opts[0].DisableHeadingIDs

	logctx.From(ctx).Trace().Msgf(logMessage, string(markdown))

	p := parser.New(append(
		[]parser.Option{
			parser.WithExtensions(
				extension.NewFootnoteParser(),
				extension.NewDefinitionListParser(),
				extension.NewTableParser(),
				ext,
				extension.NewLinkifyParser(),
				extension.NewStrikethroughParser(),
				extension.NewTaskListItemParser(),
			),
			parser.WithInlineParsers(cparser.LinkifyInEmphasis()),
		},
		// Lets an author name a heading's anchor themselves, with the
		// {#custom-id} syntax every other Markdown tool understands, and
		// generates the rest. page.headingIDs parses with the same options,
		// so that a link from another document finds the id given here.
		syntax.HeadingOptionsWithIDs(!disableHeadingIDs)...,
	)...)

	if disableHeadingIDs {
		logctx.From(ctx).Debug().Msg("heading ids are off: a heading has an id only when the author named one")
	}

	r := html.New(
		html.WithUnsafe(),
		html.WithXHTML(),
		html.WithExtensions(
			// Alignment goes out as style="text-align:...", which Confluence
			// keeps, rather than as an align attribute.
			extension.NewTableHTMLRenderer(
				extension.WithTableCellAlignMethod(extension.TableCellAlignStyle),
			),
			extension.NewStrikethroughHTMLRenderer(),
			// Last, so that its renderers are the ones that stay registered.
			// goldmark's own definition list, task list and footnote
			// renderers are left out: these replace every node kind they
			// render, and the task list one would replace the paragraph
			// renderer too.
			ext,
		),
	)

	doc := p.Parse(markdown)

	var buf bytes.Buffer
	if err := r.Render(&buf, markdown, doc); err != nil {
		return "", nil, err
	}

	html := buf.Bytes()
	logctx.From(ctx).Trace().Msgf("rendered markdown to html:\n%s", string(html))

	return string(html), doc, nil
}

// pageTemplates is the template set one page's includes and macros are
// parsed into: a copy of the stdlib's, thrown away with the page.
//
// The stdlib's set is shared by every page in a run, and the renderers draw on
// it too. Fragments used to be parsed straight into it, each only once, so a
// fragment's {{ define "x" }} replaced "x" for every page after it: two
// directories each with a frag.md defining "hdr" published whichever had been
// read last on pages that included the other, and a fragment defining "ac:box"
// changed that macro across the run. A definition is still seen by the rest of
// the page that made it -- its macros and the fragments it includes after --
// since a shared file of definitions and macros using them is how includes
// are meant to be used; it just ends with the page.
//
// A fragment is therefore read and parsed once per page rather than once per
// run.
func pageTemplates(lib *stdlib.Lib) (*template.Template, error) {
	if lib == nil {
		return template.New("stdlib"), nil
	}

	tmpl, err := lib.Templates.Clone()
	if err != nil {
		return nil, fmt.Errorf("unable to copy the stdlib templates: %w", err)
	}

	return tmpl, nil
}

// maxIncludePasses bounds the number of times the whole document is rescanned
// for include directives. ProcessIncludes drains every directive it can see in
// one pass, so a pass that still finds work is expansion feeding itself, and
// without a bound the document grows until the process is killed.
const maxIncludePasses = 10

// expandDirectives drains every include and macro the document names, and
// everything they name in turn, before goldmark is given the bytes.
//
// The two produce each other's work: an included fragment may define a macro,
// and a macro's expansion may include a file. Running includes once and then
// macros once left the second kind unexpanded, and the AST transformers were
// what picked it up afterwards -- splicing a sub-document, parsed from its own
// bytes, into an AST that is rendered against the document's. Every node those
// two did not rewrite kept offsets into the wrong buffer, so a fenced code
// block in an included fragment came out with its language read from the middle
// of the directive, a body sliced from wherever those offsets happened to land,
// and NUL bytes where the slice ran past the end -- illegal in XML, so the page
// was refused.
//
// Draining them here means the AST never sees a directive, which is what
// invariant 3 in AGENTS.md says should be true.
func expandDirectives(
	ctx context.Context,
	path string,
	opts Options,
	markdown []byte,
	tmpl *template.Template,
) (*template.Template, []byte, []string, error) {
	var attachments []string

	resolve := macroFileName(opts.Root, filepath.Dir(path))

	for pass := 0; pass < maxIncludePasses; pass++ {
		before := markdown

		var err error

		tmpl, markdown, err = expandIncludes(ctx, path, opts, markdown, tmpl)
		if err != nil {
			return nil, nil, nil, err
		}

		var macros []macro.Macro

		macros, markdown, err = macro.ExtractMacrosInContext(ctx, opts.Root, filepath.Dir(path), opts.IncludePath, markdown, tmpl)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("unable to extract macros: %w", err)
		}

		for _, m := range macros {
			var attached []string

			markdown, attached, err = m.ApplyCollecting(markdown, resolve)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("unable to apply macro %q: %w", m.Regexp.String(), err)
			}

			for _, name := range attached {
				if !slices.Contains(attachments, name) {
					attachments = append(attachments, name)
				}
			}
		}

		// Nothing left to find. Compared by content rather than by counting
		// what was applied, since a macro that matches nothing still counts as
		// applied and would keep the loop going for ever.
		if bytes.Equal(before, markdown) {
			return tmpl, markdown, attachments, nil
		}
	}

	return nil, nil, nil, fmt.Errorf(
		"includes and macros did not settle after %d passes over %q", maxIncludePasses, path,
	)
}

// macroFileName reads a macro's Attachment value the way an image destination is
// read, and says whether it names a file at all: a URL or a rooted path does
// not. A value ending in an image title is tried without it first, then as
// written; each spelling as written, then percent-decoded. The macro writes the
// returned name into the page, so it has to be settled before it does.
//
// The boundary comes before every lookup: a name that reaches outside the
// project must not learn from os.Stat whether the file is there. Such a name is
// handed on, for the upload to refuse, only when it is the destination itself
// and nothing inside the project answered; a title that reaches outside is just
// a title.
func macroFileName(root attachment.Root, base string) func(string) (string, bool) {
	return func(value string) (string, bool) {
		return readMacroFileName(root, base, value)
	}
}

// readMacroFileName is macroFileName for one value.
func readMacroFileName(root attachment.Root, base, name string) (string, bool) {
	destinations := []string{name}
	if match := imageTitle.FindStringSubmatch(name); match != nil {
		destinations = []string{match[1], name}
	}

	if !writtenAsFile(destinations[0]) {
		return stripBrackets(name), false
	}

	var outside string

	for i, destination := range destinations {
		for _, candidate := range ctransformer.LocalImagePaths(macroDestination(destination)) {
			if !crenderer.NamesBesideDocument(candidate) {
				continue
			}

			if root.CheckReadable(base, candidate) != nil {
				if i == 0 && outside == "" {
					outside = candidate
				}

				continue
			}

			if info, err := root.Stat(filepath.Join(base, candidate)); err == nil && !info.IsDir() {
				return candidate, true
			}
		}
	}

	if outside != "" {
		return outside, true
	}

	// Nothing is there. The warning and the page name the file the
	// destination does: no brackets, no escapes, and no title. A value that
	// stops naming a file beside the document once read is kept as written,
	// for the upload to warn about by that name.
	if cleaned := macroDestination(destinations[0]); crenderer.NamesBesideDocument(cleaned) {
		return cleaned, true
	}

	return name, true
}

// writtenAsFile reports whether a destination, brackets taken off, is written
// as a file beside the document rather than as a URL or a rooted path.
//
// A leading backslash is a Windows root, or the "\\server" of a UNC path,
// except where it escapes some other punctuation: "\/etc/passwd" is
// "/etc/passwd" spelled with an escape, as "%2Fetc%2Fpasswd" and
// "&#47;etc&#47;passwd" are, and is warned about as they are rather than taken
// for a path someone meant to write.
func writtenAsFile(destination string) bool {
	destination = stripBrackets(destination)
	if crenderer.NamesBesideDocument(destination) {
		return true
	}

	// util.IsPunct is exactly the ASCII punctuation CommonMark lets a
	// backslash escape.
	return len(destination) > 1 && destination[0] == '\\' &&
		destination[1] != '\\' && util.IsPunct(destination[1])
}

// stripBrackets takes the angle brackets off a destination. "<my file.png>" is
// how Markdown writes a destination with a space in it; goldmark takes the
// brackets off an image's, but a macro sees the raw text.
func stripBrackets(destination string) string {
	if len(destination) > 2 && destination[0] == '<' && destination[len(destination)-1] == '>' {
		return destination[1 : len(destination)-1]
	}

	return destination
}

// macroDestination takes the brackets off a destination and resolves its
// backslash escapes and entities.
func macroDestination(destination string) string {
	return ctransformer.UnescapeDestination(stripBrackets(destination))
}

// imageTitle matches a destination followed by an image title, in any of the
// three quotings CommonMark allows, and captures the destination. A title may
// hold its own delimiter backslash-escaped -- "a \"b\" c", 'Bob\'s', (a \) b) --
// but not a bare parenthesis inside parentheses: CommonMark does not read
// ![x](logo.png (a (b))) as an image at all, so there is no title to drop.
var imageTitle = regexp.MustCompile(
	`^(.*\S)\s+(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|\((?:[^()\\]|\\.)*\))$`,
)

// attachMacroFiles uploads the files macros name in their Attachment key, which
// the expansion has already written into the page under their flattened names.
//
// Every name is one macroFileName said is a file: a URL or a rooted path never
// gets here. A file the page declared is skipped, and counted as used by the
// lookup. A file that is not there is only warned about, as it may already be on
// the page; one outside the project fails, as it does anywhere else.
func attachMacroFiles(path string, opts Options, names []string) ([]attachment.Attachment, error) {
	var attached []attachment.Attachment

	for _, name := range names {
		if opts.ResolveAttachment != nil && opts.ResolveAttachment(name) != "" {
			continue
		}

		// "\/etc/passwd" is written as a file but reads as a rooted path, which
		// must never be joined onto the document's directory to be looked for.
		if !crenderer.NamesBesideDocument(name) {
			opts.Warnings.Add(report.WarningAttachment,
				"macro attachment %q is not uploaded: it does not name a file beside the document", name)

			continue
		}

		file, err := attachment.ResolveLocalAttachment(opts.Root, filepath.Dir(path), name)
		if errors.Is(err, attachment.ErrOutsideProject) {
			return nil, fmt.Errorf("unable to attach %q named by a macro: %w", name, err)
		}

		if err != nil {
			opts.Warnings.Add(report.WarningAttachment, "macro attachment %q is not uploaded: %v", name, err)

			continue
		}

		attached = append(attached, file)
	}

	return attached, nil
}

// expandIncludes runs include expansion over the document until it settles,
// which has to happen before goldmark ever sees the bytes.
func expandIncludes(
	ctx context.Context,
	path string,
	opts Options,
	markdown []byte,
	tmpl *template.Template,
) (*template.Template, []byte, error) {
	for pass := 0; pass < maxIncludePasses; pass++ {
		var recurse bool
		var err error

		tmpl, markdown, recurse, err = includes.ProcessIncludesInContext(
			ctx,
			opts.Root,
			filepath.Dir(path),
			opts.IncludePath,
			markdown,
			tmpl,
			nil,
			opts.Warnings,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("unable to process includes: %w", err)
		}
		if !recurse {
			return tmpl, markdown, nil
		}
	}

	return nil, nil, fmt.Errorf("include expansion did not settle after %d passes over %q", maxIncludePasses, path)
}

// CompileMarkdown compiles a document to Confluence storage format, and
// returns the attachments its diagrams and formulas were drawn as. ctx bounds
// the drawing of those diagrams and formulas.
// opts.Browser and opts.Mermaid are supplied, and closed, by whoever creates
// opts; left nil, compiling fails at the first mermaid diagram, or d2 diagram
// or formula published as PNG.
func CompileMarkdown(ctx context.Context, markdown []byte, stdlib *stdlib.Lib, path string, opts Options) (string, []attachment.Attachment, error) {
	if opts.Warnings == nil {
		opts.Warnings = report.NewWarnings(path)
	}

	tmpl, err := pageTemplates(stdlib)
	if err != nil {
		return "", nil, err
	}

	// The page's set is handed on to the AST include and macro transformers,
	// so that they see what the page's own fragments defined. The renderers
	// keep drawing on the stdlib itself.
	written := markdown

	_, markdown, macroFiles, err := expandDirectives(ctx, path, opts, markdown, tmpl)
	if err != nil {
		return "", nil, err
	}

	macroAttachments, err := attachMacroFiles(path, opts, macroFiles)
	if err != nil {
		return "", nil, err
	}

	ghAlertsExtension := newConfluenceExtension(ctx, stdlib, path, opts, tmpl)
	htmlOutput, doc, err := compileMarkdownWithExtension(ctx, markdown, ghAlertsExtension, "rendering markdown with GitHub Alerts support:\n%s", opts)
	// A transformer cannot return an error from Transform, so each one that can
	// fail keeps its failure for collection here.
	if err == nil && ghAlertsExtension.Pipeline != nil && ghAlertsExtension.Pipeline.GetError() != nil {
		err = ghAlertsExtension.Pipeline.GetError()
	}
	if err == nil && ghAlertsExtension.Links != nil && ghAlertsExtension.Links.GetError() != nil {
		err = ghAlertsExtension.Links.GetError()
	}
	if err != nil {
		return "", nil, err
	}

	htmlOutput, replaced := sanitizeXMLChars(htmlOutput)
	warnIllegalXMLChars(markdown, replaced, opts.Warnings)
	// Only that feature parses admonitions, so a page without it has none.
	if slices.Contains(opts.Features, "mkdocsadmonitions") {
		warnStrandedBodies(written, markdown, doc, opts.Warnings)
	}

	return htmlOutput, append(macroAttachments, ghAlertsExtension.Attachments...), nil
}

// includeTransformer is the AST include transformer for the document at
// path, reporting to its warnings.
func includeTransformer(ctx context.Context, path string, opts Options, tmpl *template.Template) *ctransformer.IncludeTransformer {
	t := ctransformer.NewIncludeTransformer(path, filepath.Dir(path), opts.IncludePath, tmpl)
	t.Context = ctx
	t.Warnings = opts.Warnings
	t.Root = opts.Root

	return t
}

// macroTransformer is the AST macro transformer for the document at path.
func macroTransformer(ctx context.Context, path string, opts Options, tmpl *template.Template) *ctransformer.MacroTransformer {
	t := ctransformer.NewMacroTransformer(path, filepath.Dir(path), opts.IncludePath, tmpl)
	t.Context = ctx
	t.Root = opts.Root

	return t
}

// imageRenderer renders images, reading local ones from the document's root.
func (c *ConfluenceExtension) imageRenderer() html.Extension {
	r := crenderer.NewConfluenceImageRenderer(c.Stdlib, c, c.Path, c.Options.ImageAlign).(*crenderer.ConfluenceImageRenderer)
	r.Root = c.Options.Root
	r.ImageMaxWidth = c.Options.ImageMaxWidth

	return r
}

// linkRenderer renders links, reading linked files from the document's root.
func (c *ConfluenceExtension) linkRenderer() html.Extension {
	r := crenderer.NewConfluenceLinkRenderer(c.Stdlib, c, c.Path, c.Options.AttachReferenced).(*crenderer.ConfluenceLinkRenderer)
	r.Root = c.Options.Root
	r.Publishes = c.Options.Publishes

	return r
}

// fencedCodeBlockRenderer renders fenced code blocks and the diagrams in
// them, a d2 diagram reading what it names from the document's root.
func (c *ConfluenceExtension) fencedCodeBlockRenderer() html.Extension {
	r := crenderer.NewConfluenceFencedCodeBlockRenderer(c.ctx, c.Stdlib, c, c.Options.diagramConfig(), c.Path).(*crenderer.ConfluenceFencedCodeBlockRenderer)
	r.Root = c.Options.Root

	return r
}

// columnWidthsTransformer is the Column-Widths transformer for the document,
// reporting to its warnings.
func (c *ConfluenceExtension) columnWidthsTransformer() *ctransformer.ColumnWidthsTransformer {
	t := ctransformer.NewColumnWidthsTransformer(c.Path)
	t.Warnings = c.Options.Warnings

	return t
}

// ConfluenceExtension is the goldmark extension that renders Markdown as
// Confluence storage format, GitHub Alerts ([!NOTE], [!TIP], etc.) included.
// It is a parser.Extension and an html.Extension at once.
type ConfluenceExtension struct {
	// ctx is the compile's, handed to the renderers that draw diagrams and
	// formulas, since goldmark renders without one.
	ctx             context.Context
	Stdlib          *stdlib.Lib
	Path            string
	Options         Options
	Attachments     []attachment.Attachment
	Pipeline        *ctransformer.PipelineTransformer
	Links           *ctransformer.LinkTransformer
	AttachmentLinks *ctransformer.AttachmentTransformer
}

// NewConfluenceExtension creates a new instance of the ConfluenceExtension, the
// extension with GitHub Alerts support.
// It is the standalone version that does not depend on feature flags. ctx
// bounds the diagrams and formulas the extension's renderers draw.
func NewConfluenceExtension(ctx context.Context, stdlib *stdlib.Lib, path string, opts Options) *ConfluenceExtension {
	var tmpl *template.Template
	if stdlib != nil {
		// A page's own copy, for the reason pageTemplates gives. Cloning a
		// text/template set cannot fail once it has been parsed, which the
		// stdlib's has.
		tmpl, _ = stdlib.Templates.Clone()
	}

	return newConfluenceExtension(ctx, stdlib, path, opts, tmpl)
}

// newConfluenceExtension is NewConfluenceExtension with the template set the
// include and macro transformers parse into given by the caller.
func newConfluenceExtension(ctx context.Context, stdlib *stdlib.Lib, path string, opts Options, tmpl *template.Template) *ConfluenceExtension {
	pipeline := ctransformer.NewPipelineTransformer(
		// The base directory a template path is resolved against is the
		// document's directory, not the document itself. Passing path for both
		// made every relative Template: resolve under "doc.md/", which no
		// filesystem has, so the AST macro and include transformers only ever
		// worked when --include-path happened to cover the file.
		macroTransformer(ctx, path, opts, tmpl),
		includeTransformer(ctx, path, opts, tmpl),
	)
	return &ConfluenceExtension{
		ctx:             ctx,
		Stdlib:          stdlib,
		Path:            path,
		Options:         opts,
		Attachments:     []attachment.Attachment{},
		Pipeline:        pipeline,
		Links:           ctransformer.NewLinkTransformer(opts.ResolveLink),
		AttachmentLinks: ctransformer.NewAttachmentTransformer(opts.ResolveAttachment),
	}
}

func (c *ConfluenceExtension) Attach(a attachment.Attachment) {
	c.Attachments = append(c.Attachments, a)
}

// RendererOptions implements html.Extension. It registers, in order:
// 1. Core renderers for standard markdown elements
// 2. GitHub Alerts specific renderers (blockquote and text)
// 3. The renderers of the features that are switched on
//
// Each replaces html.New's renderer for the node kinds it names.
func (c *ConfluenceExtension) RendererOptions(cfg *html.Config) []html.Option {
	renderers := []html.Extension{
		// The String and TextBlock nodes the transformers build.
		ctransformer.NewHTMLRenderer(),

		// Core renderers (excluding blockquote and text which are replaced below)
		crenderer.NewConfluenceCodeBlockRenderer(c.Stdlib),
		c.fencedCodeBlockRenderer(),
		crenderer.NewConfluenceHeadingRenderer(c.Stdlib, c.Options.DropH1),
		c.imageRenderer(),
		crenderer.NewConfluenceParagraphRenderer(),
		c.linkRenderer(),
		crenderer.NewConfluenceTaskListRenderer(),
		crenderer.NewConfluenceDefinitionListRenderer(),

		// GitHub Alerts specific renderers. These handle both GitHub Alerts
		// and the "> Info:" blockquote syntax.
		crenderer.NewConfluenceGHAlertsBlockQuoteRenderer(),
		crenderer.NewConfluenceTextRenderer(c.Options.StripLinebreaks),

		// goldmark's footnote parser is always on, so `[^1]` is always parsed.
		// The only question is what renders it, and the alternative is the HTML
		// goldmark's footnote renderer emits -- ids and fragment links, neither
		// of which survives a Confluence page. That renderer is not registered
		// at all.
		crenderer.NewConfluenceFootnoteRenderer(c.Stdlib),
	}
	renderers = append(renderers, featureRenderers(c.Options.Features, featureDeps{c.ctx, c.Stdlib, c, c.Options})...)

	return rendererOptions(cfg, renderers)
}

// ParserOptions implements parser.Extension. It registers the AST
// transformers for macros, includes, layouts and GitHub Alerts, and the
// parsers of the features that are switched on.
func (c *ConfluenceExtension) ParserOptions(cfg *parser.Config) []parser.Option {
	opts := []parser.Option{
		parser.WithASTTransformers(ctransformer.ShapeTransformers()...),
		parser.WithASTTransformers(
			util.Prioritized[parser.ASTTransformer](c.Pipeline, 10),
			util.Prioritized[parser.ASTTransformer](ctransformer.NewLayoutTransformer(), 100),
			util.Prioritized[parser.ASTTransformer](ctransformer.NewGHAlertsTransformer(), 100),
			util.Prioritized[parser.ASTTransformer](c.columnWidthsTransformer(), 100),
			// Last, so that it sees the headings includes and macros brought in as
			// well as the ones written in the file, and so that heading ids have
			// already been assigned.
			util.Prioritized[parser.ASTTransformer](ctransformer.NewAnchorTransformer(), 900),
			// After the anchor transformer, so a heading that a manual anchor sits
			// beside has already been matched to the links that name it.
			util.Prioritized[parser.ASTTransformer](ctransformer.NewManualAnchorTransformer(), 901),
			// After includes and macros have brought their content in, so links
			// inside an included fragment are resolved too.
			// Before link resolution, so that a path a document declared as an
			// attachment is taken as one rather than looked up as a page.
			util.Prioritized[parser.ASTTransformer](c.AttachmentLinks, 905),
			util.Prioritized[parser.ASTTransformer](c.Links, 910),
		),
	}

	// <details> reaches here only because the document wrote the tag, and the
	// storage format has no way to carry it, so leaving it alone publishes
	// markup Confluence discards or rejects. There is nothing to opt into.
	opts = append(opts, parser.WithASTTransformers(
		util.Prioritized[parser.ASTTransformer](ctransformer.NewDetailsTransformer(), 110),
	))

	// An <img> is a void tag, which the storage format -- being XML -- cannot
	// carry as written. Publishing one unconverted is how a page ends up
	// malformed rather than how it ends up without a picture, so this is a
	// correctness pass and not something to enable.
	//
	// After the <details> and layout transformers, which rewrite a block they
	// own into a Text node of markup, so that an <img> inside one is found
	// there. At the same number as <details> the order between the two was
	// whatever the sort left it.
	opts = append(opts, parser.WithASTTransformers(
		util.Prioritized[parser.ASTTransformer](ctransformer.NewHTMLImgTransformer(), 115),
	))

	opts = append(opts, featureParserOptions(c.Options.Features, cfg)...)

	opts = append(opts,
		// Close the void elements, quote the attributes, escape the bare "&"s and
		// repair the comments an author may have written by hand, which Markdown
		// allows and storage format does not.
		// After everything below it that owns raw HTML of its own -- the <img> and
		// <details> transformers, and the manual anchor one at 901 -- so that this
		// only sees what they left behind, and never turns an <img> or an
		// <a id="a&b"> into storage format the transformer that owns it would then
		// fail to recognise.
		parser.WithASTTransformers(
			util.Prioritized[parser.ASTTransformer](ctransformer.NewXMLWellFormedTransformer(), 950),
		),
		// Add confluence tag parser for <ac:*/> tags, tried before goldmark's
		// link parser at 200.
		parser.WithInlineParsers(
			util.Prioritized(cparser.NewConfluenceTagParser(), 199),
		),
	)

	return opts
}
