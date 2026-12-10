package attachment

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kovetskiy/mark/v17/internal/fspath"
	"github.com/kovetskiy/mark/v17/internal/logctx"

	"github.com/bmatcuk/doublestar/v4"
)

// FlattenFilename returns the name an attachment called name is uploaded and
// referred to by. An attachment has no directory, so a "/" -- in a path, or in a
// diagram's title -- becomes "_".
func FlattenFilename(name string) string {
	return strings.ReplaceAll(name, "/", "_")
}

// UploadName returns the name the file a document refers to as reference is
// uploaded under. The ac:image and ac:link templates name it the same way,
// through this function, so what a page names is always what was uploaded.
func UploadName(reference string) string {
	return FlattenFilename(cleanReference(reference))
}

// cleanReference returns the one spelling of a file reference: "./x", "a//x"
// and "a/../x" are the file "x" names, and have to be one attachment with one
// name. A reference that cleans down to no name at all, "." or "/", is kept as
// written.
func cleanReference(reference string) string {
	// On Windows a backslash separates, as filepath.Join opening the file does.
	cleaned := path.Clean(filepath.ToSlash(reference))
	if cleaned == "." || cleaned == "/" {
		return reference
	}

	return cleaned
}

type Attachment struct {
	ID        string
	Name      string
	Filename  string
	FileBytes []byte
	Checksum  string
	Link      string
	Width     string
	Height    string
	Replace   string

	// Matched marks an attachment that a pattern found rather than a document
	// naming it outright. Somebody who wrote "images/*.png" asked for the set,
	// so being able to say which of them the page never referred to is not
	// worth a warning per file on every run.
	Matched bool
}

type Attacher interface {
	Attach(Attachment)
}

// Filenames holds the attachment each upload name went to first.
type Filenames map[string]Attachment

// Claim gives attachment its Filename unless another holds it already, and
// reports whether one did. A different file holding it is an error: one upload
// would serve both.
func (f Filenames) Claim(attachment Attachment) (bool, error) {
	held, taken := f[attachment.Filename]
	if !taken {
		f[attachment.Filename] = attachment

		return false, nil
	}

	if !same(held, attachment) {
		return false, fmt.Errorf(
			"attachments %q and %q would both be uploaded as %q but differ",
			held.Name, attachment.Name, attachment.Filename,
		)
	}

	return true, nil
}

// same reports whether a and b are one file. A checksum a renderer set is
// taken over the diagram's source, not its bytes, so it decides where both
// have one.
func same(a, b Attachment) bool {
	if a.Checksum != "" && b.Checksum != "" {
		return a.Checksum == b.Checksum
	}

	return bytes.Equal(a.FileBytes, b.FileBytes)
}

func ResolveLocalAttachments(opener Opener, base string, replacements []string) ([]Attachment, error) {
	attachments, err := prepareAttachments(opener, base, replacements)
	if err != nil {
		return nil, err
	}

	for i := range attachments {
		if err := setChecksum(&attachments[i]); err != nil {
			return nil, err
		}
	}

	return attachments, nil
}

// ResolveLocalAttachment resolves one path exactly as it was written.
//
// Nothing in it is read as a pattern, which is what separates this from
// ResolveLocalAttachments: a declared attachment may name several files on
// purpose, while a link points at one. "report[2024].pdf" is an ordinary
// filename, and globbing it would publish whichever of report2.pdf,
// report0.pdf or report4.pdf happens to sit beside it -- a different file from
// the one the link names, under a link that reads as if it were right.
func ResolveLocalAttachment(opener Opener, base, name string) (Attachment, error) {
	attachment, err := prepareAttachment(opener, base, name)
	if err != nil {
		return Attachment{}, err
	}

	if err := setChecksum(&attachment); err != nil {
		return Attachment{}, err
	}

	return attachment, nil
}

// setChecksum records what the file hashes to, which is how a later run
// recognises an attachment it does not need to upload again.
func setChecksum(attachment *Attachment) error {
	checksum, err := GetChecksum(bytes.NewReader(attachment.FileBytes))
	if err != nil {
		return fmt.Errorf("unable to get checksum for attachment %q: %w", attachment.Name, err)
	}

	attachment.Checksum = checksum

	return nil
}

