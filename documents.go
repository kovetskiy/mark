// Documents a library caller hands over from memory rather than as files.

package mark

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/confluence"
	"github.com/kovetskiy/mark/v17/internal/logctx"
	"github.com/kovetskiy/mark/v17/manifest"
	"github.com/kovetskiy/mark/v17/page"
	"github.com/kovetskiy/mark/v17/report"
)

// Document is a document to publish that is not read from a file: Markdown a
// caller generated, from templates or from another format, handed to Run in
// Config.Documents or to Publisher.PublishDocument.
//
// It is published as a file of that Path holding Content would be, with three
// names kept apart: Path is where it sits among the run's documents, Key is
// what the page manifest remembers it by, and Source is the file a person
// edits to change it.
type Document struct {
	// Path names the document as a file path would: the directory its
	// relative links, images, attachments and includes are resolved from, the
	// name the run's report, warnings and errors give it, and what a link
	// from another of the run's documents names it by. Nothing need exist
	// there.
	//
	// With FS set, Path is a path inside FS, slash-separated and relative to
	// its root, as fs.ValidPath requires. Without it, Path is an OS path.
	// Either way it shares one namespace with the run's files: a link from a
	// file to Path, or from a document to one of the run's files, resolves as
	// it would on disk. Any other file a link names is looked for in FS, or
	// on disk without one. Two documents, or a document and a file, may not
	// share a Path.
	Path string

	// Key is what the page manifest keys the document by under
	// Tracking.TrackPages, normalised as manifest.Key normalises a file's
	// path. It is what finds the document's page again on the next run, so
	// it has to stay the same from run to run: a temporary directory in it
	// gives every run new keys and a page the manifest never matches. Empty
	// is Path. A key starting with "documents:" is refused: that is how
	// manifest.DocumentDirectoryKey spells a directory's.
	Key string

	// Source names the file the document was made from, such as a template,
	// for the report, as ReportConfig.SourcePath does for a file; it is
	// asked about Path only when this is empty.
	Source string

	// Content is the Markdown, headers included.
	Content []byte

	// FS is where the files Content names relative to Path are read from:
	// images, attachments, linked files, and includes and macro templates
	// beside it. A name climbing above its root is refused, except includes
	// under RenderingConfig.IncludePath, which stay on disk, as do the files
	// the links inside such a fragment name, held to the include path. Nil is
	// the local disk, around Path, under the rules a file is held to.
	//
	// The root holds through symbolic links whenever the FS reports them as
	// an fs.ReadLinkFS, as os.DirFS and fstest.MapFS do: a link is followed
	// only to a relative target inside it (see attachment.FSRoot). A wrapper
	// that does not pass ReadLinkFS on is held by name alone. The FS of an
	// os.Root, from os.OpenRoot, also keeps out a link swapped in while the
	// run reads.
	//
	// A d2 diagram's imports and local images are read from FS too, under the
	// same rules, and so is the .pages file of a directory only documents in
	// an FS lie in, under ParentsFromPath.
	//
	// RenderingConfig.AttachmentRoot narrows the files the document names:
	// attachment.BoundaryDocument to its directory inside FS. A directory
	// root is on disk and holds nothing in FS, so a Document with FS is
	// refused under one; fs.Sub narrows FS instead.
	FS fs.FS
}

// checkDocumentRoot refuses a Document with an FS under a directory
// AttachmentRoot, which is a directory on disk and so holds nothing in the
// FS: every file the document names would be refused, so it is refused
// before anything is published. The FS's own root is its boundary, which
// fs.Sub narrows.
func (c RenderingConfig) checkDocumentRoot(n namer, doc Document) error {
	if doc.FS == nil || !c.AttachmentRoot.NamesDirectory() {
		return nil
	}

	return n.refuse("Rendering.AttachmentRoot", nil,
		"%q is a directory on disk, which cannot hold the files of Document %s, "+
			"read from an FS: narrow the FS with fs.Sub, or use attachment.BoundaryDocument",
		string(c.AttachmentRoot), doc.Path)
}

