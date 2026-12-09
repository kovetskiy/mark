package mermaid

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
	mermaid "github.com/dreampuf/mermaid.go"
	"github.com/kovetskiy/mark/v17/attachment"
	"github.com/kovetskiy/mark/v17/chrome"
	"github.com/kovetskiy/mark/v17/diagram"
	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/internal/lazy"
	"github.com/kovetskiy/mark/v17/internal/logctx"
	"github.com/kovetskiy/mark/v17/internal/rendercheck"
	"github.com/rs/zerolog"
	"golang.org/x/mod/semver"
	"golang.org/x/net/html"
)

// errClosed is what an Engine answers once it has been closed.
var errClosed = errors.New("the mermaid engine has been closed")

// EngineKind names an engine a diagram can be drawn by.
type EngineKind string

// The engines a diagram can be drawn by.
const (
	// EngineChrome renders in a headless browser, which is what mark has always
	// done and what mermaid.js itself is built for.
	EngineChrome EngineKind = "chrome"

	// EngineMerman shells out to the merman CLI, which lays a diagram out
	// natively and needs no browser at all. Experimental: it is a reimplementation
	// rather than mermaid.js, so a diagram may come out differently or not at
	// all, and the ones it cannot draw are not the ones anybody has written down.
	EngineMerman EngineKind = "merman"
)

// Engine draws a run's diagrams, with the engine kind it was created for. The
// renderer behind it is started by the first diagram, so a run that draws none
// launches nothing, and is shared by every diagram after that.
//
// Whoever creates one closes it. It is safe for concurrent use; a nil Engine
// refuses to draw. The zero value is ready to use, as an EngineChrome.
type Engine struct {
	kind EngineKind

	// logger is the one NewEngineContext's ctx carried, nil for the global
	// one. The renderer starts on the first diagram, under a context of its
	// own that Close cancels, so it is handed the logger from here.
	logger *zerolog.Logger

	once     sync.Once
	renderer *lazy.Lazy[mermaid.Renderer]

	// extraOptions follow mark's own when the browser is launched; for tests.
	extraOptions []chromedp.ExecAllocatorOption
}

// ErrNoEngine is what drawing asks of a nil *Engine: the caller drew a diagram
// without giving it an engine to draw with.
var ErrNoEngine = errors.New("no mermaid engine to render with")

// NewEngine returns an Engine of the kind named, EngineChrome when empty,
// without starting it.
func NewEngine(kind EngineKind) (*Engine, error) {
	return NewEngineContext(context.Background(), kind)
}

// NewEngineContext is NewEngine logging to the zerolog logger ctx carries, as
// does the renderer it starts on the first diagram; NewEngine logs to the
// global one.
func NewEngineContext(ctx context.Context, kind EngineKind) (*Engine, error) {
	if err := CheckEngine(kind); err != nil {
		return nil, err
	}

	switch kind {
	case "":
		kind = EngineChrome

	case EngineMerman:
		logctx.From(ctx).Warn().Msg(
			"the merman render engine is experimental: it is not mermaid.js, " +
				"so a diagram may be drawn differently or not at all",
		)
	}

	return &Engine{kind: kind, logger: logctx.Carried(ctx)}, nil
}

// renderers returns the engine's lazy renderer, making it on first use so that
// the zero Engine works. One set beforehand, as tests do, is kept.
func (e *Engine) renderers() *lazy.Lazy[mermaid.Renderer] {
	e.once.Do(func() {
		if e.renderer == nil {
			e.renderer = lazy.New(e.start, mermaid.Renderer.Cancel, errClosed)
		}
	})

	return e.renderer
}

// CheckEngine refuses an engine kind NewEngine would not know, without making
// an Engine.
func CheckEngine(kind EngineKind) error {
	switch kind {
	case "", EngineChrome, EngineMerman:
		return nil
	default:
		return fmt.Errorf(
			"unknown mermaid engine %q: expected %q or %q", kind, EngineChrome, EngineMerman,
		)
	}
}

