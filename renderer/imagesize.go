package renderer

import (
	"bytes"
	"encoding/xml"
	"image"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	// The formats an attachment's own dimensions are not read from, so that
	// --image-max-width can still cap them.
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/kovetskiy/mark/v17/attachment"
)

// sizeToCap is the size of an attached image that limit caps: the one the
// attachment carries, or else the one read from the file, when that is wider
// than limit. Read only to be capped, so that an image under the limit, or one
// published without a limit, is published as it was.
func sizeToCap(attached attachment.Attachment, limit int) (width, height string) {
	if attached.Width != "" || limit <= 0 {
		return attached.Width, attached.Height
	}

	w, h, ok := imageSize(attached.Name, attached.FileBytes)
	if !ok || w <= limit {
		return attached.Width, attached.Height
	}

	return strconv.Itoa(w), strconv.Itoa(h)
}

// imageSize reads the size of an image in a format attachment does not read
// one from: an SVG's own, or a WebP, BMP or TIFF's.
func imageSize(name string, content []byte) (width, height int, ok bool) {
	if strings.EqualFold(filepath.Ext(name), ".svg") {
		return svgSize(content)
	}

	config, _, err := image.DecodeConfig(bytes.NewReader(content))
	if err != nil {
		return 0, 0, false
	}

	return config.Width, config.Height, true
}

// svgSize is the size an SVG draws itself at: its width and height when both
// are in pixels, or else its viewBox's. A width in other units, or a
// percentage, says nothing about pixels.
func svgSize(content []byte) (width, height int, ok bool) {
	decoder := xml.NewDecoder(bytes.NewReader(content))
	decoder.Strict = false

	for {
		token, err := decoder.Token()
		if err != nil {
			return 0, 0, false
		}

		root, isElement := token.(xml.StartElement)
		if !isElement {
			continue
		}
		if root.Name.Local != "svg" {
			return 0, 0, false
		}

		var w, h float64
		var viewBox string
		for _, attr := range root.Attr {
			switch attr.Name.Local {
			case "width":
				w = svgPixels(attr.Value)
			case "height":
				h = svgPixels(attr.Value)
			case "viewBox":
				viewBox = attr.Value
			}
		}

		if w <= 0 || h <= 0 {
			fields := strings.FieldsFunc(viewBox, func(r rune) bool { return r == ' ' || r == ',' })
			if len(fields) != 4 {
				return 0, 0, false
			}
			w, _ = strconv.ParseFloat(fields[2], 64)
			h, _ = strconv.ParseFloat(fields[3], 64)
		}

		if w <= 0 || h <= 0 || math.IsInf(w, 0) || math.IsInf(h, 0) || w > math.MaxInt32 || h > math.MaxInt32 {
			return 0, 0, false
		}

		return int(math.Round(w)), int(math.Round(h)), true
	}
}

// svgPixels is an SVG length in pixels, or 0 for one in any other unit.
func svgPixels(length string) float64 {
	length = strings.TrimSuffix(strings.TrimSpace(length), "px")

	pixels, err := strconv.ParseFloat(length, 64)
	if err != nil || math.IsNaN(pixels) {
		return 0
	}

	return pixels
}
