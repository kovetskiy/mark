package d2

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/imageformat"
)

// TestLocalFilesRootsAtTheBoundary: d2 reads a drawing's images through an
// os.Root at the boundary references held them to.
func TestLocalFilesRootsAtTheBoundary(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "project")
	docs := filepath.Join(project, "docs")
	elsewhere := filepath.Join(base, "elsewhere")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(elsewhere, 0o700))

	for name, c := range map[string]struct {
		cwd      string
		dir      string
		boundary attachment.Boundary
		root     string
	}{
		"the document's directory": {
			cwd: project, dir: docs, boundary: attachment.BoundaryDocument, root: docs,
		},
		"a directory the run names": {
			cwd: docs, dir: docs, boundary: attachment.Boundary(project), root: project,
		},
		"the working directory, holding the document": {
			cwd: project, dir: docs, root: project,
		},
		"the document's directory, holding the working directory": {
			cwd: docs, dir: project, root: project,
		},
		"the two apart": {
			cwd: elsewhere, dir: docs, root: base,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(c.cwd)

			doc := document{
				path: filepath.Join(c.dir, "doc.md"),
				root: attachment.FSRoot(nil).WithBoundary(c.boundary),
			}

			files, err := localFiles(doc, c.dir)
			require.NoError(t, err)
			t.Cleanup(func() { _ = files.Close() })

			root, rooted := files.RootPath()
			require.True(t, rooted)
			assert.Equal(t, c.root, root)
		})
	}
}

func TestSharedDir(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"/a/b", "/a/b", "/a/b"},
		{"/a/b", "/a/b/c", "/a/b"},
		{"/a/b/c", "/a/b", "/a/b"},
		{"/a/b/c", "/a/d", "/a"},
		{"/a/bc", "/a/b", "/a"},
		{"/a", "/b", "/"},
	} {
		assert.Equal(t, c.want, sharedDir(c.a, c.b), "%s and %s", c.a, c.b)
	}
}

// TestRenderSVGFollowsALinkBetweenTheTwoDirectories: under the default
// boundary, a link from the document's directory into the working directory,
// apart from it, is read.
func TestRenderSVGFollowsALinkBetweenTheTwoDirectories(t *testing.T) {
	base := t.TempDir()
	docs := filepath.Join(base, "docs")
	work := filepath.Join(base, "work")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, "icon.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "work", "icon.png"), filepath.Join(docs, "icon.png")))
	t.Chdir(work)

	got, err := Render(context.Background(), "linked", []byte("a: {icon: ./icon.png}\n"),
		Options{Output: imageformat.SVG, InputPath: filepath.Join(docs, "doc.md"), Scale: 1.0})
	require.NoError(t, err)
	assert.Contains(t, string(got.FileBytes), "data:image/png;base64")
}

// TestRenderSVGFollowsALinkThatStaysInside: a relative link to an image
// elsewhere in the project is read through the os.Root.
func TestRenderSVGFollowsALinkThatStaysInside(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	require.NoError(t, os.MkdirAll(filepath.Join(project, "docs"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(project, "shared"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(project, "shared", "icon.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "shared", "icon.png"), filepath.Join(project, "docs", "icon.png")))

	got, err := Render(context.Background(), "linked", []byte("a: {icon: ./icon.png}\n"),
		Options{Output: imageformat.SVG, InputPath: filepath.Join(project, "docs", "doc.md"), Scale: 1.0})
	require.NoError(t, err)
	assert.Contains(t, string(got.FileBytes), "data:image/png;base64")
}

// TestRenderSVGRefusesALinkWithAnAbsoluteTarget: an os.Root follows no link
// written as an absolute path, even to a file inside it, so the read is held
// to the root rather than to wherever such a link leads when it is read.
func TestRenderSVGRefusesALinkWithAnAbsoluteTarget(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	require.NoError(t, os.WriteFile(filepath.Join(project, "real.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(project, "real.png"), filepath.Join(project, "icon.png")))

	_, err := Render(context.Background(), "linked", []byte("a: {icon: ./icon.png}\n"),
		Options{Output: imageformat.SVG, InputPath: filepath.Join(project, "doc.md"), Scale: 1.0})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "beneath root")
}