// Close shuts the renderer down for good, if one was started, and cancels one
// still starting rather than waiting out its launch. Closing twice, or closing
// nil, is harmless.
func (e *Engine) Close() {
	if e == nil {
		return
	}

	e.renderers().Close()
}

// renderTimeout bounds a single diagram: the wait for any render already
// occupying the engine's one page, plus the render itself.
//
// It replaces mermaid.go's own DefaultRenderTimeout of 30 seconds, which is too
// tight for the CPU-starved CI containers mark runs in.
var renderTimeout = 120 * time.Second

// renderAttempts is how many times one diagram is rendered before giving up.
// A crashed browser is the only failure worth retrying, and only because the
// second attempt runs on a new one: see the crash case in renderPNG.
const renderAttempts = 2

// uncapDiagramWidth stops mermaid.js from drawing a diagram as width="100%"
// under a max-width style, and has it state the size it actually drew instead.
//
// That style is a page's answer to a diagram wider than its column, and a page
// is not where these end up: the drawing is uploaded as an attachment and shown
// at the size mark asks for, which the cap then silently overrides. It also
// leaves the file with no width or height of its own, so the size has to be
// recovered from the viewBox.
//
// useMaxWidth is set for each kind of diagram separately -- twenty-seven of
// them at the time of writing, and more with every mermaid release -- so the
// list is taken from mermaid's own defaults rather than written out here, where
// it would silently go stale.
const uncapDiagramWidth = `mermaid.initialize(Object.assign({startOnLoad: false},
	Object.fromEntries(Object.entries(mermaid.mermaidAPI.defaultConfig)
		.filter(([, section]) => section && typeof section === "object" && "useMaxWidth" in section)
		.map(([name]) => [name, {useMaxWidth: false}]))))`

// startupTimeout bounds getting a browser ready to draw: the launch, which
// chrome.Browser allows 90 seconds for, and loading the bundle, which
// mermaid.go bounds by itself once the browser answers. Nothing bounds the
// launch otherwise, so a browser that starts and then stops responding would
// hold the first diagram until the engine is closed.
var startupTimeout = 90*time.Second + mermaid.DefaultStartupTimeout

// browserEngine is the chrome renderer with the context it was launched under,
// which is released when the renderer is stopped.
type browserEngine struct {
	*mermaid.RenderEngine
	release context.CancelFunc
}

func (b *browserEngine) Cancel() {
	b.RenderEngine.Cancel()
	b.release()
}

// start launches the renderer of e's kind, to live as long as life, which
// Close cancels.
func (e *Engine) start(life context.Context) (mermaid.Renderer, error) {
	if e.logger != nil {
		life = e.logger.WithContext(life)
	}

	if e.kind == EngineMerman {
		return startMerman(life)
	}

	logctx.From(life).Debug().Msg("Setting up Mermaid renderer")

	// The context governs the engine's whole lifetime rather than just its
	// startup, so it deliberately carries no deadline, which would close the
	// browser mid-run. A launch that overruns is cancelled instead.
	ctx, cancel := context.WithCancel(life)
	timer := time.AfterFunc(startupTimeout, cancel)

	// NewRenderEngine prepends chromedp.DefaultExecAllocatorOptions itself, so
	// only the additional options are passed here. Without them Chrome fails to
	// start wherever the sandbox is unavailable -- the same failure the d2
	// renderer hits, since both drive Chrome through chromedp.
	engine, err := mermaid.NewRenderEngine(ctx, []string{uncapDiagramWidth},
		slices.Concat(chrome.AllocatorOptions(), e.extraOptions)...)

	if !timer.Stop() {
		// An engine that finished starting just as the bound passed is on a
		// cancelled context, so it is stopped rather than handed out.
		if err == nil {
			engine.Cancel()
		}

		return nil, fmt.Errorf(
			"the browser for mermaid diagrams did not finish starting within %s, "+
				"which usually means the machine is too loaded or too small to run it",
			startupTimeout,
		)
	}

	if err != nil {
		cancel()

		return nil, err
	}

	engine.SetRenderTimeout(renderTimeout)

	// Without this a crash is only ever seen as whatever the in-flight render
	// happened to fail with, and one that happens between diagrams is invisible
	// until the next diagram fails. The handler runs on the engine's event
	// goroutine, so it may only log: calling back into the engine from there
	// deadlocks.
	//
	// Chrome's own, and not on the Renderer interface: merman starts no browser,
	// so it has nothing that can crash between diagrams.
	engine.SetTargetCrashedHandler(func(err error) {
		logctx.From(life).Error().Err(err).Msg("Chrome crashed while rendering Mermaid diagrams")
	})

	return &browserEngine{RenderEngine: engine, release: cancel}, nil
}

