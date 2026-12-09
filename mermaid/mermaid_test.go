package mermaid

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	mermaid "github.com/dreampuf/mermaid.go"
	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/chrome"
	"github.com/kovetskiy/mark/v17/diagram"
	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/internal/diagramtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractMermaidImage(t *testing.T) {
	tests := []struct {
		name     string
		markdown []byte
		scale    float64
		want     attachment.Attachment
		wantErr  assert.ErrorAssertionFunc
	}{
		{"example", []byte("graph TD;\n A-->B;"), 1.0, attachment.Attachment{
			// This is only the PNG Magic Header
			FileBytes: []byte{0x89, 0x50, 0x4e, 0x47, 0xd, 0xa, 0x1a, 0xa},
			Filename:  "example.png",
			Name:      "example",
			Replace:   "example",
			Checksum:  "26296b73c960c25850b37bc9dd77cb24fce1a78db83b37755a25af7f8a48cc96",
			ID:        "",
		},
			assert.NoError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := engine.Render(context.Background(), tt.name, tt.markdown, Options{Scale: tt.scale})
			if !tt.wantErr(t, err, fmt.Sprintf("processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))) {
				return
			}
			assert.Equal(t, tt.want.Filename, got.Filename, "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			// We only test for the header as png changes based on system png library
			assert.Equal(t, tt.want.FileBytes, got.FileBytes[0:8], "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			assert.Equal(t, tt.want.Name, got.Name, "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			assert.Equal(t, tt.want.Replace, got.Replace, "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			assert.Equal(t, tt.want.Checksum, got.Checksum, "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			assert.Equal(t, tt.want.ID, got.ID, "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			gotWidth, widthErr := strconv.ParseInt(got.Width, 10, 64)
			assert.NoError(t, widthErr, "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			assert.Greater(t, gotWidth, int64(0), "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))

			gotHeight, heightErr := strconv.ParseInt(got.Height, 10, 64)
			assert.NoError(t, heightErr, "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
			assert.Greater(t, gotHeight, int64(0), "processMermaidLocally(%v, %v)", tt.name, string(tt.markdown))
		})
	}
}

// A diagram mermaid.js refuses is reported as ErrRenderException, which says the
// page raised an exception rather than that the browser died. The engine is
// therefore kept: before mermaid.go classified its failures, every bad diagram
// in a run tore Chrome down and made the next one pay a relaunch.
func TestInvalidDiagramKeepsEngine(t *testing.T) {
	before, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)

	_, err = engine.Render(context.Background(), "invalid", []byte("this is not a mermaid diagram"), Options{Scale: 1.0})
	require.Error(t, err)
	assert.ErrorIs(t, err, mermaid.ErrRenderException)
	diagramtest.RequireKind(t, err, diagram.Mermaid, "invalid", diagram.KindInvalid)

	after, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)
	assert.Same(t, before, after)
}

// TestPNGBoundsAreMeasuredFromTheDrawing is the arithmetic of the guard, with
// no browser: the SVG states the size the capture is taken at, and the scale
// multiplies it.
func TestPNGBoundsAreMeasuredFromTheDrawing(t *testing.T) {
	svg := `<svg xmlns="http://www.w3.org/2000/svg" width="4000" height="3000" viewBox="0 0 4000 3000"></svg>`

	require.NoError(t, checkPNGBounds(svg, 1))
	require.NoError(t, checkPNGBounds(svg, 2))

	err := checkPNGBounds(svg, 5)
	require.Error(t, err)
	assert.ErrorIs(t, err, chrome.ErrRasterRefused)
	assert.Contains(t, err.Error(), "20000x15000")

	// A size mermaid only states in its viewBox is still a size.
	wide := `<svg xmlns="http://www.w3.org/2000/svg" width="100%" viewBox="0 0 30000 200"></svg>`
	assert.ErrorIs(t, checkPNGBounds(wide, 1), chrome.ErrRasterRefused)
}

// TestPNGBoundsMeasureWhatIsCaptured: the guard measures the SVG, and the
// capture is of the element the SVG becomes, so the two have to be the same
// size or the bound is checked against the wrong picture.
func TestPNGBoundsMeasureWhatIsCaptured(t *testing.T) {
	diagram := "sequenceDiagram\n Alice->>Bob: Hello\n Bob-->>Alice: Hi back"

	svg, err := engine.renderSVG(context.Background(), "measure", diagram, false)
	require.NoError(t, err)

	width, height := extractSVGDimensions(svg)

	png, err := engine.Render(context.Background(), "measure", []byte(diagram), Options{Scale: 1})
	require.NoError(t, err)

	// Within a pixel: the box model is a whole number and the SVG's size need
	// not be, and which way each is rounded is not the question.
	capturedWidth, err := strconv.ParseFloat(png.Width, 64)
	require.NoError(t, err)

	capturedHeight, err := strconv.ParseFloat(png.Height, 64)
	require.NoError(t, err)

	assert.InDelta(t, capturedWidth, width, 1)
	assert.InDelta(t, capturedHeight, height, 1)
}

// TestOversizedPNGIsRefusedAndKeepsEngine:mermaid.go draws and captures in one
// call, so the capture skipped the bound d2 and math are held to, and a large
// diagram at a large scale asked the browser for a screenshot it does not
// survive. Refused before the capture, the browser never sees it, and is kept
// for the next diagram. A small diagram at a large scale is the cheapest way to
// ask for far too much.
func TestOversizedPNGIsRefusedAndKeepsEngine(t *testing.T) {
	before, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)

	_, err = engine.Render(context.Background(), "huge", []byte("graph TD;\n A-->B;"), Options{Scale: 1000})
	require.Error(t, err)
	assert.ErrorIs(t, err, chrome.ErrRasterRefused)
	assert.Contains(t, err.Error(), "lower the scale")
	diagramtest.RequireKind(t, err, diagram.Mermaid, "huge", diagram.KindRefused)

	after, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)
	assert.Same(t, before, after)
}

