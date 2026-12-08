// Package fspath compares paths on disk the way the files they name compare,
// whatever symlinks they were reached through.
package fspath

import (
	"os"
	"path/filepath"
	"strings"
)

// ResolveDeepest resolves the longest leading part of a path that exists and
// re-appends whatever is left.
//
// Both sides of the comparison have to be in the same terms or a directory is
// found not to contain the file sitting in it: with mark run in
// "/mnt/data/work" and the document named through a link as
// "~/work/docs/x.md", "/home/me/work/docs/logo.png" is not relative to
// "/mnt/data/work", however plainly it sits beside its own document. Symlinked
// checkouts, bind-mounted CI workspaces and every path under macOS's /tmp
// arrive this way.
//
// The deepest part rather than the whole path, because the file itself need not
// exist: a name that is merely misspelled should be refused by the open, which
// says so, rather than by the boundary, which would say something else.
//
// A ".." is taken from where the links before it lead, as the open takes it,
// so path is not cleaned first: "docs/link/../x", with link pointing
// elsewhere, opens a file beside link's target, not "docs/x".
func ResolveDeepest(path string) string {
	rest := ""
	for {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(resolved, rest)
		}

		parent, last := splitLast(path)
		if parent == path {
			// The root itself did not resolve; nothing is left to walk up to.
			return filepath.Join(path, rest)
		}

		rest = filepath.Join(last, rest)
		path = parent
	}
}

// Reference is the path a document in base reaches by naming reference:
// reference itself when it is absolute, since that is how it is read, or
// else reference joined to base.
func Reference(base, reference string) string {
	if filepath.IsAbs(reference) {
		return reference
	}

	return filepath.Join(base, reference)
}

// Absolute is path made absolute without cleaning it, as filepath.Abs does:
// a ".." after a link is taken from the link's target when the path is
// opened, and ResolveDeepest takes it so only if it is still there.
func Absolute(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}

	// On Windows "\x" is on the working directory's drive and "D:x" is
	// relative to D:'s own directory, so neither goes below the working
	// directory; filepath.Abs knows where they lead.
	if filepath.VolumeName(path) != "" || (path != "" && os.IsPathSeparator(path[0])) {
		return filepath.Abs(path)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}

	return cwd + string(filepath.Separator) + path, nil
}

// ResolveAbsolute is path made absolute with Absolute and resolved with
// ResolveDeepest, or resolved as given when the working directory cannot be
// read.
func ResolveAbsolute(path string) string {
	if abs, err := Absolute(path); err == nil {
		path = abs
	}

	return ResolveDeepest(path)
}

// splitLast is path without its last element, and that element, as written:
// unlike filepath.Dir, the parent is not cleaned, so a ".." in it is still
// there to be resolved. The parent of a single relative element is ".", and
// a root, or ".", is its own parent.
func splitLast(path string) (parent, last string) {
	volume := filepath.VolumeName(path)
	rest := path[len(volume):]

	trimmed := strings.TrimRightFunc(rest, isSeparator)
	if trimmed == "" {
		return path, ""
	}

	i := strings.LastIndexFunc(trimmed, isSeparator)
	switch {
	case i < 0 && trimmed == ".":
		return path, ""
	case i < 0:
		return volume + ".", trimmed
	case i == 0:
		return volume + trimmed[:1], trimmed[1:]
	}

	return volume + trimmed[:i], trimmed[i+1:]
}

// Within is path relative to root, and false when path is not under it. Both
// are made absolute, so either may be relative to the working directory, and
// compared as given: a caller comparing files rather than names resolves both
// with ResolveDeepest first, or uses Under.
func Within(root, path string) (string, bool) {
	root, rootErr := filepath.Abs(root)
	path, pathErr := filepath.Abs(path)
	if rootErr != nil || pathErr != nil {
		return "", false
	}

	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}

	return rel, true
}

// WithinSame is Within, and failing that path relative to the directory on
// the way up from it that is the same file as root. On a file system that
// ignores case "Docs" and "docs" are one directory, which resolving keeps
// spelt as given, and only the identity sees that. Both are expected
// resolved, so every part of path that exists is a real directory and none
// is reached through a link.
func WithinSame(root, path string) (string, bool) {
	if rel, ok := Within(root, path); ok {
		return rel, true
	}

	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return "", false
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}

	for dir := abs; ; {
		if info, err := os.Lstat(dir); err == nil && os.SameFile(rootInfo, info) {
			return Within(dir, abs)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}

		dir = parent
	}
}

// WithinAny is the first of roots that holds path, and path relative to it,
// compared as WithinSame compares them: by name against every root before
// the walk up by identity against any, which costs a stat per directory.
func WithinAny(roots []string, path string) (i int, rel string, ok bool) {
	for i, root := range roots {
		if rel, ok := Within(root, path); ok {
			return i, rel, true
		}
	}

	for i, root := range roots {
		if rel, ok := WithinSame(root, path); ok {
			return i, rel, true
		}
	}

	return -1, "", false
}

// Under is Within, and failing that Within with symlinks resolved as deep as
// each path exists, so that a root reached through one (every path under
// macOS's /tmp) still contains what its target does. A path under root as
// named counts even when it resolves elsewhere, so this is not a boundary
// check: one of those resolves both sides alone.
func Under(root, path string) (string, bool) {
	if rel, ok := Within(root, path); ok {
		return rel, true
	}

	return Within(ResolveDeepest(root), ResolveDeepest(path))
}

// isSeparator reports whether r separates the elements of a path here.
func isSeparator(r rune) bool {
	return r == '/' || r == filepath.Separator
}
