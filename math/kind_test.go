package math

import (
	"context"
	"testing"
	"time"

	"github.com/kovetskiy/mark/v17/diagram"
	"github.com/kovetskiy/mark/v17/imageformat"
	"github.com/kovetskiy/mark/v17/internal/diagramtest"
	"github.com/stretchr/testify/require"
)

func TestFailureKinds(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tex     string
		options Options
		kind    diagram.Kind
	}{
		{"broken TeX", `\frac{a`, Options{Output: imageformat.SVG}, diagram.KindInvalid},
		{"no browser", "x^2", Options{Output: imageformat.PNG}, diagram.KindEngine},
		{"too large", "x^2", Options{Output: imageformat.PNG, Browser: browser, Scale: 10000}, diagram.KindRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Process(context.Background(), tc.tex, tc.options)
			diagramtest.RequireKind(t, err, diagram.Math, tc.tex, tc.kind)
		})
	}
}

// TestNotFailures: settings refused before anything is drawn, a bad scale
// with no browser given included, and a caller that stopped the render, are
// not the formula's failure.
func TestNotFailures(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()

	for name, tc := range map[string]struct {
		ctx     context.Context
		options Options
	}{
		"unknown output":           {context.Background(), Options{Output: "jpeg"}},
		"bad scale":                {context.Background(), Options{Output: imageformat.PNG, Browser: browser, Scale: -1}},
		"bad scale and no browser": {context.Background(), Options{Output: imageformat.PNG, Scale: -1}},
		"cancelled":                {cancelled, Options{Output: imageformat.PNG, Browser: browser}},
		"caller's deadline":        {expired, Options{Output: imageformat.PNG, Browser: browser}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Process(tc.ctx, "x", tc.options)
			diagramtest.RequireNoFailure(t, err)

			if tc.ctx.Err() != nil {
				require.ErrorIs(t, err, tc.ctx.Err())
			}
		})
	}
}
