package markdown

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ImageMaxWidth reaches the image renderer through Options: a local image wider
// than the limit is displayed at the limit, at its full resolution still, while
// an image that names its own width keeps it, since the author asked for that.
func TestImageMaxWidth(t *testing.T) {
	doc := imageDocument(t, "wide.png", "sized.png") // testdata/test.png, 1000 px wide

	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	src := "![wide](wide.png)\n\n<img src=\"sized.png\" width=\"700\">\n"

	out, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{ImageMaxWidth: 400})
	require.NoError(t, err)
	require.NoError(t, CheckWellFormed(out))

	assert.Contains(t, out, `ac:original-width="1000" ac:original-height="631" ac:custom-width="true" ac:width="400" ac:alt="wide"`)
	assert.Contains(t, out, `ac:width="700"`)

	out, _, err = CompileMarkdown(t.Context(), []byte(src), std, doc, Options{})
	require.NoError(t, err)
	assert.Contains(t, out, `ac:width="1000" ac:alt="wide"`, "without a limit the image keeps its own width")
}

// A diagram reaches the limit through diagramConfig, not the image renderer:
// a d2 SVG, which needs no browser, is displayed at the limit, while its
// original width stays the drawing's own.
func TestImageMaxWidthCapsDiagrams(t *testing.T) {
	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	out, _, err := CompileMarkdown(t.Context(), []byte("```d2\na -> b -> c -> d -> e\n```\n"), std, "test.md",
		Options{Features: []string{"d2"}, D2Output: imageformat.SVG, D2Scale: 1.0, ImageMaxWidth: 10})
	require.NoError(t, err)
	require.NoError(t, CheckWellFormed(out))

	assert.Contains(t, out, `ac:width="10"`)
	assert.NotContains(t, out, `ac:original-width="10"`)
}

// The cap is the author's to set aside only by sizing an image in pixels: a
// height of its own keeps the image as given, since a capped width would no
// longer match it, while a percentage is still a share of a width the cap
// bounds.
func TestImageMaxWidthLeavesAnImageSizedInPixels(t *testing.T) {
	doc := imageDocument(t, "tall.png", "half.png")

	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	src := "<img src=\"tall.png\" height=\"300\">\n\n<img src=\"half.png\" width=\"100%\">\n"

	out, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{ImageMaxWidth: 400})
	require.NoError(t, err)

	assert.Contains(t, out, `ac:width="1000" ac:height="300"`, "a height of its own keeps the image as given")
	assert.Contains(t, out, `ac:width="400"><ri:attachment ri:filename="half.png"`, "a percentage is capped")
}

// An image the document declares with an Attachment header is published by
// the URL of its upload, and capped all the same, by the file's own width.
func TestImageMaxWidthCapsADeclaredAttachment(t *testing.T) {
	doc := imageDocument(t, "wide.png", "small.png")

	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	declared := map[string]string{
		"wide.png":  "/download/attachments/1/wide.png?api=v2",
		"small.png": "/download/attachments/1/small.png?api=v2",
	}
	resolve := func(target string) string { return declared[target] }

	src := "![wide](wide.png)\n\n![small](small.png)\n"

	out, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{ImageMaxWidth: 400, ResolveAttachment: resolve})
	require.NoError(t, err)
	require.NoError(t, CheckWellFormed(out))
	assert.Contains(t, out, `ac:width="400" ac:alt="wide"><ri:url ri:value="/download/attachments/1/wide.png?api=v2"`)

	without, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{ResolveAttachment: resolve})
	require.NoError(t, err)

	wider, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{ImageMaxWidth: 2000, ResolveAttachment: resolve})
	require.NoError(t, err)
	assert.Equal(t, without, wider, "a declared image below the limit is published as it was without one")
}

// A formula is an attached image like any other: capped, with its height
// scaled to keep its shape.
func TestImageMaxWidthCapsFormulas(t *testing.T) {
	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	src := "$$\\sum_{i=0}^{n} x_i + y_i + z_i$$\n"
	options := Options{Features: []string{"math"}, MathOutput: imageformat.SVG}

	plain, _, err := CompileMarkdown(t.Context(), []byte(src), std, "test.md", options)
	require.NoError(t, err)

	options.ImageMaxWidth = 10
	capped, _, err := CompileMarkdown(t.Context(), []byte(src), std, "test.md", options)
	require.NoError(t, err)
	require.NoError(t, CheckWellFormed(capped))

	size := regexp.MustCompile(`ac:original-width="(\d+)" ac:original-height="(\d+)" ac:custom-width="true" ac:width="(\d+)" ac:height="(\d+)"`)
	before := size.FindStringSubmatch(plain)
	after := size.FindStringSubmatch(capped)
	require.NotNil(t, before, plain)
	require.NotNil(t, after, capped)

	assert.Equal(t, before[1:3], after[1:3], "the formula's own size is kept as its original")
	assert.Equal(t, "10", after[3])

	width, _ := strconv.Atoi(before[1])
	height, _ := strconv.Atoi(before[2])
	assert.Equal(t, strconv.Itoa(int(math.Round(float64(height)*10/float64(width)))), after[4])
}

// An image mark reads no size from to publish it, such as an SVG or a WebP,
// has its size read to be capped, and only then.
func TestImageMaxWidthCapsImagesOfOtherFormats(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "wide.svg"),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 300"></svg>`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "narrow.svg"),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="200px" height="100px"></svg>`), 0o600))

	var webp bytes.Buffer
	// A lossless WebP header for a 1000 x 1 image: its size is all that is read.
	webp.WriteString("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\xe7\x03\x00\x00")
	webp.Write(make([]byte, 9))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "wide.webp"), webp.Bytes(), 0o600))

	std, err := stdlib.New(context.Background(), nil)
	require.NoError(t, err)

	doc := filepath.Join(dir, "doc.md")
	src := "![a](wide.svg)\n\n![b](narrow.svg)\n\n![c](wide.webp)\n"

	out, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{ImageMaxWidth: 400})
	require.NoError(t, err)
	require.NoError(t, CheckWellFormed(out))

	assert.Contains(t, out, `ac:original-width="1200" ac:original-height="300" ac:custom-width="true" ac:width="400" ac:alt="a"`)
	assert.Contains(t, out, `ac:original-width="1000" ac:original-height="1" ac:custom-width="true" ac:width="400" ac:alt="c"`)

	without, _, err := CompileMarkdown(t.Context(), []byte(src), std, doc, Options{})
	require.NoError(t, err)
	assert.NotContains(t, without, "ac:width", "without a limit no size is read")

	narrow := regexp.MustCompile(`<ac:image[^>]*ac:alt="b"`)
	assert.Equal(t, narrow.FindString(without), narrow.FindString(out), "an image under the limit is published as it was")
}
