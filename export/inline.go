package export

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kovetskiy/mark/v17/internal/syntax"
)

type inlineContext struct {
	// singleLine is a heading or a table cell, which cannot break a line: a
	// soft break is written as a space, and a hard one as <br/>.
	singleLine bool
	// table is a GFM table cell, where a pipe has to be escaped.
	table bool
}

// inlineWriter renders a run of inline nodes.
type inlineWriter struct {
	c   *converter
	ctx inlineContext
	b   strings.Builder

	// trailingBreaks counts the hard line breaks, written with a backslash,
	// that what has been written so far ends in. The newline of the last one
	// replaces the one the text after it starts with.
	trailingBreaks int
}

func (c *converter) inline(ctx inlineContext) *inlineWriter {
	return &inlineWriter{c: c, ctx: ctx}
}

func (w *inlineWriter) finish() string {
	// Hard breaks at the very end break nothing, and Markdown would read
	// the backslash of one as text.
	out, _ := w.withoutTrailingBreaks()

	return strings.TrimRight(out, " \n")
}

func (w *inlineWriter) write(s string) {
	if s == "" {
		return
	}
	// Space after a hard break shows nowhere, and would hide the break from
	// what takes the trailing ones off.
	if w.trailingBreaks > 0 && strings.Trim(s, " \t\n") == "" {
		return
	}
	w.b.WriteString(s)
	w.trailingBreaks = 0
}

// hardBreak is a hard line break as Markdown writes it.
const hardBreak = "\\\n"

// withoutTrailingBreaks is what has been written, less the hard line breaks
// it ends in, and how many those are. Inside emphasis or a link the backslash
// of the last one would escape the closing delimiter, so they are written
// after it.
func (w *inlineWriter) withoutTrailingBreaks() (string, int) {
	out := w.b.String()

	return out[:len(out)-w.trailingBreaks*len(hardBreak)], w.trailingBreaks
}

func (w *inlineWriter) lineBreaks(count int) {
	for range count {
		w.lineBreak()
	}
}

// writeLink writes a link, escaping a "!" just before it, which would make it
// an image.
func (w *inlineWriter) writeLink(link string) {
	if s := w.b.String(); strings.HasSuffix(s, "!") && !strings.HasSuffix(s, `\!`) {
		w.b.Reset()
		w.b.WriteString(s[:len(s)-1] + `\!`)
	}
	w.write(link)
}

func (w *inlineWriter) lastRune() rune {
	s := w.b.String()
	if s == "" {
		return 0
	}
	r, _ := utf8.DecodeLastRuneInString(s)

	return r
}

func (w *inlineWriter) nodes(nodes []*node) {
	for _, n := range nodes {
		w.node(n)
	}
}

func (w *inlineWriter) node(n *node) {
	if n.kind == textNode {
		w.text(n.text)
		return
	}

	switch n.name {
	case "strong", "b":
		w.emphasis(n, "**", "strong")
	case "em", "i":
		w.emphasis(n, "*", "em")
	case "s", "del", "strike":
		w.emphasis(n, "~~", "del")
	case "code", "tt":
		w.codeSpan(n)
	case "a":
		w.link(n)
	case "br":
		w.lineBreak()
	case "ac:link":
		w.acLink(n)
	case "ac:image":
		w.image(n)
	case "ac:inline-comment-marker":
		// Inline comments belong to Confluence, which keeps them, and to
		// --preserve-comments, which puts their markers back on publish.
		w.nodes(n.children)
	case "p":
		// A paragraph inside something that holds only inline content -- a
		// task body, a table cell -- is its text.
		w.nodes(n.children)
	default:
		w.raw(n)
	}
}

// rendersRaw reports whether an element is written as storage format rather
// than as Markdown.
func (c *converter) rendersRaw(n *node) bool {
	w := c.inline(inlineContext{})
	switch n.name {
	case "strong", "b", "em", "i", "s", "del", "strike", "code", "tt", "br", "ac:inline-comment-marker":
		return false
	case "a":
		return !w.plainLink(n)
	case "ac:link":
		_, ok := w.acLinkMarkdown(n)
		return !ok
	case "ac:image":
		_, ok := w.imageMarkdown(n, false)
		return !ok
	}

	return true
}

