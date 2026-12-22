package page

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/confluence"
	"github.com/kovetskiy/mark/v17/internal/logctx"
	"github.com/kovetskiy/mark/v17/internal/mdsource"
	"github.com/kovetskiy/mark/v17/internal/syntax"
	"github.com/kovetskiy/mark/v17/metadata"
	"github.com/kovetskiy/mark/v17/report"
)

// LinkFiles is where a relative link's target is looked for and read.
// attachment.Root is one.
type LinkFiles interface {
	Stat(name string) (fs.FileInfo, error)
	ReadFile(name string) ([]byte, error)
}

type markdownLink struct {
	full     string
	filename string
	hash     string
}

// LinkResolver resolves one link target at a time, for a caller walking a
// parsed document rather than scanning its text.
type LinkResolver struct {
	API  *confluence.API
	Base string

	// Extract reads a linked document's metadata, so that it is titled and
	// placed as publishing it would. Its Space is where a link to a document
	// that names no space looks; Filename is the linked file's own.
	Extract metadata.ExtractOptions

	// ReadMeta, when set, reads a linked document's metadata in place of
	// metadata.ExtractMeta, and is given Extract with Filename set. It is for a
	// caller whose documents take their title or parents from more than their
	// own headers -- from where they sit, under --parents-from-path -- so that a
	// link names the page the linked document is published as.
	ReadMeta func(markdown []byte, opts metadata.ExtractOptions) (*metadata.Meta, []byte, error)

	// SearchDirs are tried after Base, in order, and exist for links written
	// somewhere other than beside the document. A link inside an included
	// fragment is written from where the fragment lives, so the fragment's
	// directory is among them; so is the source tree a staged document was
	// copied from. Base is always tried first, so a document's own links keep
	// their meaning.
	SearchDirs []string

	// CheckOnlyDirs are tried after SearchDirs, for the internal check alone.
	// A file found only there is enough for the link to pass the check, but
	// the link is left as written: what page that file publishes as is not
	// known from it -- a staging build may give it the headers it lacks, or a
	// title other than one derived from its name -- so it is not rewritten to
	// a page guessed from it.
	CheckOnlyDirs []string

	// Offline says there is no Confluence to ask. A relative link to another
	// document is checked against the files alone and left as written, and an
	// ac: link, which only Confluence can answer, fails the confluence check.
	Offline bool

	// Checker decides how much is verified. Nil checks nothing.
	Checker *LinkChecker

	// SourceFile is the document being resolved for, so that a link waiting on
	// a page this run has yet to create can name the file to publish again.
	SourceFile string

	// Deferrals collects those waits. Nil says nobody is going to publish
	// anything a second time -- a dry run, or the second pass itself -- so a
	// link to a page that is not there is reported rather than waited on.
	Deferrals *Deferrals

	// Warnings collects a link that does not resolve and that nothing is
	// going to publish, when that is a warning rather than a failure of the
	// check; nil only logs it.
	Warnings *report.Warnings

	// Files is where a linked document is looked for and read, by the path
	// joined from Base or a SearchDirs entry; nil is the local disk. A caller
	// whose documents are not all files on disk -- a run handed some from
	// memory -- answers for them here.
	Files LinkFiles

	// Publishes says whether a file is one the run publishes, which is a
	// document whatever its name: a link to it is read for its title as any
	// document's is, so a .rst published with --files is a page. Nil knows
	// of none, and a file that is not Markdown is a page only if it says so.
	Publishes func(file string) bool

	// broken collects the links that failed a check, rather than the first one
	// stopping the file. Reporting one at a time would mean fixing a link,
	// running again, and finding the next -- which for a page with six of them
	// is six runs to learn what one could have said.
	//
	// No lock: a resolver belongs to one file, and a file is walked by one
	// goroutine.
	broken []string
}

// Broken returns what failed a check, in the order the links appear.
func (r *LinkResolver) Broken() []string {
	if r == nil {
		return nil
	}

	return r.broken
}

// note records a failed check and keeps going.
func (r *LinkResolver) note(format string, args ...any) {
	r.broken = append(r.broken, fmt.Sprintf(format, args...))
}

