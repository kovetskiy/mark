package confluence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/kovetskiy/mark/v17/internal/logctx"
)

// client sends requests to one root of a Confluence: /rest/api, /api/v2, or
// the site itself. It is the whole of the HTTP layer between API and
// net/http, and deliberately small: every request mark makes is a path, a
// query, perhaps a body, and perhaps a JSON answer.
//
// A client holds no state that changes after construction, so one request
// cannot leave anything behind for the next.
type client struct {
	// base is the root every path is joined to. baseErr is why the base URL
	// did not parse, reported by every request rather than by NewAPI, whose
	// signature has no error to return.
	base    *url.URL
	baseErr error

	// apiPath is the end of base's path that is mark's own, such as
	// /rest/api, and no part of the base URL that was configured.
	apiPath string

	http *http.Client

	// username and password are sent as basic auth when username is set;
	// otherwise password is a Personal Access Token, sent as a bearer token
	// when it is set.
	username string
	password string

	// trace is the prefix of this client's request and response dumps, which
	// are written when the logger in a request's context logs at TRACE; ""
	// writes none.
	trace string
}

// newClient roots a client at base.
func newClient(base string, httpClient *http.Client, username, password string, trace string) *client {
	c := &client{http: httpClient, username: username, password: password}

	c.base, c.baseErr = url.Parse(base)
	if c.baseErr != nil {
		c.base = &url.URL{}
	}

	c.trace = trace

	return c
}

// tracer is what dumps a request and its answer: one when ctx's logger logs at
// TRACE, decided once so that a request and its answer are dumped together.
func (c *client) tracer(ctx context.Context) *tracer {
	if c.trace == "" || !logctx.Tracing(ctx) {
		return nil
	}

	return &tracer{prefix: c.trace, log: logctx.From(ctx)}
}

// newAPIClient roots a client at apiPath under the configured base URL.
func newAPIClient(baseURL, apiPath string, httpClient *http.Client, username, password string, trace string) *client {
	c := newClient(baseURL+apiPath, httpClient, username, password, trace)
	c.apiPath = apiPath

	return c
}

// appended is the escaped path that u, a URL of this client's making, has
// after the configured base URL.
func (c *client) appended(u *url.URL) string {
	configured := strings.TrimSuffix(c.base.EscapedPath(), c.apiPath)

	return strings.TrimPrefix(u.EscapedPath(), configured)
}

// reply is what do hands back of an answer: the parts of an http.Response
// mark looks at, with the body already closed, so there is nothing left for a
// caller to close.
type reply struct {
	StatusCode int
	Status     string

	// Body is the start of the body: for a failure, what a StatusError
	// quotes and the byte that says there was more. A success keeps none,
	// since nothing reads it, except at TRACE, where either keeps up to
	// traceDumpLimit bytes for the dump.
	Body []byte

	// Request is the request that got this answer -- after redirects, the
	// last one.
	Request *http.Request

	// Empty is set when the body had nothing in it, and so, for a success,
	// out was left as it was.
	Empty bool
}