// TestScaleZeroIsTheDefault: a Config that never set MermaidScale passes zero,
// which reached the browser as a screenshot at scale 0 and waited out the
// whole render timeout. Zero is the default instead: the same picture, under
// the same checksum, as asking for 1.
func TestScaleZeroIsTheDefault(t *testing.T) {
	diagram := []byte("graph TD;\n A-->B;")

	unset, err := engine.Render(context.Background(), "unset", diagram, Options{})
	require.NoError(t, err)

	one, err := engine.Render(context.Background(), "one", diagram, Options{Scale: 1})
	require.NoError(t, err)

	assert.Equal(t, one.Checksum, unset.Checksum)
	assert.Equal(t, one.Width, unset.Width)
}

// TestScaleRefusesWhatIsNotAScale: a negative scale waited out the render
// timeout, and NaN or an infinity could not even be encoded for the browser
// and cost it its life. Refused before anything is drawn, for either output.
func TestScaleRefusesWhatIsNotAScale(t *testing.T) {
	for _, scale := range []float64{-1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		_, err := engine.Render(context.Background(), "png", []byte("graph TD;\n A-->B;"), Options{Scale: scale})
		require.Error(t, err, "a scale of %v is not one", scale)
		assert.Contains(t, err.Error(), "invalid mermaid scale")
		diagramtest.RequireNoFailure(t, err)

		_, err = engine.Render(context.Background(), "svg", []byte("graph TD;\n A-->B;"), Options{Output: imageformat.SVG, Scale: scale})
		require.Error(t, err, "a scale of %v is not one for an SVG either", scale)
		assert.Contains(t, err.Error(), "invalid mermaid scale")
		diagramtest.RequireNoFailure(t, err)
	}
}

// A render that outruns renderTimeout also leaves the engine usable, because
// cancelling it aborts only the commands in flight. Both timeouts are shortened
// here: the context one bounds the wait for a turn on the page, the engine one
// bounds the render itself.
func TestRenderTimeoutKeepsEngine(t *testing.T) {
	before, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)

	original := renderTimeout
	t.Cleanup(func() {
		renderTimeout = original
		before.SetRenderTimeout(original)
	})
	renderTimeout = time.Nanosecond
	before.SetRenderTimeout(time.Nanosecond)

	_, err = engine.Render(context.Background(), "timeout", []byte("graph TD;\n A-->B;"), Options{Scale: 1.0})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	diagramtest.RequireKind(t, err, diagram.Mermaid, "timeout", diagram.KindTimeout)

	renderTimeout = original
	before.SetRenderTimeout(original)

	after, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)
	assert.Same(t, before, after)

	got, err := engine.Render(context.Background(), "after-timeout", []byte("graph TD;\n A-->B;"), Options{Scale: 1.0})
	require.NoError(t, err)
	assert.NotEmpty(t, got.FileBytes)
}

