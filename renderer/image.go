package renderer

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/stdlib"
	ctransformer "github.com/kovetskiy/mark/v17/transformer"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/renderer"
	"github.com/yuin/goldmark/v2/renderer/html"
	"github.com/yuin/goldmark/v2/util"
)

// calculateAlign determines the appropriate ac:align value
// Images >= 760px must use "center" alignment, smaller images can use configured alignment
func calculateAlign(configuredAlign string, width string) string {
	if configuredAlign == "" {
		return ""
	}

	if width != "" {
		widthInt, err := strconv.Atoi(width)
		if err == nil && widthInt >= 760 {
			return "center"
		}
	}

	return configuredAlign
}

// calculateLayout determines the appropriate ac:layout value based on width and alignment
// Images >= 1800px use "full-width", images >= 760px use "wide", otherwise based on alignment
// These thresholds are based on Confluence's behavior as of 2026-02, but may need adjustment in the future
// Returns empty string if no alignment is configured
func calculateLayout(align string, width string) string {
	if align == "" {
		return ""
	}

	if width != "" {
		widthInt, err := strconv.Atoi(width)
		if err == nil {
			if widthInt >= 1800 {
				return "full-width"
			}
			if widthInt >= 760 {
				return "wide"
			}
		}
	}

	switch align {
	case "left":
		return "align-start"
	case "center":
		return "center"
	case "right":
		return "align-end"
	default:
		return ""
	}
}

// calculateDisplayWidth determines the display width
// Full-width layout uses 1800px, otherwise uses original width
func calculateDisplayWidth(originalWidth string, layout string) string {
	if layout == "full-width" {
		return "1800"
	}
	return originalWidth
}

// placement is the ac:align, ac:layout and ac:width of an image displayed
// width wide. With fit the image is given no width: Confluence then shows it at
// its own size and shrinks it to fit a narrower column, which it does not do
// for an image given a width. It is still centred when wide, but given no
// breakout layout, which would widen it past its column.
func placement(align, width string, fit bool) (effectiveAlign, layout, displayWidth string) {
	effectiveAlign = calculateAlign(align, width)
	if fit {
		width = ""
	}
	layout = calculateLayout(effectiveAlign, width)

	return effectiveAlign, layout, calculateDisplayWidth(width, layout)
}

// capWidth returns width, or limit when width is a pixel count above it. A
// limit of 0 or less, or a width that is not a pixel count, leaves width as it
// is.
func capWidth(width string, limit int) string {
	if limit <= 0 {
		return width
	}
	if w, err := strconv.Atoi(width); err == nil && w > limit {
		return strconv.Itoa(limit)
	}
	return width
}

// cappedWidth is the width an image of originalWidth is displayed at before
// its layout is worked out: explicitWidth resolved against originalWidth, and
// capped at ImageMaxWidth unless the author gave the image a size in pixels,
// as a width or as a height that the cap would no longer match.
func (r *ConfluenceImageRenderer) cappedWidth(explicitWidth, explicitHeight, originalWidth string) string {
	width := resolveWidth(explicitWidth, originalWidth)
	if explicitHeight != "" || explicitWidth != "" && !strings.HasSuffix(explicitWidth, "%") {
		return width
	}

	return capWidth(width, r.ImageMaxWidth)
}

// declaredWidth is the width an image whose destination is a URL is displayed
// at: explicitWidth, unless the URL is that of an attachment the document
// declared, and ImageMaxWidth caps the file's own width.
func (r *ConfluenceImageRenderer) declaredWidth(n *ast.Image, explicitWidth, explicitHeight string, source []byte) string {
	local, ok := ctransformer.AttributeText(n, ctransformer.AttachmentSourceAttribute, source)
	if !ok || r.ImageMaxWidth <= 0 {
		return explicitWidth
	}

	attached, err := attachment.ResolveLocalAttachment(r.Root, filepath.Dir(r.Path), local)
	if err != nil {
		return explicitWidth
	}

	originalWidth, _ := sizeToCap(attached, r.ImageMaxWidth)
	if originalWidth == "" {
		return explicitWidth
	}

	capped := r.cappedWidth(explicitWidth, explicitHeight, originalWidth)
	if capped == resolveWidth(explicitWidth, originalWidth) {
		return explicitWidth
	}

	return capped
}