// raw writes an element as storage format. An HTML element Markdown has no
// syntax for -- <span style>, <u>, <sup> -- keeps its tags, and what it holds
// is still converted; anything Confluence's own is written whole.
func (w *inlineWriter) raw(n *node) {
	if !strings.Contains(n.name, ":") && !isBlock(n) && len(n.children) > 0 {
		w.write(w.c.openTag(n))
		w.nodes(n.children)
		w.write("</" + n.name + ">")
		return
	}

	w.write(w.c.raw(n, rawInline))
}

func (w *inlineWriter) text(text string) {
	if w.ctx.singleLine {
		text = softBreakSpaces.ReplaceAllString(text, " ")
	} else {
		text = softBreakSpaces.ReplaceAllString(text, "\n")
	}

	if w.trailingBreaks > 0 {
		text = strings.TrimLeft(text, " \t\n")
	}

	// What was written before -- text ending in "<" ahead of an inline
	// comment's marker, say -- is what the text follows.
	w.write(escapeInline(text, inlineOptions{table: w.ctx.table, after: w.lastRune()}))
}

func (w *inlineWriter) lineBreak() {
	if w.ctx.singleLine {
		if w.ctx.table {
			w.write("<br/>")
		} else {
			w.write(" ")
		}
		return
	}

	breaks := w.trailingBreaks
	w.write(hardBreak)
	w.trailingBreaks = breaks + 1
}

// emphasis writes strong, emphasis and strikethrough with Markdown's
// delimiters where they are sure to be read back as such, and as the HTML
// element where they might not be: "**" has to touch the text it wraps, and
// next to punctuation it only counts when the other side is space or
// punctuation too.
func (w *inlineWriter) emphasis(n *node, delimiter, tag string) {
	sub := w.c.inline(w.ctx)
	sub.nodes(n.children)
	inner, breaks := sub.withoutTrailingBreaks()

	core := strings.TrimLeftFunc(inner, unicode.IsSpace)
	lead := inner[:len(inner)-len(core)]
	trimmed := strings.TrimRightFunc(core, unicode.IsSpace)
	trail := core[len(trimmed):]
	core = trimmed

	if breaks > 0 {
		// Space ahead of a line break shows nowhere.
		trail = ""
	}

	w.write(lead)
	if core == "" {
		w.write(trail)
		w.lineBreaks(breaks)
		return
	}

	first, _ := utf8.DecodeRuneInString(core)
	last, _ := utf8.DecodeLastRuneInString(core)

	next := rune(' ')
	if breaks > 0 {
		next = '\\'
	} else if trail == "" {
		next = followingRune(n)
	}

	opens := !isPunct(first) || isSpaceOrPunct(w.lastRune())
	closes := !isPunct(last) || isSpaceOrPunct(next)
	// Right after the same delimiter, as in <strong>a</strong><strong>b</strong>,
	// the two runs would read as one.
	adjacent := w.lastRune() == rune(delimiter[0])

	if opens && closes && !adjacent && !strings.Contains(core, "\n") {
		w.write(delimiter + core + delimiter)
	} else {
		w.write("<" + tag + ">" + core + "</" + tag + ">")
	}
	w.write(trail)
	w.lineBreaks(breaks)
}