// prepareAttachements creates an array of attachement objects based on an array of filepaths
func prepareAttachments(opener Opener, base string, replacements []string) ([]Attachment, error) {
	attachments := []Attachment{}

	for _, name := range replacements {
		matches, matched, err := expand(opener, base, name)
		if err != nil {
			return nil, err
		}

		for _, match := range matches {
			attachment, err := prepareAttachment(opener, base, match)
			if err != nil {
				return nil, err
			}

			attachment.Matched = matched
			attachments = append(attachments, attachment)
		}
	}

	return attachments, nil
}

// expand turns what a document declared into the files it names, and reports
// whether a pattern did the naming.
//
// A name with nothing to match on is left exactly as it was, so that every
// document that worked before this still works and still fails in the same
// words when the file is not there. That matters beyond compatibility: a file
// really called "report[2024].pdf" is an ordinary name, and reading it as a
// pattern would turn a document that publishes into one that does not.
//
// Which is also why a pattern matching nothing falls back to the literal name.
// The two cases cannot be told apart from the outside -- a bracket is a
// character and a syntax at once -- so the answer that keeps working is the
// right one, and the file that is genuinely missing is reported by the open
// that follows, naming the path the author wrote.
func expand(opener Opener, base, name string) (matches []string, matched bool, err error) {
	if !hasPattern(name) {
		return []string{name}, false, nil
	}

	root := rootOf(opener)

	found, err := root.glob(base, name)
	if err != nil {
		return nil, false, fmt.Errorf("unable to expand attachment pattern %q: %w", name, err)
	}

	if len(found) == 0 {
		return []string{name}, false, nil
	}

	// Named the way the document would name them, since that is what a link in
	// it says and what the upload is keyed by.
	matches = make([]string, 0, len(found))

	for _, path := range found {
		relative, err := filepath.Rel(base, path)
		if err != nil {
			// Outside the base, which prepareAttachment refuses by itself. Kept
			// as it is so that it is refused by name rather than dropped here.
			relative = path
		}

		matches = append(matches, filepath.ToSlash(relative))
	}

	// The order the files are uploaded in should not depend on how the
	// directory happens to be laid out.
	slices.Sort(matches)

	return matches, true, nil
}

// glob matches a pattern a document declared against the files under base.
//
// Only the pattern is glob syntax: base is the document's directory, and a
// directory called "docs[1]" or "a{b" is a name. It is not escaped into the
// pattern, because on Windows the backslash is a separator and cannot escape
// anything; the pattern is matched in a filesystem rooted at base instead,
// after its literal leading directories, "../" included, have moved that root.
func glob(base, pattern string) ([]string, error) {
	prefix, rest := splitPattern(pattern)
	root := filepath.Join(base, filepath.FromSlash(prefix))

	return globIn(os.DirFS(root), root, rest)
}

// splitPattern is pattern's literal leading directories, and the rest.
func splitPattern(pattern string) (prefix, rest string) {
	return doublestar.SplitPattern(path.Clean(filepath.ToSlash(pattern)))
}

// globIn matches rest in fsys, which is rooted at root, naming each match
// from there.
func globIn(fsys fs.FS, root, rest string) ([]string, error) {
	found, err := doublestar.Glob(fsys, rest)
	if err != nil {
		return nil, err
	}

	for i, match := range found {
		found[i] = filepath.Join(root, filepath.FromSlash(match))
	}

	return found, nil
}

// hasPattern reports whether a declared name is a pattern rather than a path.
func hasPattern(name string) bool {
	return strings.ContainsAny(name, "*?[{")
}

// ErrOutsideProject reports an attachment that resolves outside the directories
// mark is publishing from.
//
// Named for the boundary rather than for attachments: an include is held to it
// too, and a file a document may not read is a file a document may not read.
var ErrOutsideProject = errors.New("outside the project")

// CheckReadable reports whether a file a document points at may be read for it,
// by the boundary an attachment is held to: the document's own directory or the
// one mark is running in, with both sides resolved through their symlinks.
//
// Exported for the diagram renderers, which reach files the same way a document
// does -- a d2 diagram naming an icon beside itself -- and should not each grow
// their own idea of how far out of a repository a name may reach.
//
// An absolute reference is judged as itself rather than joined to the base,
// because that is how whatever reads it will read it. Joining one instead
// buries it under the directory it was supposed to be compared against --
// "/etc/id_rsa" becomes "<base>/etc/id_rsa", which is inside the project and
// does not exist, so the check passes and the read still happens somewhere
// else entirely.
//
// Root.CheckReadable is the same check held to the Root's Boundary.
func CheckReadable(base, reference string) error {
	return Boundary("").checkReadable(base, reference, "")
}