// resolveWidth calculates the effective pixel width if explicitWidth is a percentage (e.g. "50%")
// and originalWidth is known. Otherwise returns explicitWidth or originalWidth.
func resolveWidth(explicitWidth string, originalWidth string) string {
	if explicitWidth == "" {
		return originalWidth
	}
	if strings.HasSuffix(explicitWidth, "%") && originalWidth != "" {
		percentStr := strings.TrimSuffix(explicitWidth, "%")
		if percent, err := strconv.ParseFloat(percentStr, 64); err == nil {
			if origWidth, err := strconv.ParseFloat(originalWidth, 64); err == nil {
				return strconv.Itoa(int(math.Round((percent / 100.0) * origWidth)))
			}
		}
	}
	return explicitWidth
}

type ConfluenceImageRenderer struct {
	htmlOptions

	Stdlib      *stdlib.Lib
	Path        string
	Attachments attachment.Attacher
	ImageAlign  string
	// ImageMaxWidth caps the width, in pixels, an attached image without a
	// width attribute of its own is displayed at; 0 is no limit.
	ImageMaxWidth int
	// ImageFit gives an attached image its author did not size no display
	// width, so that it is shown at its own size and shrunk to fit a narrower
	// column.
	ImageFit bool

	// Root is where a local image is read from; the zero Root is the disk.
	Root attachment.Root
}

// NewConfluenceImageRenderer creates a new instance of the ConfluenceImageRenderer
func NewConfluenceImageRenderer(stdlib *stdlib.Lib, attachments attachment.Attacher, path string, imageAlign string, opts ...html.Option) html.Extension {
	r := &ConfluenceImageRenderer{
		Stdlib:      stdlib,
		Path:        path,
		Attachments: attachments,
		ImageAlign:  imageAlign,
	}
	r.htmlOptions = newHTMLOptions(opts)
	return r
}

// RendererOptions implements html.Extension.
func (r *ConfluenceImageRenderer) RendererOptions(cfg *html.Config) []html.Option {
	r.configure(cfg)

	return []html.Option{html.WithNodeRenderers(map[ast.NodeKind]html.NodeRenderer{
		ast.KindImage: nodeRenderer(r.renderImage),
	})}
}

// renderImage renders an inline image
func (r *ConfluenceImageRenderer) renderImage(writer util.BufWriter, source []byte, node ast.Node, entering bool, rc renderer.Context) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.Image)

	// Read as CommonMark defines it before anything looks at it, which is
	// also what goldmark's own renderer checks for a dangerous scheme.
	destination := n.Destination.Value(source)

	if !r.Unsafe && html.IsDangerousURL(destination) {
		return ast.WalkContinue, nil
	}

	explicitWidth, _ := ctransformer.AttributeText(n, "width", source)
	explicitHeight, _ := ctransformer.AttributeText(n, "height", source)
	explicitAlign, _ := ctransformer.AttributeText(n, "align", source)

	align := r.ImageAlign
	if explicitAlign != "" {
		align = explicitAlign
	}

	attached, err := r.resolveLocalImage(destination)

	// A path that reaches outside the project is refused rather than quietly
	// treated as a URL. The file is not uploaded either way, but publishing a
	// broken image and saying nothing leaves the author to work out why, and
	// leaves a document that tried to read somewhere it should not looking
	// like a typo.
	if errors.Is(err, attachment.ErrOutsideProject) {
		line, col := GetLineCol(source, node.Pos())

		return ast.WalkStop, fmt.Errorf("line %d, col %d: %w", line, col, err)
	}

	// We were unable to resolve it locally, treat as URL
	if err != nil {
		width := r.declaredWidth(n, explicitWidth, explicitHeight, source)
		effectiveAlign, effectiveLayout, displayWidth := placement(align, width, false)

		err = r.Stdlib.Templates.ExecuteTemplate(
			writer,
			"ac:image",
			struct {
				Align          string
				Layout         string
				OriginalWidth  string
				OriginalHeight string
				Width          string
				Height         string
				Title          string
				Alt            string
				Attachment     string
				Url            string
			}{
				effectiveAlign,
				effectiveLayout,
				"",
				"",
				displayWidth,
				explicitHeight,
				n.Title.Value(source),
				r.imageAlt(n, source),
				"",
				destination,
			},
		)
	} else {
		r.Attachments.Attach(attached)

		originalWidth, originalHeight := sizeToCap(attached, r.ImageMaxWidth)
		effectiveWidth := r.cappedWidth(explicitWidth, explicitHeight, originalWidth)
		fit := r.ImageFit && explicitWidth == "" && explicitHeight == ""
		effectiveAlign, effectiveLayout, displayWidth := placement(align, effectiveWidth, fit)

		err = r.Stdlib.Templates.ExecuteTemplate(
			writer,
			"ac:image",
			struct {
				Align          string
				Layout         string
				OriginalWidth  string
				OriginalHeight string
				Width          string
				Height         string
				Title          string
				Alt            string
				Attachment     string
				Url            string
			}{
				effectiveAlign,
				effectiveLayout,
				originalWidth,
				originalHeight,
				displayWidth,
				explicitHeight,
				n.Title.Value(source),
				r.imageAlt(n, source),
				attached.Filename,
				"",
			},
		)
	}

	if err != nil {
		return ast.WalkStop, err
	}

	return ast.WalkSkipChildren, nil
}