// TestRenderStoppedByTheCallerKeepsEngine: a render whose context the caller
// ended fails with that, and leaves the engine for the next diagram.
func TestRenderStoppedByTheCallerKeepsEngine(t *testing.T) {
	before, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = engine.Render(ctx, "stopped", []byte("graph TD;\n A-->B;"), Options{})
	diagramtest.RequireNoFailure(t, err)
	require.ErrorIs(t, err, context.Canceled)

	after, err := engine.renderers().Get(t.Context())
	require.NoError(t, err)
	assert.Same(t, before, after)
}

func TestRenderRefusesAnUnknownFormat(t *testing.T) {
	_, err := engine.Render(t.Context(), "gif", []byte("graph TD;\n A-->B;"), Options{Output: "gif"})
	require.ErrorContains(t, err, `unknown mermaid output "gif"`)
	diagramtest.RequireNoFailure(t, err)
}

// TestRenderSVG covers the other thing a diagram can be published as:
// the drawing itself rather than a picture of it.
func TestRenderSVG(t *testing.T) {
	got, err := engine.Render(context.Background(), "svgtest", []byte("graph TD;\n A-->B;"), Options{Output: imageformat.SVG, Scale: 1.0})
	require.NoError(t, err)

	assert.Equal(t, "svgtest.svg", got.Filename)
	assert.Equal(t, "svgtest", got.Name)
	assert.Equal(t, "svgtest", got.Replace)
	assert.True(t, hasSVGRoot(string(got.FileBytes)), "the attachment should be an SVG document")

	assertPixelSize(t, got.Width, got.Height)
}

// TestRenderBundledSVG covers --mermaid-bundle: the same SVG, with the
// diagram's own source kept in it, so that what was published can be opened and
// edited again without the document it came from.
func TestRenderBundledSVG(t *testing.T) {
	got, err := engine.Render(context.Background(), "bundletest", []byte("graph TD;\n A-->B;"), Options{Output: imageformat.SVG, Scale: 1.0, Bundle: true})
	require.NoError(t, err)

	assert.Equal(t, "bundletest.svg", got.Filename)
	assert.True(t, hasSVGRoot(string(got.FileBytes)), "the attachment should be an SVG document")

	source, found := descContent(string(got.FileBytes))
	require.True(t, found, "a bundled SVG carries its source in a <desc> element")
	assert.Contains(t, source, "graph TD;")

	assertPixelSize(t, got.Width, got.Height)
}

// TestSVGChecksumsDifferByBundle covers what decides whether a diagram already
// on the page is uploaded again. The same diagram with and without its source
// is two different attachments, so a checksum that could not tell them apart
// would leave the first one in place forever.
func TestSVGChecksumsDifferByBundle(t *testing.T) {
	diagram := []byte("graph TD;\n A-->B;")

	plain, err := engine.Render(context.Background(), "chk", diagram, Options{Output: imageformat.SVG, Scale: 1.0})
	require.NoError(t, err)

	bundled, err := engine.Render(context.Background(), "chk", diagram, Options{Output: imageformat.SVG, Scale: 1.0, Bundle: true})
	require.NoError(t, err)

	assert.NotEqual(t, plain.Checksum, bundled.Checksum)

	// Pinned: the checksum names the attachment already on the page, so a
	// change here re-uploads every published diagram.
	assert.Equal(t, "cd2b2f687d017d6e44abe3222a27b03cfc0483166d1e8ed7cfb099add1d14be4", plain.Checksum)
	assert.Equal(t, "40d8ae24f05331a400b4baf73c216710b7b242e832af91c308e62b3035541cbf", bundled.Checksum)
}

// TestExtractSVGDimensions covers the sizes an SVG can state, and the one it
// cannot: a diagram drawn as width="100%" states no number of pixels at all.
// Read as 100 of them, a wide diagram is laid out as a narrow one, so anything
// that is not an absolute length falls back to the viewBox. mermaid is asked
// not to draw that way any more, but a diagram rendered before that, or by
// anything else, still may.
func TestExtractSVGDimensions(t *testing.T) {
	tests := []struct {
		name   string
		svg    string
		width  float64
		height float64
	}{
		{
			name:   "width and height attributes",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="300" height="200"></svg>`,
			width:  300,
			height: 200,
		},
		{
			name:   "px is a number of pixels like any other",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="450px" height="300px"></svg>`,
			width:  450,
			height: 300,
		},
		{
			// Reported as stated. Rounding happens once, after the scale
			// has been applied, since rounding first would scale a number
			// that had already lost its fraction.
			name:   "a fraction is not rounded here",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="85.4375" height="42.5"></svg>`,
			width:  85.4375,
			height: 42.5,
		},
		{
			name:   "no width or height at all falls back to the viewBox",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 480"></svg>`,
			width:  640,
			height: 480,
		},
		{
			name:   "and so does whichever of the two is missing",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="320" viewBox="0 0 640 480"></svg>`,
			width:  320,
			height: 480,
		},
		{
			name:   "a percentage is not a size",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="100%" height="100%" viewBox="0 0 800 600"></svg>`,
			width:  800,
			height: 600,
		},
		{
			name:   "nor is a length in em",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="20em" height="15em" viewBox="0 0 320 240"></svg>`,
			width:  320,
			height: 240,
		},
		{
			name:   "the viewBox may separate its numbers with commas",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0,0,640,480"></svg>`,
			width:  640,
			height: 480,
		},
		{
			name:   "nothing to go on is reported as nothing",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
			width:  0,
			height: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			width, height := extractSVGDimensions(test.svg)

			assert.InDelta(t, test.width, width, 0.0001)
			assert.InDelta(t, test.height, height, 0.0001)
		})
	}
}