func isPunct(r rune) bool {
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func isSpaceOrPunct(r rune) bool {
	return r == 0 || unicode.IsSpace(r) || isPunct(r)
}

// followingRune is the first character after n, as far as can be told from
// here: the text of what follows it, up through the inline elements it sits
// in. Nothing after it reads as a space.
func followingRune(n *node) rune {
	for current := n; current != nil && current.parent != nil; current = current.parent {
		siblings := current.parent.children
		found := false
		for _, sibling := range siblings {
			if found {
				text := sibling.textContent()
				if sibling.kind == elementNode && text == "" {
					// An element with no text of its own is written as
					// markup, which starts with punctuation.
					return '<'
				}
				if text != "" {
					r, _ := utf8.DecodeRuneInString(text)
					return r
				}
			}
			if sibling == current {
				found = true
			}
		}

		if isBlock(current.parent) || current.parent.name == storageRoot {
			break
		}
	}

	return ' '
}

// codeSpan writes code as a code span, with a run of backticks longer than
// any inside it.
func (w *inlineWriter) codeSpan(n *node) {
	content := strings.ReplaceAll(n.textContent(), "\n", " ")
	if content == "" {
		return
	}

	// Right after another code span the backticks would run together.
	if w.lastRune() == '`' {
		w.raw(n)
		return
	}

	if w.ctx.table {
		content = strings.ReplaceAll(content, "|", "\\|")
	}

	f := fence(content, 1)
	pad := ""
	if strings.HasPrefix(content, "`") || strings.HasSuffix(content, "`") ||
		(len(content) > 1 && content[0] == ' ' && content[len(content)-1] == ' ' && strings.TrimSpace(content) != "") {
		pad = " "
	}

	w.write(f + pad + content + pad + f)
}

// plainAttrs reports whether an element carries only the attributes named.
func plainAttrs(n *node, allowed ...string) bool {
	for _, a := range n.attrs {
		ok := false
		for _, name := range allowed {
			if a.name == name {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}

	return true
}

// plainLink reports whether an <a> can be written as a Markdown link: it says
// nothing a link cannot, and publishing reads its address as written.
func (w *inlineWriter) plainLink(n *node) bool {
	if !plainAttrs(n, "href", "title") {
		return false
	}

	href := n.attr("href")
	if w.c.opts.Reading || !linkNamesFile(href) {
		return true
	}

	_, _, exported := w.exportedPage(href)

	return exported
}

// linkNamesFile reports whether publishing would look beside the document
// for what a link's address names: a document to link to as a page, a file to
// attach, or with "ac:" a page by its title. On the page the address is
// relative to the page, so it is kept as the <a> it was, which publishing
// leaves alone.
func linkNamesFile(href string) bool {
	if href == "" || strings.Contains(href, "://") {
		return false
	}

	for _, prefix := range []string{"#", "/", "mailto:"} {
		if strings.HasPrefix(href, prefix) {
			return false
		}
	}

	return true
}

// imageNamesFile is linkNamesFile for an image's address. Publishing looks
// beside the document for any image that names no host.
func imageNamesFile(src string) bool {
	return !strings.Contains(src, "://")
}

// exportedPage is the file of the exported page a URL on the page points at.
func (w *inlineWriter) exportedPage(href string) (path, title string, ok bool) {
	if w.c.opts.PageURLPath == nil {
		return "", "", false
	}

	return w.c.opts.PageURLPath(href)
}

// link writes an <a>, as an autolink when it shows its own address.
func (w *inlineWriter) link(n *node) {
	if !w.plainLink(n) {
		w.raw(n)
		return
	}

	href := n.attr("href")
	title := n.attr("title")
	text := n.textContent()

	dest := destination(href)
	path, pageTitle, exported := w.exportedPage(href)
	if exported {
		dest = destination(pathDestination(path))
		// A link showing its own address would go on showing the old URL; it
		// shows the page's title instead.
		if strings.TrimSuffix(text, "/") == strings.TrimSuffix(href, "/") && len(n.elements()) == 0 && pageTitle != "" {
			w.writeLink("[" + escapeInline(pageTitle, inlineOptions{table: w.ctx.table}) + "](" + dest + linkTitle(title) + ")")
			return
		}
	} else if title == "" && len(n.elements()) == 0 && !strings.ContainsAny(href, " <>\n") {
		if (strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "http://")) && text == href {
			w.write("<" + href + ">")
			return
		}
		if address, ok := strings.CutPrefix(href, "mailto:"); ok && text == address && strings.Contains(address, "@") {
			w.write("<" + address + ">")
			return
		}
	}

	sub := w.c.inline(w.ctx)
	sub.nodes(n.children)
	inner, breaks := sub.withoutTrailingBreaks()

	w.writeLink("[" + strings.TrimSpace(inner) + "](" + dest + linkTitle(title) + ")")
	w.lineBreaks(breaks)
}

// destination writes a link destination: as it is where it can be, and in
// angle brackets where it holds a space or a parenthesis.
func destination(href string) string {
	if href == "" {
		return ""
	}

	if !strings.ContainsAny(href, " ()<>\\\t\n") {
		return href
	}

	href = strings.NewReplacer("<", "%3C", ">", "%3E", "\n", "%0A", "\\", "\\\\").Replace(href)

	return "<" + href + ">"
}

func linkTitle(title string) string {
	if title == "" {
		return ""
	}

	return ` "` + titleEscaper.Replace(title) + `"`
}

// titleEscaper escapes a link title; "<\!" keeps "<!--" from being read as a
// directive.
var titleEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "<!", `<\!`)

// pathDestination writes the path of a downloaded attachment as a link
// destination, percent-encoding what a URL cannot hold as it is: mark decodes
// it again when it looks for the file.
func pathDestination(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		ch := path[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9',
			ch == '-', ch == '.', ch == '_', ch == '~', ch == '/', ch >= 0x80:
			b.WriteByte(ch)
		default:
			b.WriteString("%" + strings.ToUpper(hex(ch)))
		}
	}

	return b.String()
}

