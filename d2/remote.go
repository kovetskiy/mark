package d2

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	stdhtml "html"
	stdimage "image"
	_ "image/gif"  // decoded by fetchRemoteImage
	_ "image/jpeg" // decoded by fetchRemoteImage
	_ "image/png"  // decoded by fetchRemoteImage
	"io"
	"net/http"

	_ "golang.org/x/image/webp" // decoded by fetchRemoteImage
)

// The bounds on what a diagram may have fetched: per image, and over all of
// a drawing's images.
const (
	maxRemoteImageBytes      int64 = 32 << 20
	maxRemoteImageSide             = 32768
	maxRemoteImagePixels           = 64 << 20
	maxRemoteImages                = 4096
	maxRemoteImageTotalBytes int64 = 512 << 20
)

// rasterTypes are the media types of the raster formats a fetched image may
// be, by the name image.DecodeConfig gives each.
var rasterTypes = map[string]string{
	"png":  "image/png",
	"jpeg": "image/jpeg",
	"gif":  "image/gif",
	"webp": "image/webp",
}

// bundleRemoteImages fetches and inlines the remote images a drawing names,
// which references or remoteReferences has allowed. It is a variable for the
// tests.
//
// --d2-bundle-remote is for diagrams the user trusts, which may name an image
// served inside their own network, so no address is declined.
var bundleRemoteImages = func(ctx context.Context, svg []byte) ([]byte, error) {
	client := &http.Client{}
	defer client.CloseIdleConnections()

	var (
		err     error
		total   int64
		inlined = map[string][]byte{}
	)

	svg = image.ReplaceAllFunc(svg, func(match []byte) []byte {
		if err != nil {
			return match
		}

		href := stdhtml.UnescapeString(string(image.FindSubmatch(match)[1]))
		if !isRemote(href) {
			return match
		}

		if done, ok := inlined[href]; ok {
			return done
		}

		if len(inlined) == maxRemoteImages {
			err = fmt.Errorf("references more than %d remote images", maxRemoteImages)
			return match
		}

		var content []byte
		var mediaType string

		content, mediaType, err = fetchRemoteImage(ctx, client, href)
		if err != nil {
			err = fmt.Errorf("references %q: %w", href, err)
			return match
		}

		total += int64(len(content))
		if total > maxRemoteImageTotalBytes {
			err = fmt.Errorf("references more than %d bytes of remote images", maxRemoteImageTotalBytes)
			return match
		}

		inlined[href] = fmt.Appendf(nil, `<image href="data:%s;base64,%s"`,
			mediaType, base64.StdEncoding.EncodeToString(content))

		return inlined[href]
	})
	if err != nil {
		return nil, err
	}

	return svg, nil
}

// fetchRemoteImage fetches one image and says what it is. The type is read
// from the bytes rather than from the server's Content-Type, which is written
// into the drawing and so is not the server's to choose.
func fetchRemoteImage(ctx context.Context, client *http.Client, href string) ([]byte, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, href, nil)
	if err != nil {
		return nil, "", err
	}

	response, err := client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, "", fmt.Errorf("answered %s", response.Status)
	}

	content, err := io.ReadAll(io.LimitReader(response.Body, maxRemoteImageBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(content)) > maxRemoteImageBytes {
		return nil, "", fmt.Errorf("is larger than %d bytes", maxRemoteImageBytes)
	}

	mediaType, err := remoteImageType(content)
	if err != nil {
		return nil, "", err
	}

	return content, mediaType, nil
}

// remoteImageType is the media type of a fetched image: a raster format Go
// decodes, within the bounds a picture is held to, or an SVG.
func remoteImageType(content []byte) (string, error) {
	config, format, err := stdimage.DecodeConfig(bytes.NewReader(content))
	if err == nil {
		mediaType, ok := rasterTypes[format]
		if !ok {
			return "", fmt.Errorf("is a %s image, which is not one a diagram can carry", format)
		}

		if config.Width > maxRemoteImageSide || config.Height > maxRemoteImageSide ||
			config.Width*config.Height > maxRemoteImagePixels {
			return "", fmt.Errorf("is %dx%d pixels, larger than a diagram may carry", config.Width, config.Height)
		}

		return mediaType, nil
	}

	if !errors.Is(err, stdimage.ErrFormat) {
		return "", fmt.Errorf("is not an image that decodes: %w", err)
	}

	if http.DetectContentType(content) != "text/html; charset=utf-8" && bytes.Contains(content, []byte("<svg")) {
		return "image/svg+xml", nil
	}

	return "", errors.New("is not an image")
}