// minimumMermanVersion is merman-version.txt as the binary carries it. Read
// through MinimumMermanVersion, which is the same thing without the newline.
//
//go:embed merman-version.txt
var minimumMermanVersion string

// MinimumMermanVersion is the oldest merman mark will draw with.
//
// There is a floor at all because merman has changed how its operations work
// across a release boundary, and a binary from before that answers the
// capability probe perfectly well and then lays diagrams out differently. That
// is the failure worth catching early: a diagram that is wrong is harder to
// notice than one that does not appear.
//
// Read from merman-version.txt, which the Dockerfile and the CI workflow read
// too, so that raising it is one edit. One version written down three times is
// one that will be updated twice -- the image would install a merman the code
// then refuses, and the failure would be a published diagram rather than a
// build that stopped.
var MinimumMermanVersion = strings.TrimSpace(minimumMermanVersion)

// checkMermanVersion refuses a binary older than mark can rely on.
//
// A version merman reports in a shape semver cannot read is let through with a
// word rather than refused: it is more likely a build of its own than an old
// release, and refusing to publish over a version string nobody can parse would
// be the wrong way round.
func checkMermanVersion(ctx context.Context, version string) error {
	if version == "" {
		logctx.From(ctx).Warn().Msg("merman did not say which version it is; drawing with it anyway")

		return nil
	}

	reported := "v" + strings.TrimPrefix(version, "v")
	if !semver.IsValid(reported) {
		logctx.From(ctx).Warn().Msgf("merman reports version %q, which is not a version mark can compare; drawing with it anyway", version)

		return nil
	}

	if semver.Compare(reported, "v"+MinimumMermanVersion) < 0 {
		return fmt.Errorf(
			"merman %s is older than %s, which is the oldest mark draws with; upgrade it or use --mermaid-engine=chrome",
			version, MinimumMermanVersion,
		)
	}

	return nil
}

// startMerman builds the CLI-backed engine, to live as long as life.
//
// The binary is looked for and asked what it is while the engine is being
// built, so a merman that is missing or too old is reported here -- naming the
// setting that asked for it -- rather than as a diagram that would not draw.
func startMerman(life context.Context) (mermaid.Renderer, error) {
	logctx.From(life).Debug().Msg("Setting up Mermaid renderer (merman)")

	engine, err := mermaid.NewMermanEngine(life)
	if err != nil {
		return nil, fmt.Errorf(
			"unable to start the merman render engine asked for by --mermaid-engine: %w", err,
		)
	}

	if err := checkMermanVersion(life, engine.Version()); err != nil {
		engine.Cancel()

		return nil, err
	}

	logctx.From(life).Debug().Msgf("merman %s, drawing mermaid %s", engine.Version(), engine.MermaidVersion())

	engine.SetRenderTimeout(renderTimeout)

	return engine, nil
}

