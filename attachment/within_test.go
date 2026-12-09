package attachment

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resolvedTempDir is t.TempDir with its symlinks resolved, as the boundary's
// directories are.
func resolvedTempDir(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	return dir
}

// TestBoundaryDirs: the directories a file may be read from beneath are the
// ones checkPath holds it to.
func TestBoundaryDirs(t *testing.T) {
	base := resolvedTempDir(t)
	project := filepath.Join(base, "project")
	docs := filepath.Join(project, "docs")
	elsewhere := filepath.Join(base, "elsewhere")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(elsewhere, 0o700))

	for name, c := range map[string]struct {
		cwd      string
		dir      string
		boundary Boundary
		want     []string
	}{
		"the document's directory": {
			cwd: project, dir: docs, boundary: BoundaryDocument, want: []string{docs},
		},
		"the working directory, holding the document": {
			cwd: project, dir: docs, want: []string{project},
		},
		"the document's directory, holding the working directory": {
			cwd: docs, dir: project, want: []string{project},
		},
		"the same directory twice": {
			cwd: docs, dir: docs, want: []string{docs},
		},
		"the two apart": {
			cwd: elsewhere, dir: docs, want: []string{docs, elsewhere},
		},
		"a directory named inside the default": {
			cwd: project, dir: docs, boundary: Boundary(docs), want: []string{docs},
		},
		"a directory named around the default": {
			cwd: project, dir: docs, boundary: Boundary(base), want: []string{project},
		},
		"a directory named around one of two apart": {
			cwd: elsewhere, dir: docs, boundary: Boundary(project), want: []string{docs},
		},
		"a directory named apart from both": {
			cwd: project, dir: docs, boundary: Boundary(elsewhere), want: nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(c.cwd)
			assert.Equal(t, c.want, c.boundary.dirs(c.dir))
		})
	}
}

// TestReadReferenceIsHeldToTheBoundary: whatever a link leads to, the read
// does not leave the boundary's directories, whether the working directory
// holds the document's or the two are apart, and a file in either is read.
func TestReadReferenceIsHeldToTheBoundary(t *testing.T) {
	for name, layout := range map[string]struct{ docs, work string }{
		"one inside the other": {docs: "project/docs", work: "project"},
		"the two apart":        {docs: "docs", work: "work"},
	} {
		t.Run(name, func(t *testing.T) {
			base := resolvedTempDir(t)
			docs := filepath.Join(base, layout.docs)
			work := filepath.Join(base, layout.work)
			require.NoError(t, os.MkdirAll(docs, 0o700))
			require.NoError(t, os.MkdirAll(work, 0o700))
			secret := filepath.Join(base, "secret")
			require.NoError(t, os.WriteFile(secret, []byte("secret"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(work, "shared"), []byte("shared"), 0o600))
			up, err := filepath.Rel(docs, secret)
			require.NoError(t, err)
			require.NoError(t, os.Symlink(up, filepath.Join(docs, "link")))
			t.Chdir(work)

			for _, name := range []string{up, "link", secret} {
				_, err := Root{}.ReadReference(docs, name)
				require.ErrorIs(t, err, ErrOutsideProject, name)
			}

			content, err := Root{}.ReadReference(docs, filepath.Join(work, "shared"))
			require.NoError(t, err)
			assert.Equal(t, "shared", string(content))
		})
	}
}

// TestOpenWithinHoldsALinkSwappedInAfterTheCheck: a link that leads out of
// the boundary by the time it is opened is refused by the os.Root it is
// opened through, though it was resolved inside.
func TestOpenWithinHoldsALinkSwappedInAfterTheCheck(t *testing.T) {
	base := resolvedTempDir(t)
	docs := filepath.Join(base, "docs")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(base, "secret"), []byte("secret"), 0o600))

	link := filepath.Join(docs, "icon.png")
	require.NoError(t, os.Symlink(filepath.Join("..", "secret"), link))

	// As it resolved before the link was there.
	_, err := openResolved([]string{docs}, link, link)
	require.ErrorIs(t, err, ErrOutsideProject)
	assert.Contains(t, err.Error(), "now leads outside")
}

// TestOpenWithinHoldsABoundaryDirectorySwappedForALink: the directory the
// os.Root is opened at, swapped for a link after it was resolved, is refused
// rather than followed, which would take every read through the root with it.
func TestOpenWithinHoldsABoundaryDirectorySwappedForALink(t *testing.T) {
	base := resolvedTempDir(t)
	docs := filepath.Join(base, "docs")
	secrets := filepath.Join(base, "secrets")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(secrets, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(docs, "icon.png"), []byte("icon"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secrets, "icon.png"), []byte("secret"), 0o600))

	icon := filepath.Join(docs, "icon.png")

	require.NoError(t, os.Rename(docs, docs+".old"))
	require.NoError(t, os.Symlink(secrets, docs))

	// As it resolved before the directory was swapped.
	_, err := openResolved([]string{docs}, icon, icon)
	require.ErrorIs(t, err, ErrOutsideProject)
	assert.Contains(t, err.Error(), "now leads elsewhere")
}