// NewLinkResolver builds a resolver for the document at base, reading linked
// documents with extract.
//
// With no extract.Space, a link with no space of its own is resolved in the
// document's own space, which is what a relative link between two files in
// one repository means.
func NewLinkResolver(
	api *confluence.API,
	meta *metadata.Meta,
	base string,
	extract metadata.ExtractOptions,
	checker *LinkChecker,
	searchDirs []string,
) *LinkResolver {
	if extract.Space == "" && meta != nil {
		extract.Space = meta.Space
	}

	return &LinkResolver{
		API:        api,
		Base:       base,
		Extract:    extract,
		Checker:    checker,
		SearchDirs: searchDirs,
	}
}

// Resolve reports what a link target should become, or "" to leave it alone.
//
// The target arrives as the document wrote it -- a path with an optional
// #fragment -- which is the same shape the old scanner extracted by hand.
// The text is the words between the brackets, which an ac: link with nothing
// after the colon uses as the page title -- the [Some Page](ac:) form. It is
// wanted for that alone; nothing else looks at it.
func (r *LinkResolver) Resolve(ctx context.Context, target, text string) (string, error) {
	if r == nil || r.API == nil || target == "" {
		return "", nil
	}

	// A link somewhere else entirely. It is left as written either way; asked
	// whether it answers only when external links are being checked.
	if strings.Contains(target, "://") {
		if err := r.Checker.CheckExternal(ctx, target); err != nil {
			// The run was stopped, which is not something wrong with the
			// link: the file stops here, as at its next request.
			if ctx.Err() != nil {
				return "", err
			}

			r.note("%s: %s", target, err)
		}

		return "", nil
	}

	// A link to a Confluence page by title rather than by path. The renderer
	// turns it into an ac:link; all that can be checked is that there is a page
	// of that name to arrive at.
	if strings.HasPrefix(target, confluenceLinkPrefix) {
		return "", r.checkConfluenceLink(target, text)
	}

	// Neither of these names a file in this repository, and a rooted path is
	// either site-absolute or one an attachment already claimed.
	if strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") ||
		strings.HasPrefix(target, "/") {
		return "", nil
	}

	filename, hash, _ := strings.Cut(target, "#")

	// Offline, the file is still found and read, which is the whole of the
	// internal check; only the page lookup is skipped.
	api := r.API
	if r.Offline {
		api = nil
	}

	resolved, why, err := resolveLink(
		ctx,
		api, append([]string{r.Base}, r.SearchDirs...),
		markdownLink{full: target, filename: filename, hash: hash},
		r.Extract,
		r.ReadMeta,
		r.Files,
		r.Publishes,
	)
	if err != nil {
		return "", fmt.Errorf("resolve link %q: %w", target, err)
	}

	if why != nil && why.noFile && len(r.CheckOnlyDirs) > 0 {
		if found, absent := findLinkTarget(ctx, attachment.Root{}, r.CheckOnlyDirs, filename); absent == nil {
			// Passes the check, and is still a relative path no page can
			// follow, so it is said in the report rather than only logged.
			r.Warnings.Add(report.WarningSourceOnlyLink,
				"link %q names %s, which only the source tree holds: it is left as written, and leads nowhere in Confluence",
				target, found)

			return "", nil
		}
	}

	if why != nil {
		switch {
		case !why.transient:
			if r.checking() {
				r.note("link %q does not resolve: %s", target, why.reason)
			}

		case r.Deferrals != nil:
			// The page is not there yet, and this run is about to create it.
			// Saying so now would be complaining about something that has not
			// finished happening.
			logctx.From(ctx).Debug().Msgf("link %q waits for %s", target, why.reason)
			r.Deferrals.Note(r.SourceFile)

		case r.checking():
			// Nothing more is going to publish it.
			r.Warnings.Add(report.WarningUnresolvedLink, "link %q does not resolve: %s", target, why.reason)
		}
	}

	return resolved, nil
}

func (r *LinkResolver) checking() bool {
	return r.Checker != nil && r.Checker.Checks.Internal
}

// confluenceLinkPrefix introduces a link to a page by title.
const confluenceLinkPrefix = "ac:"