// render runs one diagram through e's engine, deciding from mermaid.go's
// sentinel errors whether the engine survived the failure and whether another
// attempt is worth making. What to render with it is left to the caller, since
// a PNG and an SVG differ in nothing else.
//
// Unlike chrome.Browser, which discards its browser on any failed render, the
// engine is kept when the render is cancelled or times out, since that aborts
// only the render's own commands, and when the diagram is at fault. It is
// discarded on a crash, or on a failure nothing explains.
//
// A failure is a *diagram.Error of the kind its case knows it to be.
func (e *Engine) render(ctx context.Context, title string, once func(ctx context.Context, engine mermaid.Renderer) error) error {
	// Before an engine is started, which launches a browser.
	if ctx.Err() != nil {
		return fmt.Errorf("mermaid rendering stopped: %w", context.Cause(ctx))
	}

	if e == nil {
		return diagram.Wrap(ctx, diagram.Mermaid, title, diagram.KindEngine, ErrNoEngine)
	}

	for attempt := 1; ; attempt++ {
		engine, err := e.renderers().Get(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("mermaid rendering stopped: %w", err)
			}

			return diagram.Wrap(ctx, diagram.Mermaid, title, diagram.KindEngine, err)
		}

		// The context bounds the wait for a turn on the engine's page as well as
		// the render, which the engine's own timeout does not: that clock only
		// starts once the render begins.
		renderCtx, cancel := context.WithTimeout(ctx, renderTimeout)
		err = once(renderCtx, engine)
		cancel()

		kind, known := chrome.FailureKind(err)

		switch {
		case err == nil:
			return nil

		case ctx.Err() != nil:
			// The caller stopped the render, which aborts only its in-flight
			// commands, so the engine is kept, as it is after a timeout.
			return fmt.Errorf("mermaid rendering stopped: %w", err)

		case errors.Is(err, mermaid.ErrTargetCrashed), errors.Is(err, mermaid.ErrEngineClosed):
			// Every later render on this engine fails the same way, so it is
			// closed here and the next attempt gets a fresh browser. This is the
			// one failure a retry can fix.
			err = e.renderers().Discard(engine, err)
			if errors.Is(err, errClosed) || attempt >= renderAttempts {
				return diagram.Wrap(ctx, diagram.Mermaid, title, diagram.KindEngine, err)
			}
			logctx.From(ctx).Warn().Err(err).Msgf("Mermaid render engine died on %q, retrying with a new browser", title)

		case known && kind == diagram.KindRefused:
			// Refused before the capture was asked for, so the browser never saw
			// it and is kept; the same diagram would be refused again.
			return diagram.Wrap(ctx, diagram.Mermaid, title, kind, err)

		case errors.Is(err, mermaid.ErrRenderException):
			// The diagram is what failed, so the engine is still good and a
			// retry would fail identically. mermaid.go keeps chrome's
			// *runtime.ExceptionDetails in the chain, so the message already
			// names the mermaid parse error.
			return diagram.Wrap(ctx, diagram.Mermaid, title, diagram.KindInvalid,
				fmt.Errorf("invalid mermaid diagram: %w", err))

		case errors.Is(err, context.DeadlineExceeded):
			// Cancelling a render only aborts its in-flight commands, so the
			// engine stays usable and is kept for the next diagram. Retrying is
			// not worth another renderTimeout on a diagram that has already
			// shown it does not settle. ctx has not ended, so the deadline is
			// this diagram's own.
			return diagram.Wrap(ctx, diagram.Mermaid, title, diagram.KindTimeout,
				fmt.Errorf("mermaid rendering timed out after %v: %w", renderTimeout, err))

		default:
			// An unclassified failure says nothing about whether the browser
			// survived it, so it is discarded: starting the next diagram over is
			// cheap next to producing a page with a diagram missing from it.
			return diagram.Wrap(ctx, diagram.Mermaid, title, diagram.KindEngine, e.renderers().Discard(engine, err))
		}
	}
}