func hex(ch byte) string {
	const digits = "0123456789abcdef"

	return string([]byte{digits[ch>>4], digits[ch&0xf]})
}

// linkBody is what an ac:link shows, and whether it has anything to show.
func (w *inlineWriter) linkBody(n *node) (string, bool) {
	if body := n.child("ac:plain-text-link-body"); body != nil {
		text := body.textContent()
		if strings.TrimSpace(text) != "" {
			return escapeInline(strings.Join(strings.Fields(text), " "), inlineOptions{table: w.ctx.table}), true
		}
	}

	if body := n.child("ac:link-body"); body != nil {
		sub := w.c.inline(inlineContext{singleLine: true, table: w.ctx.table})
		sub.nodes(body.children)
		if text := strings.TrimSpace(sub.b.String()); text != "" {
			return text, true
		}
	}

	return "", false
}

// literalLinkText is the text of a link to a page or an attachment, which mark
// publishes from the characters of [text] as they are written -- escapes and
// emphasis markers included, not what they mean. Only text that needs no
// escaping can be written there; fallback is shown when the link has none.
func (w *inlineWriter) literalLinkText(n *node, fallback string) (string, bool) {
	text := ""
	if body := n.child("ac:plain-text-link-body"); body != nil {
		text = body.textContent()
	} else if body := n.child("ac:link-body"); body != nil {
		if len(body.elements()) > 0 {
			return "", false
		}
		text = body.textContent()
	}

	if strings.TrimSpace(text) == "" {
		text = fallback
	}

	if strings.ContainsAny(text, "\n\r") || (w.ctx.table && strings.Contains(text, "|")) {
		return "", false
	}

	escaped := strings.NewReplacer(`\[`, "[", `\]`, "]").Replace(escapeInline(text, inlineOptions{}))
	if escaped != text || strings.TrimSpace(text) != text {
		return "", false
	}

	depth := 0
	for _, r := range text {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
			if depth < 0 {
				return "", false
			}
		}
	}

	return text, depth == 0
}

func (w *inlineWriter) acLink(n *node) {
	if text, ok := w.acLinkMarkdown(n); ok {
		w.writeLink(text)
		return
	}

	w.write(w.c.raw(n, rawInline))
}