// do sends one request, decodes a successful answer into out, and turns
// every other answer into an error that says what it was. mark's error
// handling is built around the behaviours below.
//
//   - Path: each element of path is escaped as one segment and joined to the
//     base path with "/". An empty last element leaves a trailing slash, as
//     "content/" needs. The base's own query is dropped.
//   - Query: encoded with url.Values.Encode, so keys are sorted and spaces
//     become "+". A nil or empty query sends none.
//   - Auth: basic auth when a username was given, otherwise "Authorization:
//     Bearer" with the token, and nothing when that is empty too.
//   - Headers: none by default, beyond what net/http adds. A JSON body is
//     announced as application/json, and an attachment form as its multipart
//     Content-Type together with the token that lets an upload past
//     Confluence's XSRF check. Anything else a request needs comes in header,
//     whose keys must be in canonical form, and overrides those.
//   - Body: a *form is sent as its multipart encoding, an io.Reader as it is,
//     and any other non-nil value as its JSON encoding. Either way it is
//     buffered, so the retry transport can replay it.
//   - Trace: at TRACE the request is dumped as its headers and as much of
//     the start of its body as a trace shows, and the response as its
//     headers and as much of the start of its body as do kept, which a large
//     body is not held whole for.
//   - No response: a request that got no answer returns a nil response and
//     the error.
//   - Any status outside 2xx: the body is not decoded, and the error is a
//     *StatusError carrying the status, the URL and the start of the body,
//     which errors.Is matches against ErrUnauthorized, ErrForbidden,
//     ErrNotFound and ErrConflict for a 401, 403, 404 and 409. Only the
//     first maxErrorBody+1 bytes of the body are read, which is all the
//     error quotes, and a body cut short still makes a StatusError, with
//     what was read.
//   - Unavailable: a write answered 502, 503 or 504, or one that got no
//     answer after it may have reached Confluence, is marked so that
//     retryUnavailable can ask whether it landed; see markUnavailable.
//   - Status 204, or any 2xx with an empty body: success, and out is left as
//     it was. The reply says it was Empty; get and send, which are asked for
//     a value, take that for an error.
//   - Login page: a 2xx that is a login page rather than Confluence's answer
//     returns an error errors.Is matches against ErrLoginPage, with the
//     response; see loginEvidence for how one is recognised. An empty body
//     with nothing but an HTML Content-Type to go on is not one. A Confluence
//     behind SSO answers an API call with one, and the error says so rather
//     than failing to parse it.
//   - Any other 2xx: decoded into out, as it streams in, whatever its
//     Content-Type names: a Server or Data Center endpoint does not always
//     call its JSON JSON, and a write it applied must not be reported as
//     failed. A body that is not one JSON value and nothing after it is an
//     error -- though not one whose connection fails once the value has come
//     whole. Either way the error comes with the response, as does one
//     reading a body that cannot be read in full.
//   - Redirects: followed as net/http follows them, without the
//     Authorization header once one leads to another server; see
//     checkRedirect. A 301, 302 or 303 turns a write into a GET without its
//     body, and the answer to that is not the write's: the error is one
//     errors.Is matches against ErrWriteRedirected, with the response,
//     unless what answered is a login page, which is that. A 307 or 308
//     sends the write on as it was.
//   - Cancellation: any error a request ends with while ctx is done -- no
//     response, a body cut short, or one that does not decode -- is marked
//     so that IsCancellation recognises it, and errors.Is finds ctx.Err() in
//     it. Only for a GET or a HEAD, though. Any other method is not sent once
//     ctx is done, and once sent is given writeGrace after ctx ends to finish
//     before it is cut short too; see withGrace. The wait before sending one
//     again after a 429 is cut short at once, and ends it as a cancellation.
func (c *client) do(
	ctx context.Context,
	header http.Header,
	method string,
	path []string,
	query url.Values,
	body, out any,
) (*reply, error) {
	if c == nil {
		return nil, errNoClient
	}

	if c.baseErr != nil {
		return nil, fmt.Errorf("invalid base URL: %w", c.baseErr)
	}

	payload, bodyHeader, err := encodeBody(body)
	if err != nil {
		return nil, err
	}

	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}

	// A write is not started once the run is stopped, and not cut short the
	// moment it is once sent: Confluence may already have applied it, and a
	// run that then read the answer as a failure would not record what the
	// write did -- under --no-overwrite, a page version it never wrote down
	// reads as an edit made in Confluence on every later run. It gets
	// writeGrace to answer, which is plenty for one Confluence is answering,
	// and a bound on one that has stalled. From here on ctx is the request's
	// own, so the checks below that ask whether the run was stopped ask of a
	// write whether its grace ran out.
	//
	// Only the exchange is shielded, though. The wait before the retry
	// transport sends a write again -- after a 429, which Confluence answers
	// before acting -- is on the caller's context still, so a stopped run
	// does not sit out a throttled tenant's Retry-After for every write. A
	// write that finishes one already given grace, such as v2's property
	// writes after an update, has that grace as its caller, and waits within
	// it.
	caller := ctx
	if !readOnly(method) {
		if err := ctx.Err(); err != nil {
			return nil, cancellation(ctx, err)
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, c.url(path, query), reader)
	if err != nil {
		return nil, err
	}

	if !readOnly(method) {
		if !graced(ctx) {
			target := req.URL.Redacted()
			var release context.CancelFunc
			ctx, release = withGrace(ctx, func(grace time.Duration) {
				logctx.From(ctx).Warn().Msgf(
					"waiting up to %s for Confluence to answer %s %s, which was already sent",
					grace, method, target,
				)
			})
			defer release()
		}

		ctx = context.WithValue(ctx, backoffContextKey{}, caller)
		req = req.WithContext(ctx)
	}

	maps.Copy(req.Header, bodyHeader)

	c.authorize(req)

	maps.Copy(req.Header, header)

	trace := c.tracer(ctx)
	if trace != nil {
		trace.request(req, payload)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// A write given up on in its backoff ends with the caller's error;
		// one whose grace ran out, with its own.
		if stopped := caller.Err(); stopped != nil && ctx.Err() == nil && errors.Is(err, stopped) {
			return nil, cancellation(caller, err)
		}

		return nil, markUnavailable(method, nil, "", cancellation(ctx, err))
	}
	defer func() { _ = resp.Body.Close() }()

	answer := &reply{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		Request:    resp.Request,
	}

	// Only the start of the body is kept, for an error to quote and a trace
	// to show; a success is decoded as it streams in, and without a trace
	// nothing of it is kept.
	limit := 0
	if !successful(resp.StatusCode) {
		limit = maxErrorBody + 1
	}
	if trace != nil {
		limit = traceDumpLimit
	}
	received := &capture{reader: resp.Body, limit: limit}

	err = c.answer(ctx, req, resp, received, out)
	answer.Body = received.prefix
	answer.Empty = received.total == 0

	if trace != nil {
		trace.response(resp, received)
	}

	// A redirect that turned a write into a read ended on an answer to the
	// read. Only a login page is still what it says: the write was sent to
	// log in. A run that was stopped is worded as that below.
	if !sentAs(resp, method) && (err == nil || ctx.Err() == nil) && !errors.Is(err, ErrLoginPage) {
		return answer, &redirectedWriteError{
			method: method, requested: req.URL, appended: c.appended(req.URL), answer: answer,
		}
	}

	if !successful(resp.StatusCode) {
		// A failure status is an answer even when its body could not be read
		// to the end: callers act on the status, and the bytes that did
		// arrive are only ever quoted. Unless the run was stopped, which is
		// what a body cut short then means.
		if err != nil && ctx.Err() != nil {
			return answer, cancellation(ctx, err)
		}

		return answer, markUnavailable(method, answer, resp.Header.Get("Retry-After"), newStatusError(answer))
	}

	if err == nil {
		return answer, nil
	}

	// A login page names its answer whatever becomes of it next: one that
	// arrived as the run was stopped is still worded, as a cancellation.
	var login *loginPageError
	isLogin := errors.As(err, &login)
	if isLogin {
		login.answer = answer
	}

	if ctx.Err() != nil {
		return answer, cancellation(ctx, err)
	}

	if isLogin {
		return answer, err
	}

	return answer, &bodyError{answer: answer, err: err}
}