// assertPixelSize asserts that a rendered diagram reported a size the page can
// lay out: whole pixels, and more than none of them.
func assertPixelSize(t *testing.T, width, height string) {
	t.Helper()

	pixels, err := strconv.Atoi(width)
	require.NoError(t, err, "width should be a whole number of pixels")
	assert.Positive(t, pixels)

	pixels, err = strconv.Atoi(height)
	require.NoError(t, err, "height should be a whole number of pixels")
	assert.Positive(t, pixels)
}

// hasSVGRoot reports whether the document's root element is an <svg>, looking
// past a processing instruction or a comment before it.
func hasSVGRoot(document string) bool {
	decoder := xml.NewDecoder(strings.NewReader(document))

	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}

		if element, ok := token.(xml.StartElement); ok {
			return element.Name.Local == "svg"
		}
	}
}

// descContent returns the text of the first <desc> element, whatever namespace
// or attributes it carries.
func descContent(document string) (string, bool) {
	decoder := xml.NewDecoder(strings.NewReader(document))

	for {
		token, err := decoder.Token()
		if err != nil {
			return "", false
		}

		element, ok := token.(xml.StartElement)
		if !ok || element.Name.Local != "desc" {
			continue
		}

		var text strings.Builder

		for {
			inner, err := decoder.Token()
			if err != nil {
				break
			}

			if data, ok := inner.(xml.CharData); ok {
				text.Write(data)
			}

			if end, ok := inner.(xml.EndElement); ok && end.Name.Local == "desc" {
				break
			}
		}

		return text.String(), true
	}
}

// TestSVGStatesItsOwnSizeUncapped covers what mermaid is asked to stop doing.
//
// Left alone it draws a diagram as width="100%" under a max-width style, which
// is a page's answer to a diagram wider than its column. These are not shown on
// a page: they are uploaded and displayed at the size mark asks for, which the
// cap then overrides -- and the file states no size of its own for mark to ask
// with.
func TestSVGStatesItsOwnSizeUncapped(t *testing.T) {
	got, err := engine.Render(context.Background(), "uncapped", []byte("graph TD;\n A-->B;"), Options{Output: imageformat.SVG, Scale: 1.0})
	require.NoError(t, err)

	// The root element, not the whole file: mermaid ships a stylesheet inside
	// the drawing, and a max-width in there styles something the diagram
	// contains rather than capping the diagram itself.
	root := svgRootElement(t, got.FileBytes)
	assert.NotContains(t, root, "max-width",
		"the drawing should carry no cap on how wide it may be shown")
	assert.NotContains(t, root, `width="100%"`,
		"and should state a width of its own instead")
}

// TestSVGIsUncappedForEveryKindOfDiagram is what keeps that true. useMaxWidth is
// set for each kind of diagram separately, so the configuration is built from
// mermaid's own defaults rather than a list written here -- and this fails if a
// mermaid release ever puts a diagram beyond its reach.
func TestSVGIsUncappedForEveryKindOfDiagram(t *testing.T) {
	diagrams := map[string]string{
		"flowchart": "graph TD;\n A-->B;",
		"sequence":  "sequenceDiagram\n Alice->>Bob: Hi",
		"pie":       "pie\n \"a\" : 40\n \"b\" : 60",
		"state":     "stateDiagram-v2\n [*] --> Still",
		"gantt":     "gantt\n title T\n section S\n A task :a1, 2024-01-01, 30d",
	}

	for name, source := range diagrams {
		t.Run(name, func(t *testing.T) {
			got, err := engine.Render(context.Background(), name, []byte(source), Options{Output: imageformat.SVG, Scale: 1.0})
			require.NoError(t, err)

			assert.NotContains(t, svgRootElement(t, got.FileBytes), "max-width")
			assertPixelSize(t, got.Width, got.Height)
		})
	}
}