// input is one document a run publishes: a file it reads, or a Document it
// was handed. Everything per document is keyed on file, as it is for a file.
type input struct {
	// file is a file's path, or the Document's Path.
	file string
	// key is what the manifest keys the document by.
	key string
	// source is Document.Source.
	source string
	// content is the Document's, when document is set.
	content  []byte
	document bool
	root     attachment.Root
	// fsID tells the Document's FS from another's (see fsIdentity).
	fsID any
}

// fileInput is the file at path.
func fileInput(file string) input {
	return input{file: file, key: file}
}

// documentInput is doc, checked.
func documentInput(doc Document) (input, error) {
	if doc.Path == "" {
		return input{}, errors.New("a Document needs a Path: it is what its links, images and includes are resolved from")
	}

	if doc.FS != nil && !fs.ValidPath(doc.Path) {
		return input{}, fmt.Errorf(
			"Document Path %q is not a path inside its FS: it has to be slash-separated, "+
				"relative and clean, as fs.ValidPath requires",
			doc.Path,
		)
	}

	key := doc.Key
	if key == "" {
		key = doc.Path
	}

	return input{
		file: doc.Path, key: key, source: doc.Source,
		content: doc.Content, document: true, root: attachment.FSRoot(doc.FS), fsID: fsIdentity(doc.FS),
	}, nil
}

// read reads the document as readSource reads a file.
func (in input) read() (source, markdown []byte, lineOf func(int) int, err error) {
	if !in.document {
		return readSource(in.file)
	}

	return prepareSource(in.file, in.content)
}

// runInputs is what a run publishes: its files, then its Documents, indexed
// by name and by manifest key.
type runInputs struct {
	all       []input
	documents []input

	// byPath holds each input by its name made absolute against cwd, which is
	// read once rather than on every lookup.
	cwd    string
	byPath map[string]input
	// byKey names the input each manifest key belongs to.
	byKey map[string]string
}

// indexInputs checks the run's documents and indexes them with its files,
// refusing two that would be one page's or one manifest entry's.
func indexInputs(files []string, documents []Document) (*runInputs, error) {
	cwd, _ := os.Getwd()

	r := &runInputs{
		all:    make([]input, 0, len(files)+len(documents)),
		cwd:    cwd,
		byPath: make(map[string]input, len(files)+len(documents)),
		byKey:  make(map[string]string, len(files)+len(documents)),
	}

	for _, file := range files {
		in := fileInput(file)
		r.all = append(r.all, in)
		r.byPath[r.pathKey(file)] = in
		r.byKey[manifest.Key(file)] = file
	}

	for _, doc := range documents {
		in, err := documentInput(doc)
		if err != nil {
			return nil, err
		}

		path := r.pathKey(in.file)
		if other, taken := r.byPath[path]; taken {
			return nil, fmt.Errorf("Document Path %q names %s, which the run already publishes", in.file, other.file)
		}

		key := manifest.Key(in.key)
		if manifest.IsDocumentDirectoryKey(key) {
			return nil, fmt.Errorf(
				"Document %s has the manifest key %q, which is spelled like the key of a directory of documents: "+
					"give it a Key that does not start with \"documents:\"",
				in.file, key,
			)
		}
		if other, taken := r.byKey[key]; taken {
			return nil, fmt.Errorf(
				"Document %s has the manifest key %q, which %s already has: each needs a key of its own",
				in.file, key, other,
			)
		}

		r.byPath[path], r.byKey[key] = in, in.file
		r.all = append(r.all, in)
		r.documents = append(r.documents, in)
	}

	return r, nil
}

// pathKey is name as byPath keys it: as absPath makes it, without asking the
// operating system for the working directory each time.
func (r *runInputs) pathKey(name string) string {
	if filepath.IsAbs(name) || r.cwd == "" {
		return absPath(name)
	}

	return filepath.Join(r.cwd, name)
}

// named is the input called file, for the second pass, which knows the
// documents waiting on a link only by name. Nil, as a run of files alone
// leaves it, is a file.
func (r *runInputs) named(file string) input {
	if r != nil {
		if in, ok := r.byPath[r.pathKey(file)]; ok {
			return in
		}
	}

	return fileInput(file)
}