// answer reads as much of resp's body as it takes to answer req, through
// body: the start of a failure, the whole of a success decoded into out, or
// the start of anything else. The error is the read's for a failure status,
// which do turns into a *StatusError, and otherwise the reason the answer is
// not one.
func (c *client) answer(ctx context.Context, req *http.Request, resp *http.Response, body *capture, out any) error {
	if !successful(resp.StatusCode) {
		// No more than a StatusError quotes, plus the one byte that tells it
		// the body went on. What answers with an error is not always
		// Confluence: a proxy's HTML error page can run to megabytes, which
		// would otherwise all be held in memory only to be cut down. The rest
		// is not drained; closing the body drops the connection.
		return body.readPrefix(maxErrorBody + 1)
	}

	// Nothing to decode, and nothing to read: success, with out as it was.
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}

	mediaType := contentMediaType(resp.Header)

	if evidence, strong := loginEvidence(req, resp, mediaType, false); evidence != "" {
		err := body.readPrefix(max(body.limit, 1))

		// A redirect to a login page, or Seraph saying it did not
		// authenticate the request, is a login page with or without a body.
		// An HTML Content-Type alone is not: a write Confluence applied and
		// answered with nothing is a success whatever type it names.
		if !strong && body.total == 0 {
			return err
		}

		return &loginPageError{requested: req.URL.Redacted(), evidence: evidence, strong: strong}
	}

	if resp.ContentLength == 0 {
		return nil
	}

	decoder := json.NewDecoder(body)
	if err := decoder.Decode(out); err != nil {
		// An empty body is success, with out as it was. One with nothing but
		// white space in it is not JSON.
		if errors.Is(err, io.EOF) && body.total == 0 {
			return nil
		}

		return err
	}

	// One JSON value is the whole of an answer. Anything after it is a body
	// that is not one, however well its start parsed.
	_, err := decoder.Token()
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil && ctx.Err() != nil:
		return err
	case body.readErr != nil:
		// Not something after the value, but the connection failing after
		// it -- a proxy closing it before the end of a chunked body. The
		// value came whole, and the request, a write as much as a read, did
		// what it was asked: failing it as a body that is not JSON would
		// fail a write that happened, and put the blame on an SSO page.
		return nil //nolint:nilerr // the value is whole; a read failing after it is no fault in it.
	default:
		return errors.New("it goes on after the JSON value")
	}
}

