# AGENTS.md

Guidance for AI coding agents (and new human contributors) working in this repository.

`mark` reads Markdown and writes **Confluence storage format** — an XML dialect, not
HTML. Most of the subtle bugs in this project's history come from forgetting that. Read
the Invariants section before changing anything under `renderer/`, `transformer/`,
`parser/`, `internal/syntax/`, `macro/`, `includes/`, or `stdlib/`.

## Build, test, lint

```shell
make build                 # -> ./mark  (CGO_ENABLED=0, ./cmd/mark)
make test                  # go test -race -coverprofile=profile.cov ./... -v
go test ./... -count=1     # faster loop
golangci-lint run ./...    # config in .golangci.yml; CI runs this
markdownlint-cli2          # config in .markdownlint-cli2.jsonc; CI runs this on *.md
```

Go 1.27. The module path is `github.com/kovetskiy/mark/v17` — the major version is part
of the path, so a major bump means rewriting every internal import.

`d2`, `mermaid`, `math` and `chrome` tests launch headless Chrome and take a few seconds
each. A full `go test ./...` is nonetheless dominated by the root package's end-to-end
tests, which take minutes. There is currently no `-short` skip.

## Layout

| path | role |
| --- | --- |
| `cmd/mark` | thin `main`; flag wiring lives in `util/` |
| `util/` | the command line (`Run`), flags, config file/env sourcing, credential resolution |
| `mark.go` | orchestration: `Run` (glob → loop), `Publisher` for a library caller's files, and `publishRun.processFile`, the whole per-file pipeline both share; its concerns sit beside it in `tracking.go` (`--track-pages`), `orphans.go`, `changes.go` (`--changes-only`, `--no-overwrite`), `attachments.go` (upload and dry-run preview), `links.go`, `titles.go`, `runtitles.go` and `export.go` |
| `metadata/` | `<!-- Header: -->` comments and YAML front matter → `Meta` |
| `page/` | ancestry/folder resolution, relative-link rewriting, relocation, and the `--parents-from-path` hierarchy with its directory titles |
| `confluence/` | REST client (v1 `/rest/api` + v2 `/api/v2`) on `net/http` (`client.go`), page cache, page restrictions, label sync, page URLs and tiny links |
| `attachment/` | the `Attachment` type, checksums, upload names, local resolution and path containment (one boundary, `Boundary.dirs`, that the check decides by and `Root.ReadReference` and attachment reads open files through, each under an `os.Root`, or checked after a plain open where a directory on the way can be entered but not listed), link rewriting; no Confluence client (uploading is `attachments.go` in the root package) |
| `comments/` | `--preserve-comments`: re-places the page's inline-comment markers in the new body |
| `fingerprint/` | the `--changes-only` content fingerprint, and the tag that carries it in a page's version message |
| `markdown/` | goldmark assembly; `CompileMarkdown` is the entry point and `Options` its rendering options (diagram output and scale, features, image alignment, include path, link and attachment resolution), with the `chrome.Browser` and `mermaid.Engine` diagrams are drawn in, which its creator supplies and closes: without them mermaid diagrams, and d2 diagrams and formulas published as PNG, fail to render |
| `parser/` | goldmark inline/block parsers (`<ac:*/>` tags, mentions, dates) |
| `transformer/` | goldmark AST transformers (macros, includes, GH alerts, details, layout, `<img>`) |
| `math/` | LaTeX → image for the `math` feature; PNG through `chrome/`, or SVG with no browser |
| `chrome/` | `Browser`, a run's headless browser, its options, and SVG → PNG for `d2/` and `math/` |
| `diagram/` | `Error`/`Kind`, why a diagram or formula failed; imports nothing of mark's |
| `imageformat/` | `Format`, the png or svg a d2 diagram, a mermaid diagram or a formula is published as, and `Parse`, the one reading of the `--X-output` flags; imports nothing of mark's |
| `renderer/` | goldmark node renderers → storage format; the diagram and math renderers take their slice of `markdown.Options` as `DiagramConfig` and `MathConfig`, since `markdown` imports `renderer` |
| `export/` | the other direction, for `mark export`: storage format → Markdown, and a page with its headers and attachments → a file, or with `--format okf` an Open Knowledge Format concept, and a tree a bundle (`okf.go`) |
| `doctor/` | `mark doctor`: the login, platform and per-space permission checks |
| `manifest/` | the `--track-pages` record of which page each source file publishes to, kept in Confluence |
| `header/` | the `--page-header` template placed at the top of every published page |
| `report/` | what a run did, for `--output-format` and the run's summary, and the `--on-orphan` actions |
| `stdlib/` | the `text/template` set that emits all `<ac:*>` markup |
| `docs/` | the user reference, one page per topic; `README.md` keeps the overview, installation and command-line usage |
| `internal/admonitiongen` | generated documents around MkDocs admonitions, for the tests that hold the admonition parser's closing runs to the blocks goldmark parses around them |
| `internal/fspath` | `ResolveDeepest`, a path with symlinks resolved as deep as it exists; `Reference`, the path a document reaches by naming a file; `Absolute` and `ResolveAbsolute`, a path made absolute without cleaning it, so a `..` is taken from a link's target as an open takes it; `Within`, a path relative to a root it is under; `WithinSame`, `Within` or else by the identity of a directory above the path, and `WithinAny`, the first of several roots that holds a path, by name before identity; and `Under`, `Within` tried again on resolved paths: so attachment and staged-root containment compare paths the way the files they name compare |
| `internal/diagramtest` | `RequireKind` and `RequireNoFailure`, what a test asserts of a `*diagram.Error` |
| `internal/globpattern` | the glob syntax test and escaping shared by `Run`'s checks, the orphan handling and the page manifest's patterns |
| `internal/goldmarktest` | a goldmark parser and renderer built together, for tests |
| `internal/htmlblock` | an HTML block's lines without its closing line, as goldmark v1 gave them |
| `internal/lazy` | the start-on-first-use, discard and close of a run's browser and mermaid engine; Close cancels a start in flight |
| `internal/logctx` | `From`, the zerolog logger a context carries or else the global one, and `Tracing`, whether it logs at trace |
| `internal/mdsource` | the raw Markdown before goldmark: where the code is, `<!-- ac:ignore -->` regions, CRLF and BOM normalisation |
| `internal/rendercheck` | the rendering settings' rules (scales, image alignment, feature names) that `mark.Config` validation and the publish flag checks share |
| `internal/syntax` | what publishing and export must read alike: heading ids and attribute blocks, anchor keys, the `page#anchor` split, code block info strings and language aliases, admonition markers, the elements whose text is literal |