// checkConfluenceLink reports whether an ac: link has a page to arrive at.
//
// The title is read the same way the renderer reads it, since a disagreement
// between the two would mean checking one link and publishing another: what
// follows the colon, or the link text when nothing does -- less any #anchor
// after it, which names a section of the page rather than part of its title.
func (r *LinkResolver) checkConfluenceLink(target, text string) error {
	if r.Checker == nil || !r.Checker.Checks.Confluence {
		return nil
	}

	title, _ := syntax.SplitPageAnchor(strings.TrimPrefix(target, confluenceLinkPrefix))
	title = strings.TrimSpace(title)
	if title == "" {
		title = strings.TrimSpace(text)
	}

	if title == "" {
		r.note("link %q does not resolve: it names no page", target)

		return nil
	}

	if r.Offline {
		r.note("link %q cannot be checked: there is no Confluence to look page %q up in", target, title)

		return nil
	}

	// Noted rather than looked up: the page may not have been published yet,
	// and whether it ever is can only be known once the run is over.
	//
	// Reported against the document rather than r.Base, which is the directory
	// the document sits in: with several documents in one directory the message
	// named a folder and left the reader to find which file it meant.
	source := r.SourceFile
	if source == "" {
		source = r.Base
	}

	r.Checker.NotePage(r.Extract.Space, title, source)

	return nil
}

// unresolved says why a link produced no Confluence link.
//
// Transient marks the one cause that is not the document's fault: the page it
// points at has not been published yet. That is the ordinary state of a first
// run over a repository whose files link to each other, so --check-links
// reports it and carries on rather than failing a build that would succeed on
// the second attempt.
type unresolved struct {
	reason    string
	transient bool

	// noFile marks a link that names no file in any directory looked in, the
	// one cause a file elsewhere -- in LinkResolver.CheckOnlyDirs -- answers.
	noFile bool
}