// capture is a response body read through, keeping the first limit bytes of
// it and counting the rest, so that only that much of a body is ever held,
// however large it is.
type capture struct {
	reader io.Reader
	limit  int

	prefix []byte
	total  int64

	// done is set once the body has been read to its end.
	done bool

	// readErr is what reading the body failed with, other than its end.
	readErr error
}

func (c *capture) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	if room := c.limit - len(c.prefix); room > 0 {
		c.prefix = append(c.prefix, p[:min(n, room)]...)
	}
	c.total += int64(n)
	switch {
	case errors.Is(err, io.EOF):
		c.done = true
	case err != nil:
		c.readErr = err
	}

	return n, err
}

// readPrefix reads up to n bytes, to be quoted or traced.
func (c *capture) readPrefix(n int) error {
	_, err := io.Copy(io.Discard, io.LimitReader(c, int64(n)))

	return err
}

// request dumps the headers of req and the start of its payload: no
// more of it than a trace shows is copied into the dump.
func (t *tracer) request(req *http.Request, payload []byte) {
	head, err := httputil.DumpRequest(req, false)
	if err != nil {
		t.Printf("dump request failed: %s", err)

		return
	}

	shown := payload[:min(len(payload), traceDumpLimit)]
	t.write(boundTraceDumpMore(append(head, shown...), int64(len(payload)-len(shown))))
}

// response dumps the headers of resp and the start of its body, which
// is all of the body there is to dump: a success has been decoded as it
// arrived, rather than held so that it could be traced.
func (t *tracer) response(resp *http.Response, body *capture) {
	head, err := httputil.DumpResponse(resp, false)
	if err != nil {
		t.Printf("dump response failed: %s", err)

		return
	}

	dump := append(head, body.prefix...)
	rest := body.total - int64(len(body.prefix))

	// A 204, or an answer that says it has no body, is not read at all, and
	// there was nothing to read: it is not a body left unread.
	noBody := resp.StatusCode == http.StatusNoContent || resp.ContentLength == 0

	if body.done || noBody {
		t.write(boundTraceDumpMore(dump, rest))
	} else {
		t.write(boundTraceDump(dump) + " (the rest of the body was not read)")
	}
}