// readingPageDestination is where a link to the page titled title, in space
// ("" for the page's own), goes in Markdown that is read rather than
// published: the document it is exported to, with the anchor, or else its
// address, without one, since Confluence spells an anchor in a page's address
// its own way. A link to an anchor on the page itself stays on the page.
func (w *inlineWriter) readingPageDestination(space, title, anchor string) (string, bool) {
	if space == "" {
		if anchor != "" && title == w.c.opts.Title {
			return "#" + anchor, true
		}
		if w.c.opts.PagePath != nil {
			if path, ok := w.c.opts.PagePath(title); ok {
				dest := pathDestination(path)
				if anchor != "" {
					dest += "#" + anchor
				}
				return dest, true
			}
		}
	}
	if w.c.opts.PageURL != nil {
		return w.c.opts.PageURL(space, title)
	}
	return "", false
}

// readingPageLink writes a link to the page target names, in Markdown that is
// read rather than published, with the link's own text or else the page's
// title, if the page can be found.
func (w *inlineWriter) readingPageLink(target *node, anchor, text string, hasText bool) (string, bool) {
	title := target.attr("ri:content-title")
	if title == "" || strings.ContainsAny(title, "<>\n") {
		return "", false
	}
	space := target.attr("ri:space-key")
	if space == w.c.opts.Space {
		space = ""
	}

	dest, ok := w.readingPageDestination(space, title, anchor)
	if !ok {
		return "", false
	}
	if !hasText {
		text = escapeInline(title, inlineOptions{table: w.ctx.table})
	}
	return "[" + text + "](" + destination(dest) + ")", true
}

// titleDestination matches a page title that can be written after "ac:" as it
// is.
var titleDestination = regexp.MustCompile(`^[^\s()<>\\]+$`)

// acLinkMarkdown writes an ac:link the way mark writes one in Markdown, if it
// can: to an anchor on the page, to a page in the same space by title, or to
// an attachment of the page.
func (w *inlineWriter) acLinkMarkdown(n *node) (string, bool) {
	anchor := n.attr("ac:anchor")

	var target *node
	for _, child := range n.elements() {
		if strings.HasPrefix(child.name, "ri:") {
			if target != nil {
				return "", false
			}
			target = child
		}
	}

	text, hasText := w.linkBody(n)

	// Markdown that is read is not published back, so attributes that only
	// change how Confluence shows a page link, such as an inline card's, do
	// not stop it being written.
	if w.c.opts.Reading && target != nil && target.is("ri:page") {
		if link, ok := w.readingPageLink(target, anchor, text, hasText); ok {
			return link, true
		}
	}

	for _, a := range n.attrs {
		if a.name != "ac:anchor" {
			return "", false
		}
	}

	switch {
	case target == nil:
		if anchor == "" || !hasText || strings.ContainsFunc(anchor, unicode.IsSpace) {
			return "", false
		}

		return "[" + text + "](" + destination("#"+anchor) + ")", true

	case target.is("ri:page"):
		title := target.attr("ri:content-title")
		if title == "" || strings.ContainsAny(title, "<>\n") || !plainAttrs(target, "ri:content-title", "ri:space-key", "ri:version-at-save") {
			return "", false
		}
		if target.attr("ri:space-key") != "" && target.attr("ri:space-key") != w.c.opts.Space {
			return "", false
		}

		// A title mark would split into a title and an anchor cannot be
		// written.
		if _, misread := syntax.SplitPageAnchor(title); misread != "" {
			return "", false
		}
		if strings.ContainsFunc(anchor, unicode.IsSpace) {
			return "", false
		}

		text, ok := w.literalLinkText(n, title)
		if !ok {
			return "", false
		}

		if w.c.opts.PagePath != nil {
			if path, ok := w.c.opts.PagePath(title); ok {
				dest := pathDestination(path)
				if anchor != "" {
					dest += "#" + anchor
				}
				return "[" + text + "](" + destination(dest) + ")", true
			}
		}

		dest := "ac:" + title
		if anchor != "" {
			dest += "#" + anchor
		}
		if titleDestination.MatchString(dest) {
			dest = "(" + dest + ")"
		} else {
			dest = "(<" + dest + ">)"
		}

		return "[" + text + "]" + dest, true

	case target.is("ri:attachment"):
		if anchor != "" || len(target.elements()) > 0 || !plainAttrs(target, "ri:filename", "ri:version-at-save") {
			return "", false
		}

		filename := target.attr("ri:filename")
		if filename == "" {
			return "", false
		}
		text, ok := w.literalLinkText(n, filename)
		if !ok {
			return "", false
		}

		return "[" + text + "](" + pathDestination(w.c.useAttachment(filename, false)) + ")", true
	}

	return "", false
}