func (e *Engine) renderPNG(ctx context.Context, title, source string, scale float64) ([]byte, *mermaid.BoxModel, error) {
	var (
		pngBytes []byte
		boxModel *mermaid.BoxModel
	)

	err := e.render(ctx, title, func(ctx context.Context, engine mermaid.Renderer) error {
		// Measured before it is captured, as chrome.Browser.PNGFromSVG does for d2 and
		// math: a diagram's size comes from the document and is then multiplied
		// by the scale, so a large diagram at a large scale asks the browser for
		// a gigapixel screenshot, which it does not survive. mermaid.go draws
		// and captures in one call with no measuring step between them, so the
		// diagram is drawn as an SVG first to learn its size -- a second layout
		// of the same diagram in a page that is already loaded, which is cheap
		// next to losing the browser.
		//
		// Only for the browser engine: merman draws a PNG without one, so there
		// is no browser for the capture to take down.
		if _, inBrowser := engine.(*browserEngine); inBrowser {
			svg, err := engine.RenderContext(ctx, source)
			if err != nil {
				return err
			}

			if err := checkPNGBounds(svg, scale); err != nil {
				return err
			}

			// A label's <img> that the browser could not load is drawn as
			// nothing, which would publish the picture without it.
			if url := remoteLabelImage(svg); url != "" {
				return remoteImageError(url,
					"so a PNG would be published without it; "+
						"give the image as a data: URL, or publish the diagram with --mermaid-output=svg",
					nil)
			}
		}

		var err error
		pngBytes, boxModel, err = engine.RenderAsScaledPngContext(ctx, source, scale)

		return err
	})

	return pngBytes, boxModel, explainRemoteImage(ctx, title, source, err)
}

// renderSVG renders one diagram as the SVG the browser drew, rather than a
// picture of it. bundle keeps the diagram's own source in the SVG's <desc>
// element, which is what makes the drawing editable again from the attachment.
func (e *Engine) renderSVG(ctx context.Context, title, source string, bundle bool) (string, error) {
	var svg string

	err := e.render(ctx, title, func(ctx context.Context, engine mermaid.Renderer) error {
		var err error
		if bundle {
			svg, err = engine.RenderContext(ctx, source, mermaid.WithBundle())
		} else {
			svg, err = engine.RenderContext(ctx, source)
		}

		return err
	})

	return svg, explainRemoteImage(ctx, title, source, err)
}

// remoteImageShape finds the URL an image shape names with img:.
var remoteImageShape = regexp.MustCompile(`(?i)\bimg\s*:\s*["']?(https?://[^"'\s>]+)`)

// remoteLabelImage is the first http or https URL an <img> in the drawing
// loads, or "". The drawing is read as markup, so a label that only says
// "src=https://..." as text is not taken for one.
func remoteLabelImage(svg string) string {
	tokenizer := html.NewTokenizer(strings.NewReader(svg))

	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return ""

		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttributes := tokenizer.TagName()
			if !strings.EqualFold(string(name), "img") {
				continue
			}

			for hasAttributes {
				var key, value []byte

				key, value, hasAttributes = tokenizer.TagAttr()

				src := strings.TrimSpace(string(value))
				lower := strings.ToLower(src)
				if strings.EqualFold(string(key), "src") &&
					(strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) {
					return src
				}
			}
		}
	}
}

// remoteImageError names the image a diagram could not draw and why, with
// advice on what to do instead, wrapping cause when there is one.
func remoteImageError(url, advice string, cause error) error {
	if cause == nil {
		return fmt.Errorf("the diagram shows the image at %s, and %w, %s", url, chrome.ErrNetworkUnavailable, advice)
	}

	return fmt.Errorf("the diagram shows the image at %s, and %w; %s: %w", url, chrome.ErrNetworkUnavailable, advice, cause)
}

// explainRemoteImage says why a diagram naming a remote image failed to draw.
// mermaid.js reports an image shape whose image did not load only as an
// EncodingError, one that "cannot be decoded", which looks like an invalid
// diagram.
func explainRemoteImage(ctx context.Context, title, source string, err error) error {
	var failed *diagram.Error
	if !errors.As(err, &failed) || !errors.Is(err, mermaid.ErrRenderException) ||
		!strings.Contains(err.Error(), "EncodingError") {
		return err
	}

	match := remoteImageShape.FindStringSubmatch(source)
	if match == nil {
		return err
	}

	return diagram.Wrap(ctx, diagram.Mermaid, title, diagram.KindRefused,
		remoteImageError(match[1], "give the image as a data: URL instead", failed.Err))
}

