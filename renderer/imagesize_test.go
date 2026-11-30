package renderer

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSVGSize(t *testing.T) {
	for _, c := range []struct {
		svg  string
		w, h int
		ok   bool
	}{
		{`<svg width="640" height="480"/>`, 640, 480, true},
		{`<svg width="640px" height="480px" viewBox="0 0 10 10"/>`, 640, 480, true},
		{`<svg width="100%" height="100%" viewBox="0 0 1200 300"/>`, 1200, 300, true},
		{`<svg width="40em" height="10em" viewBox="0,0,800,200"/>`, 800, 200, true},
		{`<?xml version="1.0"?><!-- a comment --><svg viewBox="0 0 12.4 3.6"/>`, 12, 4, true},
		{`<svg width="100%"/>`, 0, 0, false},
		{`<html><svg width="10" height="10"/></html>`, 0, 0, false},
		{`not xml`, 0, 0, false},
	} {
		w, h, ok := svgSize([]byte(c.svg))
		assert.Equal(t, []any{c.w, c.h, c.ok}, []any{w, h, ok}, c.svg)
	}
}