// TestSVGScaleMultipliesWhatThePageShowsAndNotTheFile covers what the scale
// means for a drawing that is the same at every size: the page shows it larger,
// the file does not change, and neither does the checksum that decides whether
// it is uploaded again.
func TestSVGScaleMultipliesWhatThePageShowsAndNotTheFile(t *testing.T) {
	diagram := []byte("graph TD;\n A-->B;")

	plain, err := engine.Render(context.Background(), "scaled", diagram, Options{Output: imageformat.SVG, Scale: 1.0})
	require.NoError(t, err)

	scaled, err := engine.Render(context.Background(), "scaled", diagram, Options{Output: imageformat.SVG, Scale: 2.0})
	require.NoError(t, err)

	assert.Equal(t, plain.Checksum, scaled.Checksum, "the drawing did not change")
	assert.Equal(t, plain.FileBytes, scaled.FileBytes)

	plainWidth, err := strconv.Atoi(plain.Width)
	require.NoError(t, err)

	scaledWidth, err := strconv.Atoi(scaled.Width)
	require.NoError(t, err)

	// Within a pixel of double, and not exactly double, because the drawing is
	// 85.4375 wide: the scale is applied to that and rounded once, giving 171
	// rather than the 170 that rounding first would have given.
	assert.InDelta(t, plainWidth*2, scaledWidth, 1,
		"the page shows it twice as wide")
	assert.Greater(t, scaledWidth, plainWidth)
}

// TestPNGIsUnaffectedByTheUncapping is the safety condition on all of this. Both
// outputs share one engine and one configuration, and the PNG is a screenshot of
// the same drawing: whatever the cap is worth for an SVG, it must not move a
// picture that people are already publishing.
//
// Rendered both ways and compared, rather than measured against numbers written
// down here. What a diagram comes out as depends on the fonts the machine has,
// so a size that is right on one is wrong on another -- and the question is not
// how large the picture is, it is whether the configuration changed it.
func TestPNGIsUnaffectedByTheUncapping(t *testing.T) {
	diagram := "graph TD;\n A-->B;"

	render := func(t *testing.T, statements []string) ([]byte, *mermaid.BoxModel) {
		t.Helper()

		engine, err := mermaid.NewRenderEngine(context.Background(), statements, chrome.AllocatorOptions()...)
		require.NoError(t, err)

		defer engine.Cancel()

		png, box, err := engine.RenderAsScaledPngContext(context.Background(), diagram, 1.0)
		require.NoError(t, err)

		return png, box
	}

	before, beforeBox := render(t, nil)
	after, afterBox := render(t, []string{uncapDiagramWidth})

	assert.Equal(t, beforeBox.Width, afterBox.Width, "the picture is the width it was")
	assert.Equal(t, beforeBox.Height, afterBox.Height, "and the height")
	assert.Equal(t, before, after, "and the same bytes altogether")
}

// svgRootElement returns the opening <svg ...> tag, which is where a drawing
// states how large it is and how large it may be shown.
func svgRootElement(t *testing.T, document []byte) string {
	t.Helper()

	decoder := xml.NewDecoder(bytes.NewReader(document))

	for {
		token, err := decoder.Token()
		require.NoError(t, err, "the attachment should be a well-formed SVG")

		element, ok := token.(xml.StartElement)
		if !ok {
			continue
		}

		require.Equal(t, "svg", element.Name.Local, "the root element should be an svg")

		var rendered strings.Builder
		for _, attr := range element.Attr {
			fmt.Fprintf(&rendered, " %s=%q", attr.Name.Local, attr.Value)
		}

		return rendered.String()
	}
}

// TestRenderFlattensASlashInTheTitle: the page refers to an attachment
// by its filename with any "/" flattened, so the file has to be uploaded under
// that name too, or a diagram titled Auth/Login is a broken image.
func TestRenderFlattensASlashInTheTitle(t *testing.T) {
	svg, err := engine.Render(context.Background(), "Auth/Login", []byte("graph TD;\n A-->B;"), Options{Output: imageformat.SVG, Scale: 1.0})
	require.NoError(t, err)
	assert.Equal(t, "Auth_Login.svg", svg.Filename)

	png, err := engine.Render(context.Background(), "Auth/Login", []byte("graph TD;\n A-->B;"), Options{Scale: 1.0})
	require.NoError(t, err)
	assert.Equal(t, "Auth_Login.png", png.Filename)
}