// checkPNGBounds refuses a diagram whose PNG at scale would be larger than a
// browser can capture. svg is the same diagram drawn as a vector, whose own
// width and height are the size the capture is taken at before scale.
func checkPNGBounds(svg string, scale float64) error {
	width, height := extractSVGDimensions(svg)

	return chrome.CheckRasterBounds(width, height, scale)
}

// defaultScale is what a diagram is drawn at when the caller never set a
// scale: the same size as the one --mermaid-scale defaults to.
const defaultScale = 1.0

// Options say how Render draws a diagram.
type Options struct {
	// Output is imageformat.PNG, the default when empty, or imageformat.SVG.
	Output imageformat.Format

	// Scale multiplies a PNG's pixels, or the size the page displays an SVG
	// at, leaving the file itself alone. Zero is the default.
	Scale float64

	// Bundle keeps an SVG diagram's source inside it, in its <desc> element,
	// so that what was published can be opened and edited again without the
	// document it came from. A PNG ignores it.
	Bundle bool
}

// Render draws a diagram as an attachment named after title, or after its
// checksum when title is empty. An SVG is one file at every zoom, and text
// that stays text. A diagram that fails is a *diagram.Error.
func (e *Engine) Render(ctx context.Context, title string, source []byte, options Options) (attachment.Attachment, error) {
	switch options.Output {
	case imageformat.PNG, "":
		return e.renderPNGAttachment(ctx, title, source, options.Scale)
	case imageformat.SVG:
		return e.renderSVGAttachment(ctx, title, source, options.Bundle, options.Scale)
	default:
		return attachment.Attachment{}, fmt.Errorf("unknown mermaid output %q: expected png or svg", options.Output)
	}
}

func (e *Engine) renderPNGAttachment(ctx context.Context, title string, mermaidDiagram []byte, scale float64) (attachment.Attachment, error) {
	logctx.From(ctx).Debug().Msgf("Rendering: %q", title)

	scale, err := rendercheck.ScaleOrDefault("mermaid", scale, defaultScale)
	if err != nil {
		return attachment.Attachment{}, err
	}

	pngBytes, boxModel, err := e.renderPNG(ctx, title, string(mermaidDiagram), scale)
	if err != nil {
		return attachment.Attachment{}, err
	}

	scaleAsBytes := make([]byte, 8)

	binary.LittleEndian.PutUint64(scaleAsBytes, math.Float64bits(scale))

	mermaidBytes := slices.Concat(mermaidDiagram, scaleAsBytes)

	checkSum, err := attachment.GetChecksum(bytes.NewReader(mermaidBytes))
	logctx.From(ctx).Debug().Msgf("Checksum: %q -> %s", title, checkSum)

	if err != nil {
		return attachment.Attachment{}, err
	}
	if title == "" {
		title = checkSum
	}

	fileName := attachment.FlattenFilename(title) + ".png"

	return attachment.Attachment{
		ID:        "",
		Name:      title,
		Filename:  fileName,
		FileBytes: pngBytes,
		Checksum:  checkSum,
		Replace:   title,
		Width:     strconv.FormatInt(boxModel.Width, 10),
		Height:    strconv.FormatInt(boxModel.Height, 10),
	}, nil
}