// has reports whether file is one of the run's files or Documents.
func (r *runInputs) has(file string) bool {
	_, ok := r.byPath[r.pathKey(file)]

	return ok
}

// checkDocuments refuses what Documents and DocumentScope cannot be given:
// settings that would do nothing while seeming to, before anything is
// published.
func (c Config) checkDocuments(ctx context.Context) error {
	n := c.names()

	for _, doc := range c.Documents {
		if err := c.Rendering.checkDocumentRoot(n, doc); err != nil {
			return err
		}
	}

	if c.DocumentScope != "" && !c.Tracking.TrackPages {
		return n.refuse("DocumentScope", nil,
			"requires %s: it names the documents in the page manifest, and nothing else keeps one",
			setting("Tracking.TrackPages"))
	}

	if len(c.DocumentKeys) > 0 {
		// Without Partial the run's documents are the whole scope, so a
		// caller publishing some and naming the rest would remove those it
		// left out.
		if !c.Tracking.Partial || c.DocumentScope == "" {
			return n.refuse("DocumentKeys", nil,
				"requires %s and a %s: they name the keys of a scope that still exist besides a partial run's documents",
				setting("Tracking.Partial"), setting("DocumentScope"))
		}

		if slices.Contains(c.DocumentKeys, "") {
			return n.refuse("DocumentKeys", nil, "holds an empty key")
		}

		// A run finds a scope's pages only in the spaces it publishes to, and
		// learning which spaces a scope lives in would take a manifest read
		// of every space.
		if len(c.Documents) == 0 && !c.namesFiles() {
			refused := n.refuse("DocumentKeys", nil,
				"with nothing to publish finds no space to look for the scope's pages in: "+
					"the next run publishing a document of the scope, given its keys, finds those left out")
			if !c.CI {
				return refused
			}

			logctx.From(ctx).Warn().Msg(refused.Error())
		}
	}

	if len(c.Documents) == 0 {
		return nil
	}

	if c.ParentsFromPath && c.ParentsFromPathRoot == "" && !c.namesFiles() {
		return n.refuse("ParentsFromPath", nil,
			"with only %s requires %s: there is no %s pattern to take the root from",
			setting("Documents"), setting("ParentsFromPathRoot"), setting("Files"))
	}

	if c.Tracking.Partial && c.DocumentScope == "" && !c.namesFiles() {
		logctx.From(ctx).Warn().Msgf("%s does nothing for %s without a %s: "+
			"they take part in no orphan handling and no renames, partial or not",
			n.name("Tracking.Partial"), n.name("Documents"), n.name("DocumentScope"))
	}

	return nil
}

// buildHierarchy lays out the run's files and documents for ParentsFromPath,
// as one hierarchy. A directory's own document is read as the run reads it, a
// Document from its Content, and its .pages file from where the inputs laying
// it out are read (see directoryRoots).
func buildHierarchy(config Config, run *runInputs) (*page.Hierarchy, error) {
	paths := make([]string, 0, len(run.all))
	for _, in := range run.all {
		paths = append(paths, in.file)
	}

	read := func(file string) ([]byte, error) {
		_, markdown, _, err := run.named(file).read()
		return markdown, err
	}
	titleFromH1, frontmatter := config.Page.TitleFromH1, config.Rendering.enabled("frontmatter")

	titles := page.DirectoryTitleReader(read, titleFromH1, frontmatter)
	if len(run.documents) > 0 {
		roots := directoryRoots(run.all)
		titles = func(directory, indexFile string) (string, error) {
			return page.DirectoryTitleReaderIn(roots[directory], read, titleFromH1, frontmatter)(directory, indexFile)
		}
	}

	hierarchy, err := page.BuildHierarchy(config.ParentsFromPathRoot, config.Files, paths, titles)
	if errors.Is(err, page.ErrRootCoversNoFiles) {
		return nil, config.names().refuse("ParentsFromPathRoot", nil,
			"%q covers none of the files: it has to be a directory the %s pattern lies under",
			config.ParentsFromPathRoot, setting("Files"))
	}

	return hierarchy, err
}