// resolveLocalImage finds the file an image destination names beside the
// document, trying each spelling of it in turn.
//
// "my%20file.png" and "my\_file.png" name the same files as "<my file.png>" and
// "my_file.png", and were published as a relative ri:url instead: a broken
// image, with the file never uploaded. A path that reaches outside the project
// stops the search, whichever spelling reached it.
//
// Each spelling is resolved as written, never as a pattern: an image names one
// file, and "img[1].png" read as a glob published img1.png in its place.
func (r *ConfluenceImageRenderer) resolveLocalImage(destination string) (attachment.Attachment, error) {
	err := errors.New("not a local file")

	for _, path := range ctransformer.LocalImagePaths(destination) {
		var attached attachment.Attachment

		attached, err = attachment.ResolveLocalAttachment(r.Root, filepath.Dir(r.Path), path)
		if err == nil || errors.Is(err, attachment.ErrOutsideProject) {
			return attached, err
		}
	}

	return attachment.Attachment{}, err
}

// imageAlt is the alt text as its text, ready to be escaped once by the
// template, read the way the title's Value is: written as Markdown it still
// carries its backslash escapes and entity references, and passing those
// through would put `\&#34;` and `&amp;amp;` on the page where `"` and `&` are
// meant.
func (r *ConfluenceImageRenderer) imageAlt(n *ast.Image, source []byte) string {
	var buf bytes.Buffer
	r.writeAltText(&buf, n, source)

	return buf.String()
}

// https://github.com/yuin/goldmark/blob/c446c414ef3a41fb562da0ae5badd18f1502c42f/renderer/html/html.go
//
// Nothing here is escaped: the result is interpolated into an attribute by the
// ac:image template, which escapes it, and escaping here as well puts a literal
// &amp;amp; on the page.
func (r *ConfluenceImageRenderer) writeAltText(buf *bytes.Buffer, n ast.Node, source []byte) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ctransformer.String:
			// The <img> transformer hands the alt text over as a plain String,
			// and only the IsCode branch existed, so every alt written as an
			// HTML attribute was silently dropped while the Markdown spelling
			// kept its own. It is already the text: the HTML parser decoded it.
			buf.Write(t.Value)
		case *ast.CodeSpan:
			// A code span's text, where a backslash is a backslash.
			buf.WriteString(t.Value.Value(source))
		case *ast.Text:
			// Markdown, read the way goldmark reads it -- backslash escapes
			// dropped, entity and numeric references resolved -- as text
			// rather than HTML. Borrowing goldmark's decoder keeps the edge
			// cases its own: "\&amp;" is the five characters "&amp;", not "&".
			_, _ = ctransformer.DecodeMarkdownTo(buf, t.Value.Bytes(source))
		default:
			r.writeAltText(buf, c, source)
		}
	}
}