func (e *Engine) renderSVGAttachment(ctx context.Context, title string, mermaidDiagram []byte, bundle bool, scale float64) (attachment.Attachment, error) {
	logctx.From(ctx).Debug().Msgf("Rendering SVG (bundle=%v): %q", bundle, title)

	scale, err := rendercheck.ScaleOrDefault("mermaid", scale, defaultScale)
	if err != nil {
		return attachment.Attachment{}, err
	}

	svg, err := e.renderSVG(ctx, title, string(mermaidDiagram), bundle)
	if err != nil {
		return attachment.Attachment{}, err
	}

	// The flag goes into the checksum for the same reason the scale does on the
	// PNG side: the same diagram published with and without its source is two
	// different attachments, and a checksum taken over the diagram alone would
	// call the second one unchanged and leave the first in place.
	checksumInput := slices.Concat(mermaidDiagram, []byte{boolByte(bundle)})

	checkSum, err := attachment.GetChecksum(bytes.NewReader(checksumInput))
	logctx.From(ctx).Debug().Msgf("Checksum: %q -> %s", title, checkSum)

	if err != nil {
		return attachment.Attachment{}, err
	}

	if title == "" {
		title = checkSum
	}

	// The scale multiplies the size the page shows the diagram at, not anything
	// in the file: an SVG is the same drawing however large it is displayed,
	// which is why the scale is no part of the checksum above.
	width, height := extractSVGDimensions(svg)
	width *= scale
	height *= scale

	return attachment.Attachment{
		ID:        "",
		Name:      title,
		Filename:  attachment.FlattenFilename(title) + ".svg",
		FileBytes: []byte(svg),
		Checksum:  checkSum,
		Replace:   title,
		Width:     pixels(width),
		Height:    pixels(height),
	}, nil
}

func boolByte(b bool) byte {
	if b {
		return 1
	}

	return 0
}

// extractSVGDimensions reports the size of a rendered diagram in pixels, which
// is what decides its alignment and display width on the page.
//
// The root element's width and height are preferred, and the viewBox is the
// fallback for either of them -- mermaid draws a diagram wide enough to need
// one as width="100%", which is not a number of pixels and would otherwise be
// read as 100 of them, laying out a wide diagram as a narrow one.
func extractSVGDimensions(svg string) (width, height float64) {
	var attrWidth, attrHeight, attrViewBox string

	decoder := xml.NewDecoder(strings.NewReader(svg))

	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}

		element, ok := token.(xml.StartElement)
		if !ok || element.Name.Local != "svg" {
			continue
		}

		for _, attr := range element.Attr {
			switch attr.Name.Local {
			case "width":
				attrWidth = attr.Value
			case "height":
				attrHeight = attr.Value
			case "viewBox":
				attrViewBox = attr.Value
			}
		}

		break
	}

	width = absoluteLength(attrWidth)
	height = absoluteLength(attrHeight)

	// "minX minY width height", separated by whitespace or commas. Kept as the
	// fallback even though mermaid now states a width and a height of its own:
	// a diagram rendered before that, or by anything else, still may not.
	if (width == 0 || height == 0) && attrViewBox != "" {
		fields := strings.Fields(strings.ReplaceAll(attrViewBox, ",", " "))
		if len(fields) == 4 {
			if width == 0 {
				width = absoluteLength(fields[2])
			}

			if height == 0 {
				height = absoluteLength(fields[3])
			}
		}
	}

	return width, height
}

// absoluteLength reads a length that is a number of pixels -- bare, or written
// with px -- and returns it rounded, or "" for anything else. A relative unit
// (%, em, rem, vw, vh) is not a size on its own, so it is reported as unknown
// rather than as the number in front of it.
func absoluteLength(value string) float64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}

	if suffix := strings.TrimSuffix(value, "px"); suffix != value {
		value = strings.TrimSpace(suffix)
	} else if last := value[len(value)-1]; last < '0' || last > '9' {
		return 0
	}

	length, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(length) || math.IsInf(length, 0) {
		return 0
	}

	return length
}

// pixels renders a length as the whole number of them an attachment is measured
// in, or "" for a length that was never known. Rounded once, after the scale
// has been applied, since rounding before it would scale a number that had
// already lost the fraction.
func pixels(length float64) string {
	if length == 0 {
		return ""
	}

	return strconv.Itoa(int(math.Round(length)))
}