// checkReadable is CheckReadable held to b.
func (b Boundary) checkReadable(base, reference, setting string) error {
	return b.checkPath(base, fspath.Reference(base, reference), reference, setting)
}

// checkAttachmentPath refuses an attachment that resolves outside b: by
// default, both the document's own directory and the directory mark is
// running in.
//
// A document says which files to upload, and a document is content: on a
// repository that takes pull requests, a contributor could point an image at
// "../../../../home/runner/.aws/credentials" and have its contents published as
// a page attachment, under a flattened filename that looks like anything else.
//
// Upward paths themselves are ordinary -- "../images/logo.png" is how a docs
// directory refers to shared assets, and README documents it -- so the boundary
// is not the document's directory. It is that directory or the one mark was run
// in, which for a run at the root of a repository is the repository, unless a
// Boundary draws it elsewhere.
//
// Both sides are resolved before the comparison, since a link committed to the
// repository is as good as a path for reaching outside it -- and since the
// roots have to be resolved too, or a repository reached through a symlinked
// path would put every file in it outside itself.
func (b Boundary) checkAttachmentPath(base, name, setting string) error {
	return b.checkPath(base, filepath.Join(base, name), name, setting)
}

// checkPath holds a resolved path to b, drawn around a document in base.
// named is what the document actually wrote, which is what the reader has to
// go and look at.
//
// The default boundary holds under every b, which only narrows it: a
// document's author chooses what it names, and a root above the working
// directory must not let it name more.
func (b Boundary) checkPath(base, resolved, named, setting string) error {
	// Reported as the resolved absolute path: "docs/../../id_rsa" cleans down
	// to "../id_rsa", which says less about where the file actually is than the
	// reader needs in order to judge it.
	path := fspath.ResolveAbsolute(resolved)
	if _, _, ok := fspath.WithinAny(b.dirs(base), path); ok {
		return nil
	}

	return b.refuse(base, resolved, named, path, setting)
}

// refuse is checkPath's refusal of named, which resolves to path, in the
// words of the rule it broke: the default boundary, or b.
func (b Boundary) refuse(base, resolved, named, path, setting string) error {
	roots := []string{base}
	if cwd, err := os.Getwd(); err == nil {
		roots = append(roots, cwd)
	}

	if _, ok := within(roots, resolved); !ok || b == "" {
		return b.outsideDefault(base, named, path, setting)
	}

	dir := base
	if b != BoundaryDocument {
		dir = string(b)
	}

	return b.outside(fspath.ResolveAbsolute(dir), named, path, setting)
}

// dirs are the directories on disk a file a document in base names may be
// in under b, resolved as checkPath resolves the file: base under
// BoundaryDocument; by default base and the working directory; and under a
// boundary naming a directory, of each of those the deeper of it and that
// directory where one is inside the other, since a file has to be inside
// both. One inside another is left out, so at most one holds a file.
//
// One directory alone has no working directory beside it to catch a relative
// base resolved apart from an absolute name, so base is made absolute before
// it is resolved, as the file is.
func (b Boundary) dirs(base string) []string {
	dir := fspath.ResolveAbsolute(base)
	if b == BoundaryDocument {
		return []string{dir}
	}

	dirs := []string{dir}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs, fspath.ResolveDeepest(cwd))
	}

	if b.NamesDirectory() {
		named := fspath.ResolveAbsolute(string(b))

		var narrowed []string

		for _, d := range dirs {
			if deeper, ok := deeperOf(named, d); ok {
				narrowed = append(narrowed, deeper)
			}
		}

		dirs = narrowed
	}

	return outermost(dirs)
}

// deeperOf is whichever of a and b is inside the other, and false when
// neither is.
func deeperOf(a, b string) (string, bool) {
	if _, ok := fspath.WithinSame(a, b); ok {
		return b, true
	}

	if _, ok := fspath.WithinSame(b, a); ok {
		return a, true
	}

	return "", false
}

// outermost is dirs without any that is inside another of them, the first of
// two that are the same directory kept.
func outermost(dirs []string) []string {
	var kept []string

	for i, d := range dirs {
		inside := false

		for j, other := range dirs {
			if j == i {
				continue
			}

			if _, ok := fspath.Within(other, d); ok {
				_, same := fspath.Within(d, other)
				inside = !same || j < i
			}

			if inside {
				break
			}
		}

		if !inside {
			kept = append(kept, d)
		}
	}

	return kept
}