Pipeline in `publishRun.processFile`: read → normalise CRLF → extract metadata → resolve relative
links → resolve restricted users and groups → resolve/create page + ancestry → tighten
restrictions → resolve attachments → `CompileMarkdown` → resolve inline attachments →
wrap in `ac:layout` → optionally merge inline comments → update page → apply final
restrictions → sync labels.

The command line is a root command carrying the global flags (config file,
connection and credentials, logging) and one command per job: `publish`,
`export`, `doctor`, and `page`, whose subcommands (`util/page.go`, `page/operations.go`,
`page/tree.go`) act on pages in Confluence and never on the `--track-pages`
record.
A new flag goes in `globalFlags` only if every command needs it; otherwise it
belongs to its command. Every flag reads the TOML file through a `configFile`
source (`util/config.go`), parsed once a run. The root's own action only
refuses: `mark` alone, or an unknown command; a publish flag written before
`publish` is refused naming its command (`publishFlagHint`). The root's flags
are resolved as it is parsed, before `mark publish --config X` names X, so
their file and environment sources are held until a command's action settles
them (`configFile.hold`). `IsSet` cannot tell the command line from a source,
so `trackSources` lets `fromCommandLine` do it for the flags of every command
without subcommands (so not the root's); where two settings exclude each other, `commandLineFirst` lets
one given on the command line set aside one from the environment or the file,
as export's page flags and the two `--title-from-*` do.
`util/command_test.go` fails when the help blocks in
`README.md` drift from the binary;
`go test ./util -run TestREADMEUsageMatchesHelp -args -update-readme` rewrites
them.

`export/` is held to publishing: `export/roundtrip_test.go` exports every
`testdata/*.html` fixture, compiles the Markdown that comes out, and requires
the storage format it started from. A renderer change that alters what mark
publishes for a construct export writes as Markdown shows up there as well as
in the golden tests.

## Invariants

**1. Output must be well-formed XML.** Confluence rejects the whole page with
`BadRequestException` if it is not. Unbalanced tags, stray `&`, or an unescaped quote in
an attribute break the entire upload, not just one element.

**2. Escape through the `stdlib` template funcs, never by hand.**

- `xmlesc` — any interpolated text or attribute value.
- `cdata` — any text placed inside `<![CDATA[...]]>`; it splits an embedded `]]>` across
  two CDATA sections, which is the only legal way to escape it.
- `convertAttachment` — values destined for `ri:filename`; cleans the path (`./x` is `x`),
  slash-flattens *and* escapes.

All three also replace the characters XML 1.0 has no spelling for — most C0 controls,
U+FFFE/U+FFFF, bytes that are not UTF-8 — with U+FFFD; Go code that builds markup itself
calls the same `stdlib.XMLEscape` and `stdlib.CDATA`. Text goldmark writes itself, and raw
HTML, never passes through them, so `CompileMarkdown` finishes with one pass over the
whole body that does the same, numeric references such as `&#27;` included.

Titles, filenames, and `ri:content-title` have each caused a malformed-XML bug in the
past. If you add a template that interpolates user-controlled text, pipe it through one
of these.

**3. Macros and includes are expanded *before* goldmark parses.** Macro bodies routinely
contain raw `<ac:...>` XML that goldmark would escape or mangle — particularly inside
table cells. `macro.ExtractMacros` and `includes.ProcessIncludes` run on the raw bytes in
`CompileMarkdown` before the converter is built. Do not move this work into an AST
transformer without understanding why it was moved out of one. The include and macro
transformers that pick up what that pass left read a directive from one raw HTML node,
and apply a macro to one piece of text: text joined across nodes loses what stood
between the pieces, and is not what the author wrote.

**4. Parsers and transformers run by priority; renderers have none, and the last one
registered for a node kind wins.** mark is on goldmark v2.

- *Inline/block parsers and AST transformers*: `util.Prioritized`, and a **smaller**
  number is tried, or runs, **first**. `ConfluenceTagParser` uses `199` to run before
  goldmark's own link parser at `200`, so that `<ac:*/>` tags are not parsed as links.
  It also reads an `ac:parameter` (and `ac:default-parameter`, `ac:task-id`,
  `ac:task-status`) through to its closing tag and appends the text between them to the
  parent itself, escaped, so that no inline parser sees it: a parameter is a string, not
  Markdown. Each tag is still a node of its own.
  `util.Prioritized` is generic: give it the interface type,
  `util.Prioritized[parser.ASTTransformer](...)`, when the constructor returns a pointer.
- *Node renderers*: goldmark v2 keeps one renderer per node kind. `html.New` puts its own
  CommonMark renderers in first and then applies each `html.Extension` in the order it was
  given, each overwriting the kinds it names. Every renderer in `renderer/` is an
  `html.Extension`; `ConfluenceExtension.RendererOptions` collects them, in order, and is
  given to `html.New` after goldmark's table and strikethrough renderers, so mark's are
  the ones left standing. Of two of mark's for one kind, the later wins.
- Two ways to get this wrong. `html.WithNodeRenderers` passed straight to `html.New` is
  applied *before* the CommonMark extension, which then overwrites it. And an extension
  cannot hand goldmark further extensions: a `parser.WithExtensions` or
  `html.WithExtensions` returned from `ParserOptions`/`RendererOptions` is silently never
  run, which is why the emoji parser's options and the renderers' are inlined there.
- goldmark's own footnote, task list and definition list HTML renderers are not
  registered: the footnote one writes the notes from a decorator on the document, and
  the task list one replaces the paragraph renderer. Fenced and indented code blocks
  are one kind in v2; the fenced renderer is a `NodeRendererDecorator` over whatever
  renders `ast.KindCodeBlock`.

Getting this wrong silently produces the default rendering, with no error anywhere.

`transformer.ShapeTransformers()` (priorities `1`--`3`, and `999`) give the tree the
shape goldmark v1's parser built and everything here was written against: tight
paragraphs as `transformer.TextBlock`, and the footnotes gathered into a
`transformer.FootnoteList` at the end with backlinks. `transformer.String` stands in for
v1's `ast.String`, and `transformer.NewHTMLRenderer` renders it and `TextBlock` the way
v1 did. `ConfluenceExtension` registers them. A task's status is read straight off the list
item with `extension.TaskStatusOf`; there is no checkbox node. goldmark v2 also
keeps text as a `text.Value`: `Str(source)` is the text as written, which is what this
code reads, and `Value(source)` the decoded text.

**5. AST transformers cannot return errors.** goldmark's `ASTTransformer` interface has no
error return, so `transformer.PipelineTransformer` accumulates errors internally and
`CompileMarkdown` retrieves them with `Pipeline.GetError()` after rendering. A transformer
that fails silently without recording into the pipeline will produce a wrong page and a
zero exit code.

**6. Attachment checksums are content-addressed, but rendered ones are source-addressed.**
Checksums live in the remote attachment's comment behind `attachment.AttachmentChecksumPrefix`
(`mark:checksum:` followed by a space).
Mermaid attachments and d2 PNGs set `Checksum` from the *diagram source* (plus the scale
and the files it imports for a d2 PNG, the drawing that carries a remote image a d2 PNG
fetched, and the bundle flag for a mermaid SVG), not the rendered bytes, because Chrome's
output is not byte-stable across environments; `math/` does the same with the formula,
plus the format and — for a PNG — the scale, since anything that changes the bytes has to
change the name or the page keeps the attachment it had. The exception is a d2 SVG, whose
checksum is taken over the rendered, bundled drawing (`renderSVGAttachment` in `d2/d2.go`): an
image it inlines can change without the source changing, and d2's SVG output is
deterministic.
`classifyAttachments` (`attachments.go`), which both the upload and the dry run go
through, skips checksum computation when `Checksum` is already set — preserve
that.

**7. `--features` replaces the defaults, it does not add to them.** Defaults are
`mermaid,mention`, and `none` switches every optional feature off. `markdown/features.go`
is the one list: `KnownFeatures()` and `DefaultFeatures()` there feed the `--features` flag,
its usage string and the check of its names, `rendercheck.Features`, which `util/flags.go`
and `RenderingConfig.validate` both apply. A nil `Rendering.Features` is no optional
feature, not the defaults. When adding a feature: name it in
`knownFeatures`; if it touches goldmark, register its parser options and renderer in
`markdownFeatures` and place it in `featureOrder`; and document it under `docs/`
(diagrams and other rendering in `docs/formatting.md`). The usage string changes with the
list, so regenerate the README help (`go test ./util -run TestREADMEUsageMatchesHelp -args
-update-readme`).

**8. Everything is sequential today, and some run state still relies on that.**
State a run builds up is a value the run creates, passes down and closes, never a
package global. `page.FolderCache` is created per run (or per `mark.Publisher`) and
handed to the ancestry functions: it is keyed with no notion of which Confluence it came
from, so it must not outlive the run. It sits behind an `RWMutex`
(`TestFolderCacheConcurrentAccess` in `page/ancestry_test.go` races it on purpose).
`chrome.Browser` and `mermaid.Engine` travel in `markdown.Options`, start on the first
picture that needs them, and are closed by whoever created them.

`confluence.API`'s Cloud probe runs under a mutex held for the whole probe, and the API
holds no context: every `confluence.API` method that makes a request takes `ctx context.Context` first, and so
does everything above it that makes one later (`manifest.Store`,
`page.LinkChecker.MissingPages`, the ancestry trackers, `stdlib.New`).
The context also carries the run's logger, which `logctx.From` finds, and the client
decides per request from it whether to dump the request (`client.tracer`).
`markdown.CompileMarkdown` takes one for the diagrams and formulas it draws; goldmark
renders without one, so the renderers that draw them are given it when built.
`page.LinkChecker` keeps its pending links and answers behind a mutex and copies
what `MissingLinks` looks up before making a request (`TestLinkCheckerConcurrentAccess`
in `page/check_test.go` races it). A document's `report.Warnings` and the
`report.Report` take their own locks (`TestWarningsConcurrentAccess`,
`TestReportSetWarningsConcurrentAccess`). What still assumes one file at a time is the
rest of `publishRun` in `mark.go`: `runUsers` swaps its `ctx` for each file, and
`runTitles` (its `warned` set included), `pageFile`, `createdParents`, `titleClaims`, `claimedTitles`, `pendingClaim`, `yielded`, `previewTitles` and the `warnings` map of each
document's collector carry no lock. The manifest store calls the function
`SetWarningsFor` gives it with its own lock held, so that function must not call back
into the store. Anything that introduces concurrency across files has to make those
safe first.

**9. The Confluence client answers in errors, not statuses.** `confluence/client.go`
turns every non-2xx answer into a `*confluence.StatusError` (`errors.Is` matches
`ErrUnauthorized`, `ErrForbidden`, `ErrNotFound` and `ErrConflict` for a 401, 403, 404 and
409; its message is Confluence's own when the body is v1's or v2's error shape), marks a
write answered 502, 503 or 504, or left unanswered, for `retryUnavailable` (a write that is
safe to repeat, such as `--edit-lock`'s, may mark any other 5xx but 501 too, through
`markRepeatable`), turns a login
page into `ErrLoginPage`, and decodes a 2xx
as it streams in, whatever its Content-Type: one value and nothing after it, an empty
body as success -- except to `get` and `send`, which are asked for a value and refuse an
empty one, or a page or folder that comes without its id. A write already sent is given
`writeGrace` after its context ends to answer, since Confluence may already have applied
it; the backoff before retrying one is cut short at once, unless the write
finishes one already given grace and so waits within it. An update or move answered with
a 2xx that is not JSON is checked by reading the page's version back (`confirmVersion`).
A write that a 301, 302 or 303 turned into a GET is not answered by what answers the GET:
it ends in `ErrWriteRedirected`, unless that is a login page, and a redirect to another
scheme, host or port goes without the Authorization header, http to https on the default
ports aside (`checkRedirect`, around a caller's own `CheckRedirect` too).
A timeout is never retried. A call site asks `errors.Is`/`statusOf` rather than reading a
status, and wraps through `requestError`. Anything that remembers an answer -- a cache, a "this
endpoint is missing" flag, the platform -- must not remember one `IsCancellation` reports.

## Tests

Golden-file tests drive most rendering coverage. `testdata/<name>.md` is compiled and
compared against `testdata/<name>.html`; variant suffixes cover flag combinations:

- `<name>-droph1.html` — `DropH1`
- `<name>-stripnewlines.html` — `StripLinebreaks`
- feature-specific variants, e.g. `plantuml-nofeature.html`, `inline-link-card-inlinecard.html`

Adding a `.md` fixture without its matching `.html` panics the test — the loader reads
both unconditionally. There is no `-update` flag; golden files are written by hand.

An MkDocs admonition whose body is level with its opening line ends at that line, and the
blocks after it are parsed where it opened; a closing run then gives it those blocks, so
which lines are code, HTML or a list item is goldmark's call alone.
`parser/admonition_differential_test.go` holds where runs are read to the blocks around
them on documents `internal/admonitiongen` writes from a fixed seed, and on
`parser/testdata/admonition-master.json`, the trees the parser gave such documents before
a level body had to end at a closing run; `FuzzAdmonitionDocuments` is the same for as
long as it is left running. `???` openings are written only with `Options.Collapsed`,
which `All()` leaves out so that a seed still names the document it named, and are read
as a corpus of their own.

Coverage is uneven, and where it is thin matters more than the number. Measured with
`go test -cover ./...`: `markdown/` 84%, `renderer/` 69%, `confluence/` 84%, `stdlib/` 68%,
`util/` 89%, `page/` 52%, `parser/` 36%, `chrome/` 54%, and the root
package 87%. `cmd/mark/` is a thin `main`, tested only for how it names its
version. `chrome/` has tests of its own for the raster bounds and the shared
browser, and is otherwise exercised through its callers: `PNGFromSVG` by `d2/`
and `math/`, and the allocator options and `CheckRasterBounds` by `mermaid/`.

Two things to know before reading those numbers. `make test` passes no `-coverpkg`, so a
package's figure counts only what its *own* tests exercise — renderer code driven by the
`markdown/` golden tests does not show up in `renderer/`'s. And `confluence/confluencetest`
is an in-memory fake of the REST API in the spirit of `httptest`: point `confluence.NewAPI`
at its URL and drive real calls over real HTTP, rather than assuming anything that touches
the API is untestable.

## Conventions

- Conventional-commit subjects: `feat(scope):`, `fix(scope):`, `refactor(scope):`,
  `build(deps):`. The release changelog excludes `docs:` and `test:`.
- Errors wrap with `%w` and read bottom-up: `fmt.Errorf("unable to compile markdown: %w", err)`.
- Logging is `zerolog` through `logctx.From(ctx)` (`internal/logctx`): the logger a
  library caller put in the context, or the global `log` without one. Only `util/` and
  `cmd/mark`, which set the global logger up, log through `log` directly. An exported
  function that logs takes a `ctx`; one that did not gets a `FooContext` form beside it,
  and `Foo` calls that with `context.Background()`, so v17 callers keep compiling. A
  type configured through fields gets a `Context` field instead. User-facing
  results go to
  `PublishConfig.output()`, and the run report to `Config.reportOutput()`, never directly to `os.Stdout`.
- Suppress a linter only with a reason attached: `//nolint:gosec // G401: ...`.
  The two existing suppressions (SHA-1 as a content fingerprint, opt-in TLS skip) are
  the model.
