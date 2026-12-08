package d2

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/imageformat"
)

// realTempDir is t.TempDir with its symlinks resolved, as boundaryDirs
// resolves the directories it compares.
func realTempDir(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	return dir
}

// TestBoundaryDirsAreTheBoundaryOnDisk: a drawing's images are read from
// beneath the directories references held them to.
func TestBoundaryDirsAreTheBoundaryOnDisk(t *testing.T) {
	base := realTempDir(t)
	project := filepath.Join(base, "project")
	docs := filepath.Join(project, "docs")
	elsewhere := filepath.Join(base, "elsewhere")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(elsewhere, 0o700))

	for name, c := range map[string]struct {
		cwd      string
		dir      string
		boundary attachment.Boundary
		want     []string
	}{
		"the document's directory": {
			cwd: project, dir: docs, boundary: attachment.BoundaryDocument, want: []string{docs},
		},
		"the working directory, holding the document": {
			cwd: project, dir: docs, want: []string{docs, project},
		},
		"the two apart": {
			cwd: elsewhere, dir: docs, want: []string{docs, elsewhere},
		},
		"a directory named inside the default": {
			cwd: project, dir: docs, boundary: attachment.Boundary(docs), want: []string{docs},
		},
		"a directory named around the default": {
			cwd: project, dir: docs, boundary: attachment.Boundary(base), want: []string{docs, project},
		},
		"a directory named around one of two apart": {
			cwd: elsewhere, dir: docs, boundary: attachment.Boundary(project), want: []string{docs},
		},
		"a directory named apart from both": {
			cwd: project, dir: docs, boundary: attachment.Boundary(elsewhere), want: nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(c.cwd)
			assert.Equal(t, c.want, boundaryDirs(c.boundary, c.dir))
		})
	}
}

// TestLocalImagesAreHeldToTheBoundary: whatever references allowed, the read
// itself does not leave the boundary's directory.
func TestLocalImagesAreHeldToTheBoundary(t *testing.T) {
	base := realTempDir(t)
	project := filepath.Join(base, "project")
	require.NoError(t, os.MkdirAll(project, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(base, "secret.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "secret.png"), filepath.Join(project, "link.png")))
	t.Chdir(project)

	read, done, err := localImages(document{path: filepath.Join(project, "doc.md")})
	require.NoError(t, err)
	defer done()

	for _, name := range []string{"../secret.png", "link.png", filepath.Join(base, "secret.png")} {
		_, err := read(name)
		require.ErrorIs(t, err, attachment.ErrOutsideProject, name)
	}
}

// TestLocalImagesAreHeldToEachBoundaryDirectory: with the document's
// directory and the working directory apart, a read is held to the one that
// holds the image, not to the directory above both.
func TestLocalImagesAreHeldToEachBoundaryDirectory(t *testing.T) {
	base := realTempDir(t)
	docs := filepath.Join(base, "docs")
	work := filepath.Join(base, "work")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(base, "secret.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(work, "icon.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "secret.png"), filepath.Join(docs, "link.png")))
	t.Chdir(work)

	read, done, err := localImages(document{path: filepath.Join(docs, "doc.md")})
	require.NoError(t, err)
	defer done()

	for _, name := range []string{"../secret.png", "link.png", filepath.Join(base, "secret.png")} {
		_, err := read(name)
		require.ErrorIs(t, err, attachment.ErrOutsideProject, name)
	}

	content, err := read(filepath.Join("..", "work", "icon.png"))
	require.NoError(t, err)
	assert.Equal(t, onePixelPNG(t), content)
}

// TestDiskImagesHoldALinkSwappedInAfterTheCheck: a link that leads out of
// every directory of the boundary by the time it is read is refused by the
// root it is read through, though it was resolved inside one.
func TestDiskImagesHoldALinkSwappedInAfterTheCheck(t *testing.T) {
	base := realTempDir(t)
	docs := filepath.Join(base, "docs")
	work := filepath.Join(base, "work")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(base, "secret.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "secret.png"), filepath.Join(docs, "icon.png")))
	t.Chdir(work)

	images := newDiskImages(boundaryDirs("", docs))
	defer images.close()

	// As references resolved it, before the link was there.
	_, err := images.read(filepath.Join(docs, "icon.png"))
	require.ErrorIs(t, err, attachment.ErrOutsideProject)
	assert.Contains(t, err.Error(), "now leads outside")
}

// TestDiskImagesWithNoDirectoryToReadFrom: an attachment root apart from
// both the document's directory and the working directory leaves nothing to
// read from, and says so.
func TestDiskImagesWithNoDirectoryToReadFrom(t *testing.T) {
	_, err := newDiskImages(nil).read(filepath.Join(realTempDir(t), "icon.png"))
	require.ErrorIs(t, err, attachment.ErrOutsideProject)
	assert.Contains(t, err.Error(), "holds neither")
}

// TestLocalImagesOpenOnlyTheDirectoryThatHoldsTheImage: a directory of the
// boundary that cannot be opened fails only the images under it.
func TestLocalImagesOpenOnlyTheDirectoryThatHoldsTheImage(t *testing.T) {
	base := realTempDir(t)
	work := filepath.Join(base, "work")
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, "icon.png"), onePixelPNG(t), 0o600))
	t.Chdir(work)

	read, done, err := localImages(document{path: filepath.Join(base, "missing", "doc.md")})
	require.NoError(t, err)
	defer done()

	content, err := read(filepath.Join(work, "icon.png"))
	require.NoError(t, err)
	assert.Equal(t, onePixelPNG(t), content)
}