// get asks c for path and decodes the answer as a T: do for the request most
// calls make. An empty answer is an error, not a zero T.
func get[T any](ctx context.Context, c *client, path []string, query url.Values) (T, error) {
	var out T
	answer, err := c.do(ctx, nil, http.MethodGet, path, query, nil, &out)

	return out, valueIn(answer, &out, err)
}

// listing is one page of a collection, as v1 and v2 both answer a listing:
// the results, and the links that say where it came from and whether more
// follow.
type listing[T any] struct {
	Results []T `json:"results"`

	Links struct {
		// Next is the next page, empty on the last one -- or, on some
		// deployments, on every one.
		Next string `json:"next"`

		// Context and Base are the site's context path and URL.
		Context string `json:"context"`
		Base    string `json:"base"`
	} `json:"_links"`
}

// send sends body to path with method and decodes the answer as a T. An
// empty answer is an error, not a zero T.
func send[T any](ctx context.Context, c *client, method string, path []string, body any) (T, error) {
	return sendQuery[T](ctx, c, method, path, nil, body)
}

// sendQuery is send with a query string.
func sendQuery[T any](ctx context.Context, c *client, method string, path []string, query url.Values, body any) (T, error) {
	var out T
	answer, err := c.do(ctx, nil, method, path, query, body, &out)

	return out, valueIn(answer, &out, err)
}

// valueIn is err, or, for a success that is no value, an *emptyAnswerError.
// do takes an empty 2xx for success, which it is for a call that wants nothing
// back. One that wants a T does not get one, and a zero T in its place -- a
// page whose ID is "" -- is taken for an answer: put in the page cache, and
// requests then sent to "content/".
//
// Nor is a body with nothing in it the only way to answer with no value:
// "null" and "{}" decode, into a T as empty as no body at all. So a T that is
// named by an ID -- a page, a folder -- must come with one.
func valueIn[T any](answer *reply, out *T, err error) error {
	if err != nil || answer == nil {
		return err
	}

	if answer.Empty {
		return &emptyAnswerError{answer: answer}
	}

	if named, ok := any(out).(identified); ok && named.answeredID() == "" {
		return &emptyAnswerError{answer: answer, noID: true}
	}

	return nil
}

// identified is a value Confluence names by an ID, which an answer that is one
// always carries.
type identified interface {
	answeredID() string
}

func (p *PageInfo) answeredID() string   { return p.ID }
func (f *FolderInfo) answeredID() string { return f.ID }
func (c *contentV2) answeredID() string  { return c.ID }

// cancelledError is an error a request ended with while its context was
// done. It reads as err, which net/http already words as a cancellation, and
// unwraps to both err and the context's own error, so errors.Is finds
// context.Canceled or context.DeadlineExceeded in it whatever err was -- a
// body cut short, or that body failing to decode.
type cancelledError struct {
	err, ctxErr error
}

func (e *cancelledError) Error() string { return e.err.Error() }

func (e *cancelledError) Unwrap() []error { return []error{e.err, e.ctxErr} }

// cancellation marks err as a cancellation when ctx is done, and returns it
// unchanged otherwise. A nil err stays nil: an exchange that completed is an
// answer, however soon after it the context ended.
func cancellation(ctx context.Context, err error) error {
	ctxErr := ctx.Err()
	if err == nil || ctxErr == nil {
		return err
	}

	if cause := context.Cause(ctx); errors.Is(cause, errGraceExpired) {
		err = fmt.Errorf("%w: %w", cause, err)
	}

	return &cancelledError{err: err, ctxErr: ctxErr}
}