// directoryRoots gives each directory the inputs lie in, and every one above
// them, named as the hierarchy names them (slash-separated and clean), the
// Roots its .pages file is looked for in, in order. A directory a file or a
// Document without an FS lies in is on disk alone, whatever else lies there.
// One only documents in an fs.FS lie in is looked for in each of their FSs, in
// the order the run gives the documents, each FS once.
func directoryRoots(inputs []input) map[string][]attachment.Root {
	roots := map[string][]attachment.Root{}
	onDisk := map[string]bool{}
	for _, in := range inputs {
		if in.inFS() {
			continue
		}
		for dir := range directoriesOf(in.file) {
			if onDisk[dir] {
				break
			}
			onDisk[dir] = true
			roots[dir] = []attachment.Root{{}}
		}
	}

	type dirFS struct {
		dir string
		fs  any
	}
	seen := map[dirFS]bool{}
	for _, in := range inputs {
		if !in.inFS() {
			continue
		}
		for dir := range directoriesOf(in.file) {
			if onDisk[dir] {
				break
			}
			if in.fsID != nil {
				// Every directory above was given this FS with this one.
				if seen[dirFS{dir, in.fsID}] {
					break
				}
				seen[dirFS{dir, in.fsID}] = true
			}
			roots[dir] = append(roots[dir], in.root)
		}
	}

	return roots
}

// directoriesOf yields the directories file lies in, innermost first, up to
// "." or "/", slash-separated and clean.
func directoriesOf(file string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for dir := filepath.ToSlash(filepath.Dir(filepath.Clean(file))); ; dir = path.Dir(dir) {
			if !yield(dir) || dir == "." || dir == "/" {
				return
			}
		}
	}
}

// fsIdentity is a comparable stand-in for fsys, equal for two values that read
// the same files, or nil for one it cannot tell apart: an fs.FS need not be
// comparable, and comparing an fstest.MapFS, a map, panics.
func fsIdentity(fsys fs.FS) any {
	value := reflect.ValueOf(fsys)
	switch {
	case value.Kind() == reflect.Map:
		return struct {
			kind    reflect.Type
			address uintptr
		}{value.Type(), value.Pointer()}
	case value.Comparable():
		return fsys
	default:
		return nil
	}
}

// inFS reports whether the input's files are read from an fs.FS.
func (in input) inFS() bool {
	return in.document && in.root.FS() != nil
}

// documentDirectoryKeys gives each directory of hierarchy that only the run's
// documents lie in the manifest key its page is recorded under, in scope. A
// directory a file lies in keeps its path for a key, and one with a document
// of its own has that document's entry.
func documentDirectoryKeys(hierarchy *page.Hierarchy, run *runInputs, scope string) map[string]string {
	if len(run.documents) == 0 {
		return nil
	}

	ofFiles := map[string]bool{}
	for _, in := range run.all {
		if !in.document {
			for _, dir := range hierarchy.Directories(in.file) {
				ofFiles[dir] = true
			}
		}
	}

	keys := map[string]string{}
	for _, in := range run.documents {
		for _, dir := range hierarchy.Directories(in.file) {
			if !ofFiles[dir] && !hierarchy.HasIndex(dir) {
				keys[dir] = manifest.DocumentDirectoryKey(scope, dir)
			}
		}
	}

	return keys
}

// namesFiles reports whether the run is given files to publish, by pattern or
// by path, rather than Documents alone.
func (c Config) namesFiles() bool {
	return c.Files != "" || len(c.Paths) > 0
}

// checkUnscopedOrphans refuses --on-orphan archive or delete on a run that
// publishes no files and whose documents have no scope: removing a page needs
// to know which run it belonged to, and such documents belong to none, so it
// would have nothing to act on while saying it had looked. A pattern let
// through by CI matching nothing is only warned about, as that is.
func (c Config) checkUnscopedOrphans(ctx context.Context, onOrphan report.OnOrphan, files []string) error {
	if onOrphan == report.OnOrphanReport || len(files) > 0 ||
		len(c.Documents) == 0 || c.DocumentScope != "" {
		return nil
	}

	refused := c.names().refuse("Tracking.OnOrphan", nil,
		"%s requires a %s when no files are published: documents without one take part in no orphan handling",
		onOrphan, setting("DocumentScope"))
	if c.namesFiles() {
		logctx.From(ctx).Warn().Msg(refused.Error())

		return nil
	}

	return refused
}