func (w *inlineWriter) image(n *node) {
	if text, ok := w.imageMarkdown(n, true); ok {
		w.write(text)
		return
	}

	w.write(w.c.raw(n, rawInline))
}

// imageAttrs are the attributes of ac:image publishing the image again sets
// or does not need: the dimensions mark reads from the file itself, and the
// placement Confluence's editor adds.
var imageAttrs = []string{
	"ac:alt", "ac:title", "ac:width", "ac:height", "ac:original-width", "ac:original-height",
	"ac:custom-width", "ac:align", "ac:layout", "ac:thumbnail", "ac:queryparams", "ac:src",
}

// imageMarkdown writes an image: as ![alt](path) where that is all it says,
// and as <img> -- which mark reads too -- where it is shown at a size of its
// own. use says whether to record the attachment it shows.
func (w *inlineWriter) imageMarkdown(n *node, use bool) (string, bool) {
	if !plainAttrs(n, imageAttrs...) {
		return "", false
	}

	var target *node
	for _, child := range n.elements() {
		if target != nil {
			return "", false
		}
		target = child
	}
	if target == nil {
		return "", false
	}

	var src string
	switch {
	case target.is("ri:attachment") && len(target.elements()) == 0 && plainAttrs(target, "ri:filename", "ri:version-at-save"):
		filename := target.attr("ri:filename")
		if filename == "" {
			return "", false
		}
		if use {
			src = pathDestination(w.c.useAttachment(filename, false))
		} else {
			src = pathDestination(w.c.attachmentPath(filename))
		}
	case target.is("ri:url") && plainAttrs(target, "ri:value"):
		src = target.attr("ri:value")
		if src == "" {
			return "", false
		}
		// Kept as storage format, which publishing leaves alone: on the
		// page the address is relative to the page.
		if !w.c.opts.Reading && imageNamesFile(src) {
			return "", false
		}
	default:
		return "", false
	}

	alt := n.attr("ac:alt")
	title := n.attr("ac:title")
	width := n.attr("ac:width")
	height := n.attr("ac:height")

	sized := height != "" || (width != "" && width != n.attr("ac:original-width") &&
		!cappedBy(width, n.attr("ac:original-width"), w.c.opts.ImageMaxWidth))
	if sized {
		var b strings.Builder
		b.WriteString(`<img src="` + escapeAttr(src) + `"`)
		if width != "" {
			b.WriteString(` width="` + escapeAttr(width) + `"`)
		}
		if height != "" {
			b.WriteString(` height="` + escapeAttr(height) + `"`)
		}
		if alt != "" {
			b.WriteString(` alt="` + escapeAttr(alt) + `"`)
		}
		if title != "" {
			b.WriteString(` title="` + escapeAttr(title) + `"`)
		}
		b.WriteString(" />")

		return b.String(), true
	}

	return "![" + escapeInline(alt, inlineOptions{table: w.ctx.table}) + "](" + destination(src) + linkTitle(title) + ")", true
}

// cappedBy reports whether an image displayed at width, of originalWidth, is
// one --image-max-width set at limit capped: limit wide, and narrower than
// itself.
func cappedBy(width, originalWidth string, limit int) bool {
	original, err := strconv.Atoi(originalWidth)

	return limit > 0 && err == nil && original > limit && width == strconv.Itoa(limit)
}