// writeGrace is how long a write already sent is given to finish once the
// run is stopped. A variable so that tests can shorten it.
var writeGrace = 30 * time.Second

// errGraceExpired is why a write was cut short: the run was stopped, and the
// write's grace ran out before Confluence answered it.
var errGraceExpired = errors.New(
	"stopped waiting for Confluence to answer a write after the run was stopped; " +
		"it may have been applied",
)

// graceKey marks a context withGrace made.
type graceKey struct{}

// graced reports whether ctx was made by withGrace, and a write under it
// already has its grace.
func graced(ctx context.Context) bool {
	_, ok := ctx.Value(graceKey{}).(bool)

	return ok
}

// withGrace returns a context that keeps parent's values and ends writeGrace
// after parent does, rather than with it, calling waiting with the grace when
// parent ends. release ends it at once, and must be called.
//
// It is what keeps a write that is already sent, and the requests that finish
// what it started, from being lost to a stopped run without letting one that
// has stalled hold that run until TCP gives up: the transport deliberately
// has no overall timeout, which a large upload on a slow link would exceed.
func withGrace(parent context.Context, waiting func(grace time.Duration)) (ctx context.Context, release context.CancelFunc) {
	grace := writeGrace
	ctx, cancel := context.WithCancelCause(context.WithValue(context.WithoutCancel(parent), graceKey{}, true))

	stop := context.AfterFunc(parent, func() {
		if waiting != nil {
			waiting(grace)
		}

		timer := time.NewTimer(grace)
		defer timer.Stop()

		select {
		case <-timer.C:
			cancel(errGraceExpired)
		case <-ctx.Done():
		}
	})

	return ctx, func() {
		stop()
		cancel(context.Canceled)
	}
}

// IsCancellation reports whether err is the caller giving up rather than
// Confluence answering: a request, or a wait between requests, that ended
// because its context was done. Nothing that remembers an answer for later
// -- a cache, a flag that an endpoint is missing, the platform -- may
// remember one of these.
//
// It asks how the error was made, not what it wraps. net/http's "timeout
// awaiting response headers" and a dial's "i/o timeout" both satisfy
// errors.Is(err, context.DeadlineExceeded), and neither is the run being
// stopped. And it asks the context the request carried, not whichever one
// the caller holds by the time the error is looked at.
func IsCancellation(err error) bool {
	var cancelled *cancelledError

	return errors.As(err, &cancelled)
}

// ErrLoginPage reports that a request was answered with a login page instead
// of by Confluence: an SSO proxy, Seraph turning the credentials away, or an
// identity provider the request was redirected to. errors.Is finds it in the
// error do returns for such an answer, which also says where the request
// ended up.
var ErrLoginPage = errors.New("a login page answered in place of Confluence")

// loginPageError is the error for a 2xx do recognised as a login page.
type loginPageError struct {
	answer *reply

	// requested is the URL asked, redacted; the answer's own request is the
	// one a redirect ended on.
	requested string

	// evidence says how the answer was recognised, for the message; see
	// loginEvidence.
	evidence string

	// strong is whether evidence is more than an HTML Content-Type, the
	// weakest of it: an action that redirects to the page it acted on lands
	// on HTML too; see moveByAction.
	strong bool
}

func (e *loginPageError) Error() string {
	if e.answer == nil {
		return fmt.Sprintf("%s answered with a login page (%s)", e.requested, e.evidence)
	}

	landed := requestTarget(e.answer)
	if landed != e.requested {
		return fmt.Sprintf(
			"%s was redirected to %s, which answered %s with a login page (%s)",
			e.requested, landed, e.answer.Status, e.evidence,
		)
	}

	return fmt.Sprintf("%s answered %s with a login page (%s)", landed, e.answer.Status, e.evidence)
}

func (e *loginPageError) Is(target error) bool { return target == ErrLoginPage }

// seraphRefusal starts the evidence of an answer Seraph says it did not
// authenticate.
const seraphRefusal = "X-Seraph-LoginReason: "