// documentFiles is where a link from one of the run's documents, or to one,
// is looked for: the run's own documents and files by their name first, then
// what root holds. A file of the run is read from disk even by a document in
// an fs.FS, since it is one of the documents the run publishes.
type documentFiles struct {
	inputs *runInputs
	root   attachment.Root
}

func (f documentFiles) Stat(name string) (fs.FileInfo, error) {
	if in, ok := f.inputs.byPath[f.inputs.pathKey(name)]; ok {
		if !in.document {
			return attachment.Root{}.Stat(in.file)
		}

		return documentInfo{name: filepath.Base(name), size: int64(len(in.content))}, nil
	}

	return f.root.Stat(name)
}

func (f documentFiles) ReadFile(name string) ([]byte, error) {
	if in, ok := f.inputs.byPath[f.inputs.pathKey(name)]; ok {
		if !in.document {
			return attachment.Root{}.ReadFile(in.file)
		}

		return in.content, nil
	}

	return f.root.ReadFile(name)
}

// ReadHead reads at most n bytes from the start of name, so that telling
// whether a linked file is a page costs no more beside Documents than without.
func (f documentFiles) ReadHead(name string, n int) ([]byte, error) {
	if in, ok := f.inputs.byPath[f.inputs.pathKey(name)]; ok {
		if !in.document {
			return attachment.Root{}.ReadHead(in.file, n)
		}

		return in.content[:min(n, len(in.content))], nil
	}

	return f.root.ReadHead(name, n)
}

// documentInfo describes a document that is not on disk.
type documentInfo struct {
	name string
	size int64
}

func (i documentInfo) Name() string       { return i.name }
func (i documentInfo) Size() int64        { return i.size }
func (i documentInfo) Mode() fs.FileMode  { return 0o444 }
func (i documentInfo) ModTime() time.Time { return time.Time{} }
func (i documentInfo) IsDir() bool        { return false }
func (i documentInfo) Sys() any           { return nil }

// linkFiles is where a document's relative links are looked for: root, the
// document's own with --include-path, alone, unless the run has documents of
// its own to answer for first.
func (r *publishRun) linkFiles(root attachment.Root) page.LinkFiles {
	if r.inputs == nil {
		return root
	}

	return documentFiles{inputs: r.inputs, root: root}
}

// PublishDocument publishes doc as Publish publishes a file, and checks the
// ac: links it holds once it has. Its relative links resolve against
// doc.FS, or the disk around doc.Path without one; a Publisher keeps no page
// manifest, so doc.Key is not used. The *FileError of a document that fails
// names doc.Path, and doc.Source as its Source.
func (p *Publisher) PublishDocument(ctx context.Context, doc Document) (*confluence.PageInfo, error) {
	if p == nil || p.run == nil {
		return nil, errNoPublisher
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if err := p.run.config.Rendering.checkDocumentRoot(p.run.config.names(), doc); err != nil {
		return nil, err
	}

	in, err := documentInput(doc)
	if err != nil {
		return nil, err
	}

	target, err := p.publish(ctx, in)
	if err != nil {
		// As Run names it: empty when the document is its own source.
		source := in.source
		if source == in.file {
			source = ""
		}

		return target, &FileError{File: in.file, Source: source, Err: err}
	}

	return target, nil
}

// sourcesOf is the run's ReportConfig.SourcePath, answered first by each
// document's own Source. Nil when neither names anything.
func sourcesOf(inputs []input, sourcePath func(string) string) func(string) string {
	named := map[string]string{}
	for _, in := range inputs {
		if in.source != "" {
			named[in.file] = in.source
		}
	}

	if len(named) == 0 {
		return sourcePath
	}

	return func(file string) string {
		if source, ok := named[file]; ok {
			return source
		}

		if sourcePath == nil {
			return file
		}

		return sourcePath(file)
	}
}