// resolveLink reports the Confluence link a target should become.
//
// The second return value says why the answer was empty, in the words a person
// would want to read. Nothing acts on it unless --check-links is on; the rest of
// the time an unresolvable link is left as written, which is what mark has
// always done.
func resolveLink(
	ctx context.Context,
	api *confluence.API,
	bases []string,
	link markdownLink,
	opts metadata.ExtractOptions,
	readMeta func([]byte, metadata.ExtractOptions) (*metadata.Meta, []byte, error),
	files LinkFiles,
	publishes func(file string) bool,
) (string, *unresolved, error) {
	var result string

	if files == nil {
		files = attachment.Root{}
	}

	if readMeta == nil {
		readMeta = metadata.ExtractMeta
	}

	if len(link.filename) > 0 {
		found, why := findLinkTarget(ctx, files, bases, link.filename)
		if why != nil {
			return "", why, nil
		}

		// A script or data file is no document whatever its content sniffs as,
		// and reading its headers would title it and look it up as a page --
		// unless the run publishes it, or it declares a title and has a space.
		if filepath.Ext(found) != "" && !syntax.IsMarkdownFile(found) &&
			(publishes == nil || !publishes(found)) {
			// One that cannot be read is no document mark publishes either,
			// and is not worth stopping the run for.
			published, err := declaresPage(files, found, opts)
			if err != nil {
				logctx.From(ctx).Debug().Err(err).Msgf("Ignoring link to file %q: it cannot be read", found)

				return "", nil, nil
			}

			if !published {
				logctx.From(ctx).Debug().Msgf("Ignoring link to file %q: not a Markdown file", found)

				return "", nil, nil
			}
		}

		linkContents, err := files.ReadFile(found)
		if err != nil {
			return "", nil, fmt.Errorf("read file %s: %w", found, err)
		}

		contentType := http.DetectContentType(linkContents)
		// Check if the MIME type starts with "text/"
		if !strings.HasPrefix(contentType, "text/") {
			logctx.From(ctx).Debug().Msgf("Ignoring link to file %q: detected content type %v", found, contentType)
			return "", &unresolved{reason: fmt.Sprintf("it is not a text file (%s)", contentType)}, nil
		}

		// Read the way the document is read when it is published, BOM
		// and all: its headers are what the link is rewritten from.
		linkContents = mdsource.Normalize(linkContents)

		// The headers say whether the file is a document mark publishes,
		// and as which page.
		opts.Filename = found
		opts.Context = ctx
		linkMeta, linkBody, err := readMeta(linkContents, opts)
		if err != nil {
			logctx.From(ctx).Error().
				Err(err).
				Msgf(
					"unable to extract metadata from %q; ignoring the relative link",
					found,
				)

			return "", &unresolved{reason: "its metadata could not be read"}, nil
		}

		if linkMeta == nil {
			return "", &unresolved{reason: "it has no mark metadata, so it is never published"}, nil
		}

		logctx.From(ctx).Trace().
			Msgf(
				"extracted metadata: space=%s title=%s",
				linkMeta.Space,
				linkMeta.Title,
			)

		// A file with no headers still gets metadata when the run knows a space,
		// so absence shows up as an empty title rather than a nil. Either way
		// the file is never published and the link can never lead anywhere.
		if linkMeta.Title == "" {
			return "", &unresolved{reason: "it has no title, so it is never published"}, nil
		}

		// No Confluence to ask: the file is a document that publishes, which
		// is all the check needs, and the link is left as written.
		if api == nil {
			return "", nil, nil
		}

		result, err = getConfluenceLink(ctx, api, linkMeta.Space, linkMeta.Title)
		if err != nil {
			return "", nil, fmt.Errorf("find confluence page (file=%s, space=%s, title=%s): %w", found, linkMeta.Space, linkMeta.Title, err)
		}

		if result == "" {
			return "", &unresolved{
				reason: fmt.Sprintf(
					"%q is not in space %q yet", linkMeta.Title, linkMeta.Space,
				),
				transient: true,
			}, nil
		}

		// A link naming a section of the other document is written as an
		// anchor rather than as a URL. A fragment on a Confluence URL names
		// nothing: Confluence puts a heading's anchor in the Anchor macro, not
		// in the address, so ".../x/abc123#Setup" scrolls nowhere however the
		// fragment is spelled. ac:link with ri:page and ac:anchor is how the
		// storage format says "that section of that page".
		//
		// Written only once the page has been found, so that a link to a
		// document that is not published yet is still reported and still
		// deferred -- the anchor changes what the link becomes, not whether it
		// resolves.
		//
		// Only within one space: an ri:page with no ri:space-key means this
		// space, while the URL carries its own space in it.
		if link.hash != "" && strings.EqualFold(linkMeta.Space, opts.Space) {
			if anchor := headingAnchor(linkBody, link.hash); anchor != "" {
				return "ac:" + linkMeta.Title + "#" + anchor, nil, nil
			}
		}
	}

	if len(link.hash) > 0 {
		result = result + "#" + link.hash
	}

	return result, nil, nil
}

// findLinkTarget looks for the file a link names, in each base in turn.
//
// The first base is the document's own directory and wins where both would do,
// so adding places to look cannot change what an unambiguous link already meant.
//
// Each base is tried with the name as written and then percent-decoded, as a
// browser would read the URL a destination is: "my%20page.md" is how VS Code and
// GitHub spell "my page.md". As written comes first so that a file whose name
// really contains a "%" still resolves to itself.
func findLinkTarget(ctx context.Context, files LinkFiles, bases []string, name string) (string, *unresolved) {
	var directory bool

	names := []string{name}
	if decoded, err := url.PathUnescape(name); err == nil && decoded != name {
		names = append(names, decoded)
	}

	for _, base := range bases {
		for _, n := range names {
			candidate := filepath.Join(base, n)

			logctx.From(ctx).Trace().Msgf("filepath: %s", candidate)
			stat, err := files.Stat(candidate)
			if err != nil {
				// Not a file on disk here, or unreadable. Swallowing err is
				// deliberate: the next candidate may have it, and if none does
				// the link is left as written rather than failing the run.
				continue //nolint:nilerr
			}

			if stat.IsDir() {
				directory = true
				continue
			}

			return candidate, nil
		}
	}

	if directory {
		return "", &unresolved{reason: "it is a directory, not a document", noFile: true}
	}

	return "", &unresolved{reason: "there is no such file", noFile: true}
}