// credentialsRefused says whether Seraph turned the credentials away, rather
// than something in front of Confluence answering for it. AUTHORISATION_FAILED
// is not that: Seraph knew the user and refused them the page, and OUT is a
// session that was logged out.
func (e *loginPageError) credentialsRefused() bool {
	reason, ok := strings.CutPrefix(e.evidence, seraphRefusal)
	return ok && (reason == "AUTHENTICATED_FAILED" || reason == "AUTHENTICATION_DENIED")
}

// loginEvidence says why a 2xx answer to req is a login page rather than
// what was asked for, or "" when it is not one, and whether that is strong
// evidence: anything but an HTML Content-Type alone. mediaType is the
// answer's, as contentMediaType reads it.
//
// Whatever the answer says it is, a request that was redirected to Seraph's
// /login.action was sent to log in.
//
// Confluence's API answers in JSON, so an answer to it in HTML is a page for
// a person: an SSO proxy's login form, or the page some proxy or redirect put
// in front of the API. And an API request that was redirected to another
// host, or that Seraph says it did not authenticate, was turned away unless
// it answered in JSON.
//
// An attachment download answers in the attachment's own type, HTML and JSON
// among them, and Cloud serves it from a media host other than the site's, so
// neither its type nor a redirect to another host says anything about it, and
// Seraph saying it did not authenticate the request is a login page whatever
// the type. X-AUSERNAME: anonymous is not one for a download: a public space
// serves its attachments to an anonymous session.
func loginEvidence(req *http.Request, resp *http.Response, mediaType string, download bool) (evidence string, strong bool) {
	final := req.URL
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL
	}

	if redirectedToLogin(req, resp) {
		if reason := refusalOnTheWay(resp); reason != "" {
			return seraphRefusal + reason, true
		}

		return "redirected to /login.action", true
	}

	reason := resp.Header.Get("X-Seraph-LoginReason")
	refused := reason != "" && reason != "OK"

	if download {
		if refused {
			return seraphRefusal + reason, true
		}

		return "", false
	}

	if !isJSONMediaType(mediaType) {
		if !strings.EqualFold(final.Hostname(), req.URL.Hostname()) {
			return "redirected to " + final.Hostname(), true
		}
		if refused {
			return seraphRefusal + reason, true
		}
		if resp.Header.Get("X-AUSERNAME") == "anonymous" {
			return "X-AUSERNAME: anonymous", true
		}
	}

	if isHTMLMediaType(mediaType) {
		return "an HTML Content-Type", false
	}

	return "", false
}

// redirectedToLogin says whether the redirects that led to resp went through
// Seraph's /login.action, at the end or on the way to an identity provider's
// login form. An attachment can itself be named login.action, and a proxy or
// a presigned URL may move it without renaming it, so for a request of a path
// that ends there no redirect says anything.
//
// A chain that went through /login.action and came back to what was asked for
// ended on it: Seraph logged the request in and sent it on.
func redirectedToLogin(req *http.Request, resp *http.Response) bool {
	if isLoginAction(req.URL.Path) {
		return false
	}

	if final := resp.Request; final != nil && final.URL != nil &&
		strings.EqualFold(final.URL.Hostname(), req.URL.Hostname()) && final.URL.Path == req.URL.Path {
		return false
	}

	for hop := resp.Request; hop != nil && hop != req; {
		if hop.URL != nil && isLoginAction(hop.URL.Path) {
			return true
		}
		if hop.Response == nil {
			break
		}
		hop = hop.Response.Request
	}

	return false
}

// refusalOnTheWay is the X-Seraph-LoginReason, other than OK, of resp or of
// a redirect that led to it, or "": Seraph names the refusal on the answer that
// sends a request to /login.action, not always on the login page itself.
func refusalOnTheWay(resp *http.Response) string {
	for answer := resp; answer != nil; {
		if reason := answer.Header.Get("X-Seraph-LoginReason"); reason != "" && reason != "OK" {
			return reason
		}
		if answer.Request == nil {
			break
		}
		answer = answer.Request.Response
	}

	return ""
}

