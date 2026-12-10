package mark_test

import (
	"context"
	"errors"
	"fmt"

	mark "github.com/kovetskiy/mark/v17"
)

// A refused setting names the Config field and the other settings involved,
// so a caller can say which of its own settings to change without parsing the
// message. SettingName words the message in the caller's own names.
func ExampleConfigError() {
	config := mark.Config{
		Files:    "docs/*.md",
		Tracking: mark.TrackingConfig{ManifestPrefix: "team.docs"},
	}

	err := mark.Run(context.Background(), config)

	var refused *mark.ConfigError
	if errors.As(err, &refused) {
		fmt.Println(refused.Field, refused.Fields)
	}
	fmt.Println(err)

	config.SettingName = func(field string) string {
		return map[string]string{"Tracking.ManifestPrefix": "manifest_prefix", "Tracking.TrackPages": "track_pages"}[field]
	}
	fmt.Println(mark.Run(context.Background(), config))
	// Output:
	// Tracking.ManifestPrefix [Tracking.TrackPages]
	// Tracking.ManifestPrefix requires Tracking.TrackPages: it names the page manifest's properties, and nothing else keeps one
	// manifest_prefix requires track_pages: it names the page manifest's properties, and nothing else keeps one
}
