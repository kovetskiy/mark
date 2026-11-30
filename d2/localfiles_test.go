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
// os.Root at the boundary references held them to, and reads any file only
// where no one directory holds them.
func TestLocalFilesRootsAtTheBoundary(t *testing.T) {
	project := t.TempDir()
	docs := filepath.Join(project, "docs")
	elsewhere := t.TempDir()
	require.NoError(t, os.Mkdir(docs, 0o700))

	drawing := func(hrefs ...string) []byte {
		var svg []byte
		for _, href := range hrefs {
			svg = append(svg, `<image href="`+href+`"`...)
		}

		return svg
	}

	for name, c := range map[string]struct {
		cwd      string
		dir      string
		boundary attachment.Boundary
		svg      []byte
		root     string // empty: unrestricted
	}{
		"the document's directory": {
			cwd: project, dir: docs, boundary: attachment.BoundaryDocument,
			svg: drawing("./icon.png"), root: docs,
		},
		"a directory the run names": {
			cwd: project, dir: docs, boundary: attachment.Boundary(project),
			svg: drawing("./icon.png"), root: project,
		},
		"the working directory, holding the document": {
			cwd: project, dir: docs,
			svg: drawing("../shared/icon.png"), root: project,
		},
		"the document's directory, holding the working directory": {
			cwd: docs, dir: project,
			svg: drawing("./icon.png"), root: project,
		},
		"apart, the images by the document": {
			cwd: elsewhere, dir: docs,
			svg: drawing("./icon.png"), root: docs,
		},
		"apart, the images in the working directory": {
			cwd: elsewhere, dir: docs,
			svg: drawing(filepath.Join(elsewhere, "icon.png")), root: elsewhere,
		},
		"apart, images in both": {
			cwd: elsewhere, dir: docs,
			svg: drawing("./icon.png", filepath.Join(elsewhere, "icon.png")),
		},
		"apart, an image in neither": {
			cwd: elsewhere, dir: docs,
			svg: drawing("./icon.png", "/somewhere/else.png"), root: docs,
		},
		"data and URLs are not files": {
			cwd: project, dir: docs, boundary: attachment.BoundaryDocument,
			svg: drawing("data:image/png;base64,AA==", "https://example.com/x.png"), root: docs,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(c.cwd)

			doc := document{
				path: filepath.Join(c.dir, "doc.md"),
				root: attachment.FSRoot(nil).WithBoundary(c.boundary),
			}

			files, err := localFiles(doc, c.dir, c.svg)
			require.NoError(t, err)
			t.Cleanup(func() { _ = files.Close() })

			root, rooted := files.RootPath()
			if c.root == "" {
				assert.False(t, rooted, "rooted at %s", root)
				return
			}

			require.True(t, rooted)
			assert.Equal(t, c.root, root)
		})
	}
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