// TestOpenWithinNamesTheFileAsTheCallerDid: a file that is not there is
// reported by the path the caller named, not the one os.Root opened.
func TestOpenWithinNamesTheFileAsTheCallerDid(t *testing.T) {
	base := resolvedTempDir(t)
	missing := filepath.Join(base, "docs", "missing.png")

	_, err := openWithin([]string{base}, missing)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.True(t, strings.HasPrefix(err.Error(), "open "+missing+": "), err.Error())
}

// TestReadReferenceOpensOnlyTheDirectoryThatHoldsTheFile: a directory of the
// boundary that cannot be opened fails only the files under it.
func TestReadReferenceOpensOnlyTheDirectoryThatHoldsTheFile(t *testing.T) {
	base := resolvedTempDir(t)
	work := filepath.Join(base, "work")
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, "shared"), []byte("shared"), 0o600))
	t.Chdir(work)

	content, err := Root{}.ReadReference(filepath.Join(base, "missing"), filepath.Join(work, "shared"))
	require.NoError(t, err)
	assert.Equal(t, "shared", string(content))
}

// TestReadReferenceThroughADirectoryThatCannotBeListed: a directory that may
// be passed through but not read is no bar to the files under it, which a
// plain open reaches.
func TestReadReferenceThroughADirectoryThatCannotBeListed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory whatever its mode")
	}

	base := resolvedTempDir(t)
	shared := filepath.Join(base, "shared")
	require.NoError(t, os.MkdirAll(shared, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(shared, "logo.png"), []byte("logo"), 0o600))
	require.NoError(t, os.Chmod(shared, 0o311))
	t.Cleanup(func() { _ = os.Chmod(shared, 0o700) })
	t.Chdir(base)

	content, err := Root{}.ReadReference(base, "shared/logo.png")
	require.NoError(t, err)
	assert.Equal(t, "logo", string(content))

	got, err := ResolveLocalAttachment(Root{}, base, "shared/logo.png")
	require.NoError(t, err)
	assert.Equal(t, "logo", string(got.FileBytes))

	_, err = Root{}.ReadReference(base, "shared/missing.png")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// TestOpenSearchableRefusesALinkSwappedIn: without an os.Root to hold it, the
// open is checked afterwards, and a path that has come to lead out of the
// directory is refused.
func TestOpenSearchableRefusesALinkSwappedIn(t *testing.T) {
	base := resolvedTempDir(t)
	docs := filepath.Join(base, "docs")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(base, "secret"), []byte("secret"), 0o600))

	link := filepath.Join(docs, "icon.png")
	require.NoError(t, os.Symlink(filepath.Join("..", "secret"), link))

	// As it resolved before the link was there.
	_, err := openSearchable(docs, link, link)
	require.ErrorIs(t, err, ErrOutsideProject)
	assert.Contains(t, err.Error(), "now leads outside")
}

// TestOpenWithinWithNoDirectory: a boundary with no directory, an attachment
// root apart from both the document's and the working directory, leaves
// nothing to read from, and says so.
func TestOpenWithinWithNoDirectory(t *testing.T) {
	_, err := openWithin(nil, filepath.Join(resolvedTempDir(t), "file"))
	require.ErrorIs(t, err, ErrOutsideProject)
	assert.Contains(t, err.Error(), "no directory it may be read from")
}

// TestAttachmentIsReadThroughTheBoundary: an attachment a Root on disk
// resolves is read through the directory of its boundary, from the working
// directory as from the document's.
func TestAttachmentIsReadThroughTheBoundary(t *testing.T) {
	base := resolvedTempDir(t)
	docs := filepath.Join(base, "docs")
	work := filepath.Join(base, "work")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, "shared.txt"), []byte("shared"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(base, "secret.txt"), []byte("secret"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "secret.txt"), filepath.Join(docs, "link.txt")))
	t.Chdir(work)

	got, err := ResolveLocalAttachment(Root{}, docs, "../work/shared.txt")
	require.NoError(t, err)
	assert.Equal(t, "shared", string(got.FileBytes))

	_, err = ResolveLocalAttachment(Root{}, docs, "link.txt")
	require.ErrorIs(t, err, ErrOutsideProject)
}