// openWithin opens path through an os.Root at whichever of dirs holds it,
// resolved as checkPath resolves it, so that a symbolic link swapped in after
// the check is refused rather than followed out of that directory: a link
// inside it is followed as an open follows it, and one leading out is
// ErrOutsideProject.
func openWithin(dirs []string, path string) (*os.File, error) {
	return openResolved(dirs, path, fspath.ResolveAbsolute(path))
}

// openResolved is openWithin for path already resolved, which a link swapped
// in since may have made out of date.
func openResolved(dirs []string, path, resolved string) (*os.File, error) {
	i, rel, ok := fspath.WithinAny(dirs, resolved)
	if !ok {
		where := "no directory it may be read from"
		if len(dirs) > 0 {
			where = strings.Join(dirs, " and ")
		}

		return nil, fmt.Errorf("%w: %q resolves to %s, which is outside %s", ErrOutsideProject, path, resolved, where)
	}

	root, err := os.OpenRoot(dirs[i])
	if errors.Is(err, fs.ErrPermission) {
		return openSearchable(dirs[i], path, resolved)
	}

	if err != nil {
		return nil, err
	}
	defer root.Close()

	// os.OpenRoot follows a link in its own name, so a link swapped in for
	// the directory itself would carry the root, and every read, out of it.
	if !sameDirectory(root, dirs[i]) {
		return nil, fmt.Errorf("%w: %s, which holds %q, now leads elsewhere", ErrOutsideProject, dirs[i], path)
	}

	file, err := root.Open(rel)
	if errors.Is(err, fs.ErrPermission) {
		return openSearchable(dirs[i], path, resolved)
	}

	// Named as the caller named it: os.Root names the path from its root.
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		pathErr.Op, pathErr.Path = "open", path
	}

	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// Resolved again: a link swapped in since leads elsewhere now.
		if _, ok := fspath.WithinSame(dirs[i], fspath.ResolveDeepest(resolved)); !ok {
			return nil, fmt.Errorf("%w: %q now leads outside %s: %w", ErrOutsideProject, path, dirs[i], err)
		}
	}

	return file, err
}

// sameDirectory reports whether root is the directory dir names without
// following a link at its end.
func sameDirectory(root *os.Root, dir string) bool {
	opened, err := root.Stat(".")
	if err != nil {
		return false
	}

	named, err := os.Lstat(dir)

	return err == nil && os.SameFile(opened, named)
}

// openSearchable opens resolved, inside dir, without an os.Root: an os.Root
// walks down through each directory by reading it, so one that may be passed
// through but not read (mode 0711, say) refuses a file a plain open reaches.
// The open is held to dir afterwards instead: the path, resolved again, must
// still be inside dir and name the file that was opened, so a link swapped in
// and out again around the open is refused too.
func openSearchable(dir, path, resolved string) (*os.File, error) {
	file, err := os.Open(resolved)
	if err != nil {
		return nil, err
	}

	// Lstat, so that a link swapped back in at the end of now is not
	// followed to the file that was opened.
	now := fspath.ResolveDeepest(resolved)
	if _, ok := fspath.WithinSame(dir, now); ok {
		opened, openedErr := file.Stat()
		named, namedErr := os.Lstat(now)

		if openedErr == nil && namedErr == nil && os.SameFile(opened, named) {
			return file, nil
		}
	}

	file.Close()

	return nil, fmt.Errorf("%w: %q now leads outside %s", ErrOutsideProject, path, dir)
}

// readWithin is openWithin, read to the end.
func readWithin(dirs []string, path string) ([]byte, error) {
	file, err := openWithin(dirs, path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	return io.ReadAll(file)
}

// outsideDefault is the refusal of named, which resolves to path, as outside
// the default boundary drawn around a document in base. Under an attachment
// root it says so, since a root wider than the default is no reason the file
// is refused.
//
// Both paths are made absolute: run from the document's own directory, base
// is ".", which says nothing about where the boundary lies.
func (b Boundary) outsideDefault(base, named, path, setting string) error {
	if abs, err := filepath.Abs(base); err == nil {
		base = abs
	}

	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}

	where := fmt.Sprintf("both %q and the directory mark is running in", base)
	if b != "" {
		where += fmt.Sprintf(", the default boundary, which %s %q narrows and never widens", settingName(setting), string(b))
	}

	return fmt.Errorf("%w: %q resolves to %s, which is outside %s; publish from a directory that contains it",
		ErrOutsideProject, named, path, where)
}