// getConfluenceLink builds a stable Confluence tiny link for the given page or blog post.
// Tiny links use the format {baseURL}/x/{encodedPageID} and are immune to
// Cloud-specific URL variations like /ex/confluence/<cloudId>/wiki/...
func getConfluenceLink(
	ctx context.Context,
	api *confluence.API,
	space, title string,
) (string, error) {
	// Try to find as a page first
	page, err := api.FindPage(ctx, space, title, confluence.ContentPage)
	if err != nil {
		return "", fmt.Errorf("api: find page %q in space %q: %w", title, space, err)
	}

	// If not found as a page, try to find as a blog post
	if page == nil {
		page, err = api.FindPage(ctx, space, title, confluence.ContentBlogPost)
		if err != nil {
			return "", fmt.Errorf("api: find blogpost %q in space %q: %w", title, space, err)
		}
	}

	if page == nil {
		return "", nil
	}

	// Prefer the base URL from the API response (_links.base) as it contains
	// the canonical user-facing wiki URL (e.g., https://tenant.atlassian.net/wiki).
	// Fall back to api.BaseURL() if _links.base is not available.
	baseURL := page.Links.Base
	if baseURL == "" {
		baseURL = api.BaseURL()
	}

	tiny, err := confluence.GenerateTinyLink(baseURL, page.ID)
	if err != nil {
		return "", fmt.Errorf("generate tiny link for page %s: %w", page.ID, err)
	}

	return tiny, nil
}

// Deferrals remembers which documents linked to pages that did not exist yet.
//
// mark resolves a link by finding the page it points at, so a document linking
// to another that the same run is about to create has nothing to find. Rather
// than leave the link dead until somebody runs mark again -- which is what the
// documentation used to advise -- the documents that waited are published a
// second time once everything exists.
type Deferrals struct {
	mu    sync.Mutex
	files map[string]bool
}

// NewDeferrals returns an empty collector.
func NewDeferrals() *Deferrals {
	return &Deferrals{files: map[string]bool{}}
}

// Note records that a document has a link waiting on a page not yet published.
func (d *Deferrals) Note(file string) {
	if d == nil || file == "" {
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	d.files[file] = true
}

// Files returns the documents to publish again, in a stable order.
func (d *Deferrals) Files() []string {
	if d == nil {
		return nil
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	files := make([]string, 0, len(d.files))
	for file := range d.files {
		files = append(files, file)
	}
	sort.Strings(files)

	return files
}

// headSize bounds what is read to decide whether a file declares a page: its
// headers or front matter come first, and a file that is not a document should
// cost no more than this however large it is.
const headSize = 64 << 10

// headReader is a LinkFiles that can read the start of a file without the rest.
type headReader interface {
	ReadHead(name string, n int) ([]byte, error)
}

// declaresPage reports whether a file that is not Markdown is published as a
// page: it sets its own Title, and has a space, its own or the run's.
//
// A title taken from the filename or the heading does not count, or every
// script would be a page. Only the start of the file is read, and a file that
// does not sniff as text is not one. Only the resolver asks this, and only of a
// file the run does not publish: one the run publishes is a page whatever its
// headers say.
func declaresPage(files LinkFiles, found string, opts metadata.ExtractOptions) (bool, error) {
	var (
		head []byte
		err  error
	)

	if hr, ok := files.(headReader); ok {
		head, err = hr.ReadHead(found, headSize)
	} else {
		head, err = files.ReadFile(found)
		if err == nil && len(head) > headSize {
			head = head[:headSize]
		}
	}

	if err != nil {
		return false, fmt.Errorf("read file %s: %w", found, err)
	}

	if !strings.HasPrefix(http.DetectContentType(head), "text/") {
		return false, nil
	}

	own := metadata.ExtractOptions{
		Filename:    found,
		Space:       opts.Space,
		FrontMatter: opts.FrontMatter,
	}

	meta, _, err := metadata.ExtractMeta(mdsource.Normalize(head), own)
	if err != nil || meta == nil {
		return false, nil //nolint:nilerr // a file whose headers do not read declares no page
	}

	return meta.Space != "" && meta.Title != "", nil
}
