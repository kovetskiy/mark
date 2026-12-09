// Package diagram classifies why a picture mark draws -- a mermaid or d2
// diagram, or a formula -- failed, so that a caller can tell a mistake in the
// document from a renderer that broke without matching each renderer's own
// sentinels. It imports nothing of mark's, so that the renderers and their
// callers can all share it.
package diagram

import (
	"context"
	"fmt"
)

// The pictures an Error can be about, as its Diagram names them.
const (
	Mermaid = "mermaid"
	D2      = "d2"
	Math    = "math"
)

// Kind is why a picture failed.
type Kind string

const (
	// KindInvalid is a picture whose source is wrong, or names something
	// that cannot be found or resolved. Drawing it again fails the same way.
	KindInvalid Kind = "invalid"

	// KindUnsafe is a picture refused for what it would do: run something
	// when drawn or opened, read a file outside the document's boundary, or
	// fetch from the network without being allowed to.
	KindUnsafe Kind = "unsafe"

	// KindRefused is a picture refused for what drawing it would take: a
	// capture too large for the browser to survive, or something from the
	// network that could not be had.
	KindRefused Kind = "refused"

	// KindEngine is the renderer failing rather than the picture: a browser
	// or engine that crashed, was closed, did not start or was never given,
	// or a failure nothing else explains.
	KindEngine Kind = "engine"

	// KindTimeout is a picture that did not finish within the time mark gives
	// one picture.
	KindTimeout Kind = "timeout"
)

// Error is why one picture failed. Its message is the cause's, unchanged.
//
// A failure is not one once the caller's context has ended, its deadline
// included: that is the caller stopping the run, and ctx.Err() says so. Nor is
// a setting refused before anything is drawn, such as an unknown output or a
// scale that is not a number: that is the caller's configuration.
type Error struct {
	// Diagram is Mermaid, D2 or Math.
	Diagram string
	// Title is the diagram's title, empty when its block gave none, or for a
	// formula, which has no title, its TeX source.
	Title string
	Kind  Kind
	Err   error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("%s: %s failure", e.Diagram, e.Kind)
	}

	return e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

// Wrap is err as the failure of the picture name and title, of kind; or err
// itself when it is nil or ctx has ended, since then the caller stopped it.
func Wrap(ctx context.Context, name, title string, kind Kind, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}

	return &Error{Diagram: name, Title: title, Kind: kind, Err: err}
}