// outside is the refusal of named, which resolves to path, as outside dir:
// the document's directory, or the directory b names. The setting is named
// as a run's caller knows it, since a relative dir such as "." says nothing
// about which rule refused the file.
func (b Boundary) outside(dir, named, path, setting string) error {
	var where string

	switch b {
	case BoundaryDocument:
		where = fmt.Sprintf("the document's directory %q: %s is %q", dir, settingName(setting), string(b))
	default:
		where = fmt.Sprintf("%q, the directory %s names", dir, settingName(setting))
	}

	return fmt.Errorf("%w: %q resolves to %s, which is outside %s", ErrOutsideProject, named, path, where)
}

// boundarySetting names the Boundary of a run when the Root's caller gives
// it no name of its own.
const boundarySetting = "Rendering.AttachmentRoot"

func settingName(setting string) string {
	if setting == "" {
		return boundarySetting
	}

	return setting
}

// withinDir is within for one directory, dir and path made absolute first, as
// Within makes them: one resolved while relative keeps the working
// directory's own link and reads as outside the other. It returns dir as it
// compared it too.
func withinDir(dir, path string) (resolvedDir, resolved string, ok bool, err error) {
	absDir, err := fspath.Absolute(dir)
	if err != nil {
		return "", "", false, err
	}

	absPath, err := fspath.Absolute(path)
	if err != nil {
		return "", "", false, err
	}

	resolvedDir = fspath.ResolveDeepest(absDir)
	resolved = fspath.ResolveDeepest(absPath)

	return resolvedDir, resolved, withinAny(resolved, []string{resolvedDir}), nil
}

// within reports whether resolved is inside any of roots, both resolved
// through their symlinks, and returns resolved as it compared it.
//
// Each is made absolute before it is resolved, as withinDir does: a relative
// path resolved first is made absolute against the working directory as
// $PWD spells it, which through a link is outside the resolved roots.
func within(roots []string, resolved string) (string, bool) {
	path := fspath.ResolveAbsolute(resolved)

	resolvedRoots := make([]string, 0, len(roots))
	for _, root := range roots {
		resolvedRoots = append(resolvedRoots, fspath.ResolveAbsolute(root))
	}

	return path, withinAny(path, resolvedRoots)
}

// withinAny reports whether a path is inside any of the roots. It compares the
// paths as it is given them; resolving one side but not the other is the bug
// fspath.ResolveDeepest exists to prevent.
//
// By name, and failing that by identity, as fspath.WithinAny compares.
func withinAny(path string, roots []string) bool {
	_, _, ok := fspath.WithinAny(roots, path)
	return ok
}

// rootOf is the Root opener reads from: itself, or the disk, as the zero Root
// is, for any other Opener.
func rootOf(opener Opener) Root {
	switch root := opener.(type) {
	case Root:
		return root
	case *Root:
		if root != nil {
			return *root
		}
	}

	return Root{}
}

// openAttachment opens path, an attachment of a document in base that
// checkAttachment has allowed: for a Root on the local disk through the
// directory of its boundary that holds it, and otherwise as opener opens it.
func openAttachment(opener Opener, root Root, base, path string) (io.ReadCloser, error) {
	switch opener.(type) {
	case Root, *Root:
		if root.fsys == nil {
			file, err := openWithin(root.boundary.dirs(base), path)
			if err != nil {
				return nil, err
			}

			return file, nil
		}
	}

	return opener.Open(path)
}

// prepareAttachement opens the file, reads its content and creates an attachement object
func prepareAttachment(opener Opener, base, name string) (Attachment, error) {
	attachmentPath := filepath.Join(base, name)

	root := rootOf(opener)

	if err := root.checkAttachment(base, name); err != nil {
		return Attachment{}, err
	}

	file, err := openAttachment(opener, root, base, attachmentPath)
	if err != nil {
		return Attachment{}, fmt.Errorf("unable to open file %q: %w", attachmentPath, err)
	}
	defer func() {
		_ = file.Close()
	}()

	fileBytes, err := io.ReadAll(file)
	if err != nil {
		return Attachment{}, fmt.Errorf("unable to read file %q: %w", attachmentPath, err)
	}

	cleaned := cleanReference(name)
	attachment := Attachment{
		Name:      cleaned,
		Filename:  UploadName(name),
		FileBytes: fileBytes,
		Replace:   cleaned,
	}

	// Try to detect image dimensions if it's an image attachment
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif":
		if config, _, err := image.DecodeConfig(bytes.NewReader(fileBytes)); err == nil {
			attachment.Width = strconv.Itoa(config.Width)
			attachment.Height = strconv.Itoa(config.Height)
		}
	}

	return attachment, nil
}