// renderLinked renders a diagram whose icon is ./icon.png beside document,
// as an SVG, and requires the icon inlined.
func renderLinked(t *testing.T, document string, boundary attachment.Boundary) {
	t.Helper()

	got, err := Render(context.Background(), "linked", []byte("a: {icon: ./icon.png}\n"), Options{
		Output: imageformat.SVG, InputPath: document, Scale: 1.0,
		Root: attachment.FSRoot(nil).WithBoundary(boundary),
	})
	require.NoError(t, err)
	assert.Contains(t, string(got.FileBytes), "data:image/png;base64")
}

// TestRenderSVGFollowsALinkThatStaysInside: a relative link to an image
// elsewhere in the project is read.
func TestRenderSVGFollowsALinkThatStaysInside(t *testing.T) {
	project := realTempDir(t)
	t.Chdir(project)
	require.NoError(t, os.MkdirAll(filepath.Join(project, "docs"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(project, "shared"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(project, "shared", "icon.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "shared", "icon.png"), filepath.Join(project, "docs", "icon.png")))

	renderLinked(t, filepath.Join(project, "docs", "doc.md"), "")
}

// TestRenderSVGFollowsALinkWithAnAbsoluteTarget: a link written as an absolute
// path to a file inside the project is read too.
func TestRenderSVGFollowsALinkWithAnAbsoluteTarget(t *testing.T) {
	project := realTempDir(t)
	t.Chdir(project)
	require.NoError(t, os.WriteFile(filepath.Join(project, "real.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(project, "real.png"), filepath.Join(project, "icon.png")))

	renderLinked(t, filepath.Join(project, "doc.md"), "")
}

// TestRenderSVGFollowsALinkBetweenTheTwoDirectories: under the default
// boundary, a link from the document's directory into the working directory,
// apart from it, is read.
func TestRenderSVGFollowsALinkBetweenTheTwoDirectories(t *testing.T) {
	base := realTempDir(t)
	docs := filepath.Join(base, "docs")
	work := filepath.Join(base, "work")
	require.NoError(t, os.MkdirAll(docs, 0o700))
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(work, "icon.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(filepath.Join("..", "work", "icon.png"), filepath.Join(docs, "icon.png")))
	t.Chdir(work)

	renderLinked(t, filepath.Join(docs, "doc.md"), "")
}

// TestRenderSVGReadsADocumentReachedThroughALink: a directory of documents
// that is itself a link elsewhere is read from where it leads, as references
// judges it.
func TestRenderSVGReadsADocumentReachedThroughALink(t *testing.T) {
	base := realTempDir(t)
	project := filepath.Join(base, "project")
	real := filepath.Join(base, "real")
	require.NoError(t, os.MkdirAll(project, 0o700))
	require.NoError(t, os.MkdirAll(real, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(real, "icon.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(real, filepath.Join(project, "docs")))
	t.Chdir(project)

	renderLinked(t, filepath.Join(project, "docs", "doc.md"), "")
}

// TestRenderSVGHonoursAnAttachmentRootWrittenThroughALink: the directory
// --attachment-root names is compared as the files in it are, links resolved.
func TestRenderSVGHonoursAnAttachmentRootWrittenThroughALink(t *testing.T) {
	base := realTempDir(t)
	project := filepath.Join(base, "project")
	require.NoError(t, os.MkdirAll(project, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(project, "icon.png"), onePixelPNG(t), 0o600))
	require.NoError(t, os.Symlink(project, filepath.Join(base, "link")))
	t.Chdir(project)

	renderLinked(t, filepath.Join(project, "doc.md"), attachment.Boundary(filepath.Join(base, "link")))
}

// TestRenderSVGInlinesAnyImageFormat: a local image is inlined as it is, in
// whatever format, the same from disk as from an fs.FS.
func TestRenderSVGInlinesAnyImageFormat(t *testing.T) {
	project := realTempDir(t)
	t.Chdir(project)
	// The 14-byte file header of a BMP, enough to name its format.
	require.NoError(t, os.WriteFile(filepath.Join(project, "icon.bmp"), []byte("BM\x0e\x00\x00\x00\x00\x00\x00\x00\x0e\x00\x00\x00"), 0o600))

	got, err := Render(context.Background(), "bmp", []byte("a: {icon: ./icon.bmp}\n"),
		Options{Output: imageformat.SVG, InputPath: filepath.Join(project, "doc.md"), Scale: 1.0})
	require.NoError(t, err)
	assert.Contains(t, string(got.FileBytes), "data:image/bmp;base64")
}

// TestRenderSVGClimbsOutOfALinkedDirectoryAsTheCheckDid: a ".." from a
// directory of documents that is a link leaves the link, as references judged
// it, and not the directory the link leads to.
func TestRenderSVGClimbsOutOfALinkedDirectoryAsTheCheckDid(t *testing.T) {
	base := realTempDir(t)
	project := filepath.Join(base, "project")
	real := filepath.Join(base, "real")
	require.NoError(t, os.MkdirAll(filepath.Join(project, "shared"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "shared"), 0o700))
	require.NoError(t, os.MkdirAll(real, 0o700))
	require.NoError(t, os.Symlink(real, filepath.Join(project, "docs")))

	checked := onePixelPNG(t)
	require.NoError(t, os.WriteFile(filepath.Join(project, "shared", "icon.png"), checked, 0o600))
	// What the link's target would climb to instead.
	require.NoError(t, os.WriteFile(filepath.Join(base, "shared", "icon.png"), []byte("GIF89a"), 0o600))
	t.Chdir(project)

	got, err := Render(context.Background(), "linked", []byte("a: {icon: ../shared/icon.png}\n"), Options{
		Output: imageformat.SVG, InputPath: filepath.Join(project, "docs", "doc.md"), Scale: 1.0,
	})
	require.NoError(t, err)
	assertInlined(t, got.FileBytes, checked)
}

// TestRenderSVGReadsWhatTheCheckDidFromALinkedWorkingDirectory: a document
// named above a working directory reached through a link is read from where
// the ".." leads from the link's target, as references judged it.
func TestRenderSVGReadsWhatTheCheckDidFromALinkedWorkingDirectory(t *testing.T) {
	base := realTempDir(t)
	work := filepath.Join(base, "real", "work")
	other := filepath.Join(base, "real", "other")
	require.NoError(t, os.MkdirAll(work, 0o700))
	require.NoError(t, os.MkdirAll(other, 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(base, "other"), 0o700))
	require.NoError(t, os.Symlink(work, filepath.Join(base, "link")))

	checked := onePixelPNG(t)
	require.NoError(t, os.WriteFile(filepath.Join(other, "icon.png"), checked, 0o600))
	// What "../other" would be with the ".." taken from the link itself.
	require.NoError(t, os.WriteFile(filepath.Join(base, "other", "icon.png"), []byte("GIF89a"), 0o600))

	t.Chdir(filepath.Join(base, "link"))
	t.Setenv("PWD", filepath.Join(base, "link"))

	got, err := Render(context.Background(), "linked", []byte("a: {icon: icon.png}\n"), Options{
		Output: imageformat.SVG, InputPath: filepath.Join("..", "other", "doc.md"), Scale: 1.0,
	})
	require.NoError(t, err)
	assertInlined(t, got.FileBytes, checked)
}

// assertInlined requires the drawing to carry image inlined as a PNG.
func assertInlined(t *testing.T, drawing, image []byte) {
	t.Helper()
	assert.Contains(t, string(drawing), "data:image/png;base64,"+base64.StdEncoding.EncodeToString(image))
}