// isLoginAction says whether a path is Seraph's /login.action, with or
// without the ;jsessionid= Tomcat may put after it.
func isLoginAction(path string) bool {
	slash := strings.LastIndex(path, "/")
	last, _, _ := strings.Cut(path[slash+1:], ";")
	return slash >= 0 && last == "login.action"
}

// contentMediaType is the media type of a Content-Type header, lowercased and
// without parameters, or "" when there is none.
func contentMediaType(header http.Header) string {
	value := header.Get("Content-Type")
	if value == "" {
		return ""
	}

	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		mediaType, _, _ = strings.Cut(value, ";")
	}

	return strings.ToLower(strings.TrimSpace(mediaType))
}

// isHTMLMediaType reports whether a media type, as contentMediaType reads
// it, is a page for a browser: HTML or XHTML.
func isHTMLMediaType(mediaType string) bool {
	return mediaType == "text/html" || mediaType == "application/xhtml+xml"
}

// isJSONMediaType reports whether a media type is JSON: application/json, or
// a structured +json type.
func isJSONMediaType(mediaType string) bool {
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// sentAs says whether the request resp answers went out with method, as the
// one do sent did. Go's client follows a 301, 302 or 303 answer to a write
// with a GET that carries no body; a 307 or 308 keeps both.
func sentAs(resp *http.Response, method string) bool {
	return resp.Request == nil || resp.Request.Method == method
}

// successful reports whether a status is a 2xx, the only answers do does not
// turn into a *StatusError. Go's client follows redirects on its own, so a 3xx
// that reaches do is one it could not follow, and no answer either.
func successful(status int) bool {
	return status >= 200 && status <= 299
}

// errNoClient is what a request made through an API that NewAPI did not
// build answers, rather than a nil pointer dereference.
var errNoClient = errors.New("no Confluence client to send the request with: the API was not made by NewAPI")

// authorize puts the credentials on req: basic auth when a username was
// given, otherwise the token as a bearer token, and nothing when that is empty
// too.
func (c *client) authorize(req *http.Request) {
	switch {
	case c.username != "":
		req.SetBasicAuth(c.username, c.password)
	case c.password != "":
		req.Header.Set("Authorization", "Bearer "+c.password)
	}
}

// hostname is the host of the base, or "" for no client at all.
func (c *client) hostname() string {
	if c == nil {
		return ""
	}

	return c.base.Hostname()
}

// url joins path and query onto the base.
func (c *client) url(path []string, query url.Values) string {
	escaped := make([]string, len(path))
	for i, segment := range path {
		escaped[i] = url.PathEscape(segment)
	}

	u := *c.base
	u.Path = joinPath(c.base.Path, strings.Join(path, "/"))
	u.RawPath = joinPath(c.base.EscapedPath(), strings.Join(escaped, "/"))
	u.RawQuery = query.Encode()

	return u.String()
}

func joinPath(base, rest string) string {
	if base == "" {
		return rest
	}

	return base + "/" + rest
}

// encodeBody turns a request body into bytes and the headers that go with
// them; see do.
func encodeBody(body any) ([]byte, http.Header, error) {
	switch body := body.(type) {
	case nil:
		return nil, nil, nil
	case *form:
		return body.buffer.Bytes(), http.Header{
			"Content-Type":      {body.writer.FormDataContentType()},
			"X-Atlassian-Token": {"no-check"},
		}, nil
	case io.Reader:
		data, err := io.ReadAll(body)
		if err != nil {
			return nil, nil, fmt.Errorf("unable to read request body: %w", err)
		}
		return data, nil, nil
	default:
		data, err := json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("unable to encode request body: %w", err)
		}
		return data, http.Header{"Content-Type": {"application/json"}}, nil
	}
}