// Resolver maps the path a document wrote onto the attachment uploaded for it.
type Resolver struct {
	links map[string]string
	used  map[string]bool
}

// NewResolver builds a resolver for the given attachments.
//
// Every way of writing a path maps to the same upload -- "./f.txt" is "f.txt"
// -- so names are looked up cleaned.
func NewResolver(attachments []Attachment) *Resolver {
	links := make(map[string]string, len(attachments))
	for _, attachment := range attachments {
		links[cleanReference(attachment.Replace)] = parseAttachmentLink(attachment.Link)
	}

	return &Resolver{links: links, used: map[string]bool{}}
}

// Resolve reports the URL for a link or image destination, or "" to leave it
// as the document wrote it.
func (r *Resolver) Resolve(target string) string {
	return r.ResolveContext(context.Background(), target)
}

// ResolveContext is Resolve logging to the zerolog logger ctx carries; Resolve
// logs to the global one.
func (r *Resolver) ResolveContext(ctx context.Context, target string) string {
	if r == nil {
		return ""
	}

	name := cleanReference(target)
	link, ok := r.links[name]
	if !ok {
		// A destination is a URL, so a file declared as a#b.png is linked as
		// a%23b.png. The spelling as written wins, which keeps a file really
		// called my%20file.png reachable.
		decoded, escaped := DecodeDestination(target)
		if !escaped {
			return ""
		}
		name = cleanReference(decoded)
		if link, ok = r.links[name]; !ok {
			return ""
		}
	}

	r.used[name] = true
	logctx.From(ctx).Debug().Msgf("replacing link: %q -> %q", name, link)

	return link
}

// Unused reports the attachments that were uploaded but never referred to.
//
// This is only known once the whole document has been walked, which is why it
// is reported here rather than as each attachment is resolved.
func (r *Resolver) Unused(attachments []Attachment) []string {
	if r == nil {
		return nil
	}

	var unused []string
	for _, attachment := range attachments {
		// A pattern was asked for the set, not for each file in it: "upload
		// this directory" is a whole intention, and reporting every file the
		// page did not happen to link to would be a warning per file, on every
		// run, for doing what was asked.
		if attachment.Matched {
			continue
		}

		if !r.used[cleanReference(attachment.Replace)] {
			unused = append(unused, attachment.Replace)
		}
	}

	return unused
}

// AttachmentChecksumPrefix leads the comment in which mark keeps an uploaded
// attachment's checksum, so a later run can tell whether the file changed.
const AttachmentChecksumPrefix = `mark:checksum: `

func GetChecksum(reader io.Reader) (string, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, reader); err != nil {
		return "", err
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

// parseAttachmentLink turns an attachment's download link into the URL a page
// links to.
//
// The path stays escaped. Confluence percent-encodes the filename in the
// link, and decoding it turned an attachment called a#b.png into a link to
// a, with b.png as its fragment; a?b.png and a%b.png broke the same way.
func parseAttachmentLink(attachLink string) string {
	uri, err := url.ParseRequestURI(attachLink)
	if err != nil {
		return attachLink
	} else {
		query := uri.Query().Encode()
		if query == "" {
			return uri.EscapedPath()
		}
		return uri.EscapedPath() + "?" + query
	}
}

// DecodeDestination reads a link or image destination as the URL path it is,
// and reports the file it names when that differs from what was written.
//
// A local file called a#b.png has to be written a%23b.png, since a bare "#"
// starts a fragment; "my%20file.png" is the usual spelling of "my file.png".
// Callers try the destination as written first and fall back to this, so a
// file whose name really contains "%20" still resolves to itself.
func DecodeDestination(destination string) (string, bool) {
	if !strings.Contains(destination, "%") {
		return "", false
	}

	decoded, err := url.PathUnescape(destination)
	if err != nil || decoded == destination {
		return "", false
	}

	return decoded, true
}
