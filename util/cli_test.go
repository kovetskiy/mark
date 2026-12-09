package util

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	mark "github.com/kovetskiy/mark/v17"
	"github.com/kovetskiy/mark/v17/confluence"
	"github.com/kovetskiy/mark/v17/confluence/confluencetest"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func runWithArgs(args []string) error {
	cmd := &cli.Command{
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "title-from-h1"},
			&cli.BoolFlag{Name: "title-from-filename"},
			&cli.StringFlag{Name: "content-appearance"},
			&cli.StringFlag{Name: "d2-output", Value: "png"},
			&cli.FloatFlag{Name: "d2-scale", Value: 1.0},
			&cli.StringFlag{Name: "mermaid-output", Value: "png"},
			&cli.BoolFlag{Name: "mermaid-bundle"},
			&cli.FloatFlag{Name: "mermaid-scale", Value: 1.0},
			&cli.StringFlag{Name: "math-output", Value: "png"},
			&cli.FloatFlag{Name: "math-scale", Value: 2.0},
		},
		Before: checkPublishFlags,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			return nil
		},
	}
	return cmd.Run(context.Background(), args)
}

func TestCheckMutuallyExclusiveTitleFlags(t *testing.T) {
	t.Run("neither flag set", func(t *testing.T) {
		err := runWithArgs([]string{"cmd"})
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("only title-from-h1 set", func(t *testing.T) {
		err := runWithArgs([]string{"cmd", "--title-from-h1"})
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("only title-from-filename set", func(t *testing.T) {
		err := runWithArgs([]string{"cmd", "--title-from-filename"})
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("both flags set", func(t *testing.T) {
		err := runWithArgs([]string{"cmd", "--title-from-h1", "--title-from-filename"})
		if err == nil {
			t.Errorf("expected error, got nil")
		}
	})
}

func TestContentAppearanceFlagValidation(t *testing.T) {
	t.Run("fixed is refused", func(t *testing.T) {
		err := runWithArgs([]string{"cmd", "--content-appearance", "fixed"})
		if err == nil || !strings.Contains(err.Error(), `use "default" for a narrow page`) {
			t.Errorf("expected fixed to be refused, got %v", err)
		}
	})

	t.Run("full-width is accepted", func(t *testing.T) {
		err := runWithArgs([]string{"cmd", "--content-appearance", "full-width"})
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("max is accepted", func(t *testing.T) {
		err := runWithArgs([]string{"cmd", "--content-appearance", "max"})
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("invalid value is rejected", func(t *testing.T) {
		err := runWithArgs([]string{"cmd", "--content-appearance", "nope"})
		if err == nil {
			t.Errorf("expected error, got nil")
		}
	})
}

// Test_setLogLevel covers only that --log-level reaches mark.SetLogLevel; the
// names it takes are logging_test.go's.
func Test_setLogLevel(t *testing.T) {
	type args struct {
		lvl string
	}
	tests := map[string]struct {
		args        args
		want        zerolog.Level
		expectedErr string
	}{
		"invalid": {args: args{lvl: "INVALID"}, expectedErr: "unknown log level: INVALID"},
		"debug":   {args: args{lvl: "DEBUG"}, want: zerolog.DebugLevel},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			prev := zerolog.GlobalLevel()
			t.Cleanup(func() { zerolog.SetGlobalLevel(prev) })
			cmd := &cli.Command{
				Name: "test",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:  "log-level",
						Value: tt.args.lvl,
						Usage: "set the log level. Possible values: TRACE, DEBUG, INFO, WARNING, ERROR, FATAL.",
					},
				},
			}
			err := SetLogLevel(cmd)
			if tt.expectedErr != "" {
				assert.EqualError(t, err, tt.expectedErr)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.want, zerolog.GlobalLevel())
			}
		})
	}
}

// TestMermaidOutputFlagValidation covers the settings that only mean anything
// in one of the two output formats; the format itself is
// TestImageOutputFlagsShareOneRule's.
func TestMermaidOutputFlagValidation(t *testing.T) {
	// The bundle is checked against the normalised value, the one published.
	t.Run("a padded svg takes a bundle", func(t *testing.T) {
		assert.NoError(t, runWithArgs([]string{"cmd", "--mermaid-output", " SVG ", "--mermaid-bundle"}))
	})

	// The scale applies to both formats: it multiplies the pixels of a PNG
	// and the size the page shows an SVG at.
	t.Run("a scale applies to an svg too", func(t *testing.T) {
		assert.NoError(t, runWithArgs([]string{"cmd", "--mermaid-output", "svg", "--mermaid-scale", "2"}))
	})

	t.Run("a bundle needs an svg to go in", func(t *testing.T) {
		assert.Error(t, runWithArgs([]string{"cmd", "--mermaid-output", "png", "--mermaid-bundle"}))
	})

	// Switching a bundle off is not asking for one, so the bundle is read by
	// its value rather than by whether the flag was mentioned.
	t.Run("but switching one off asks for nothing", func(t *testing.T) {
		assert.NoError(t, runWithArgs([]string{"cmd", "--mermaid-output", "png", "--mermaid-bundle=false"}))
	})

	t.Run("and a bundle in an svg is the point", func(t *testing.T) {
		assert.NoError(t, runWithArgs([]string{"cmd", "--mermaid-output", "svg", "--mermaid-bundle"}))
	})
}

// TestImageOutputFlagsShareOneRule: the three --X-output flags take the same
// values, padded or not, and refuse the rest in the same words.
func TestImageOutputFlagsShareOneRule(t *testing.T) {
	for _, name := range imageOutputFlags {
		for _, value := range []string{"png", "svg", " SVG ", "Png\t"} {
			t.Run(name+" accepts "+value, func(t *testing.T) {
				assert.NoError(t, runWithArgs([]string{"cmd", "--" + name, value}))
			})
		}

		for _, value := range []string{"jpeg", "", " "} {
			t.Run(name+" refuses "+value, func(t *testing.T) {
				err := runWithArgs([]string{"cmd", "--" + name, value})
				require.Error(t, err)
				assert.Equal(t, fmt.Sprintf("invalid value for --%s: %q (expected: svg or png)", name, value), err.Error())
			})
		}
	}
}

// TestD2ScaleFlagValidation covers the numbers that are not a scale. Zero
// renders nothing and a negative one renders nonsense; NaN and an infinity are
// worse, because a check written as "not <= 0" lets them both through and they
// reach Chrome as a screenshot scale it cannot use.
func TestD2ScaleFlagValidation(t *testing.T) {
	t.Run("a positive scale is accepted", func(t *testing.T) {
		assert.NoError(t, runWithArgs([]string{"cmd", "--d2-scale", "2"}))
	})

	for _, scale := range []string{"0", "-1", "NaN", "Inf", "+Inf"} {
		t.Run(scale+" is rejected", func(t *testing.T) {
			assert.Error(t, runWithArgs([]string{"cmd", "--d2-scale", scale}))
		})
	}
}

// TestMermaidAndMathScaleFlagValidation is the same for the other two scales.
// Mermaid took any number to the browser, where zero and a negative one waited
// out the render timeout and NaN or an infinity could not be sent at all; math
// quietly drew zero and a negative scale at 2, and let NaN through.
func TestMermaidAndMathScaleFlagValidation(t *testing.T) {
	for _, flag := range []string{"--mermaid-scale", "--math-scale"} {
		t.Run(flag+" accepts a positive scale", func(t *testing.T) {
			assert.NoError(t, runWithArgs([]string{"cmd", flag, "1.5"}))
		})

		for _, scale := range []string{"0", "-1", "NaN", "Inf", "-Inf"} {
			t.Run(flag+" rejects "+scale, func(t *testing.T) {
				err := runWithArgs([]string{"cmd", flag, scale})
				require.Error(t, err)
				assert.Contains(t, err.Error(), flag)
			})
		}
	}
}

// TestRunPublishStopsWhenCancelled: the CLI called mark.Run, which runs under a
// context of its own, so a cancelled one -- which is what Ctrl-C now produces --
// went unnoticed and every file was processed anyway. Cancelled before the first
// file, nothing is compiled and the run says why it stopped.
func TestRunPublishStopsWhenCancelled(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "mark.toml")
	require.NoError(t, os.WriteFile(config, nil, 0o600))

	document := filepath.Join(dir, "page.md")
	require.NoError(t, os.WriteFile(document,
		[]byte("<!-- Space: DOCS -->\n<!-- Title: Page -->\n\nBody.\n"), 0o600))

	restore := log.Logger
	t.Cleanup(func() { log.Logger = restore })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := newCommand("test").Run(ctx, []string{
		"mark", "publish",
		"--config", config,
		"--compile-only",
		"--files", document,
	})

	require.ErrorIs(t, err, context.Canceled)
}

// watchedAfterPublish publishes a page to a Confluence that makes its writers
// watch what they write, and is who watches it afterwards.
func watchedAfterPublish(
	t *testing.T, config string, publish func(server, config, document string) error,
) ([]string, error) {
	t.Helper()

	server := confluencetest.New(t)
	server.SetWatchOnWrite()
	home := server.AddPage("DOCS", "Home", "page", "")
	server.SetHomepage("DOCS", home.ID)
	existing := server.AddPage("DOCS", "Page", "page", home.ID)

	dir := t.TempDir()
	path := writeConfig(t, dir, "mark.toml", config)
	document := filepath.Join(dir, "page.md")
	require.NoError(t, os.WriteFile(document,
		[]byte("<!-- Space: DOCS -->\n<!-- Title: Page -->\n\nBody.\n"), 0o600))

	if err := publish(server.URL, path, document); err != nil {
		return nil, err
	}
	assert.Contains(t, server.Page(existing.ID).Body, "Body.", "the page was published")

	return server.Watchers(existing.ID), nil
}

// TestWatchFlag: publishing leaves the account watching what it wrote, as
// Confluence makes it, unless --watch is false wherever it is given.
func TestWatchFlag(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      map[string]string
		config   string
		args     []string
		watchers []string
	}{
		{name: "by default", watchers: []string{"acct-current"}},
		{name: "--watch=false", args: []string{"--watch=false"}},
		{name: "MARK_WATCH=false", env: map[string]string{"MARK_WATCH": "false"}},
		{name: "watch = false", config: "watch = false\n"},
		{name: "--watch over watch = false", config: "watch = false\n", args: []string{"--watch"},
			watchers: []string{"acct-current"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for key, value := range tc.env {
				t.Setenv(key, value)
			}

			watchers, err := watchedAfterPublish(t, tc.config, func(server, config, document string) error {
				args := []string{"-c", config, "--color", "never", "-u", "user", "-p", "token",
					"publish", "-b", server, "--files", document}
				_, _, err := runMark(t, append(args, tc.args...)...)
				return err
			})
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.watchers, watchers)
		})
	}
}

// An empty MARK_WATCH or watch = "" reads as false, which for a flag that is
// on by default would stop watching without anybody asking.
func TestWatchRefusesAnEmptyValue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    bool
		config string
		want   string
	}{
		{name: "MARK_WATCH", env: true, want: `environment variable "MARK_WATCH" is empty`},
		{name: "configuration file", config: "watch = \"\"\n", want: `at key "watch" is empty`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env {
				t.Setenv("MARK_WATCH", "")
			}

			_, err := watchedAfterPublish(t, tc.config, func(server, config, document string) error {
				_, _, err := runMark(t, "-c", config, "--color", "never", "-u", "user", "-p", "token",
					"publish", "-b", server, "--files", document)
				return err
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// A program that built a command of its own on RunPublish, and no "watch"
// among its flags, leaves watches alone.
func TestWatchWithoutTheFlag(t *testing.T) {
	file := &configFile{path: new(string), settled: true}
	flags := slices.DeleteFunc(append(globalFlags(file), publishFlags(file)...),
		func(flag cli.Flag) bool { return flag.Names()[0] == "watch" })

	watchers, err := watchedAfterPublish(t, "", func(server, config, document string) error {
		cmd := &cli.Command{Name: "mark", Flags: flags, Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := SetUpLogging(cmd); err != nil {
				return err
			}
			return RunPublish(ctx, cmd)
		}}
		_, _, err := captureOutput(t, func() error {
			return cmd.Run(context.Background(), []string{"mark", "-c", config, "--color", "never",
				"-u", "user", "-p", "token", "-b", server, "--files", document})
		})
		return err
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"acct-current"}, watchers)
}

// --watch=false typed on the command line asks for no watch, so an empty
// MARK_WATCH or watch = "" beside it is set aside rather than refused.
func TestWatchFalseOnTheCommandLineOverAnEmptyValue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    bool
		config string
	}{
		{name: "MARK_WATCH", env: true},
		{name: "configuration file", config: "watch = \"\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env {
				t.Setenv("MARK_WATCH", "")
			}

			watchers, err := watchedAfterPublish(t, tc.config, func(server, config, document string) error {
				_, _, err := runMark(t, "-c", config, "--color", "never", "-u", "user", "-p", "token",
					"publish", "-b", server, "--files", document, "--watch=false")
				return err
			})
			require.NoError(t, err)
			assert.Empty(t, watchers)
		})
	}
}

// generated.by names mark's version without the commit the binary's version
// carries, so two builds of a release write the same concepts.
func TestGenerator(t *testing.T) {
	assert.Equal(t, "mark/v17.0.0", generator("v17.0.0@3f2a9c1"))
	assert.Equal(t, "mark/dev", generator("dev@none"))
	assert.Equal(t, "mark/v17.0.0", generator("v17.0.0"))
	assert.Empty(t, generator(""))
	assert.Empty(t, generator("@3f2a9c1"))
}

// TestPublishURLOnAnotherInstanceIsRefused: with a base URL configured, a
// --url on another instance is refused before anything is sent, rather than
// the page with its id on the configured instance being written. The same
// instance written another way still publishes, to the configured base URL.
func TestPublishURLOnAnotherInstanceIsRefused(t *testing.T) {
	noDefaultConfig(t)

	for _, tc := range []struct {
		name    string
		pageURL func(server, id string) string
		refused bool
	}{
		{name: "another host", refused: true, pageURL: func(_, id string) string {
			return "https://b.example/pages/viewpage.action?pageId=" + id
		}},
		{name: "same instance", pageURL: func(server, id string) string {
			return server + "/pages/viewpage.action?pageId=" + id
		}},
		{name: "same instance in capitals, under /wiki", pageURL: func(server, id string) string {
			return strings.ToUpper(server) + "/wiki/spaces/DOCS/pages/" + id + "/Page"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := confluencetest.New(t)
			home := server.AddPage("DOCS", "Home", "page", "")
			server.SetHomepage("DOCS", home.ID)
			existing := server.AddPage("DOCS", "Page", "page", home.ID)

			dir := t.TempDir()
			config := writeConfig(t, dir, "mark.toml", "base-url = \""+server.URL+"\"\n")
			document := filepath.Join(dir, "page.md")
			require.NoError(t, os.WriteFile(document, []byte("Body.\n"), 0o600))

			_, _, err := runMark(t, "-c", config, "--color", "never", "-u", "user", "-p", "token",
				"publish", "--url", tc.pageURL(server.URL, existing.ID), "--files", document)

			if tc.refused {
				require.ErrorIs(t, err, confluence.ErrOtherInstance)
				assert.ErrorContains(t, err, "--url is not a page of the instance the base URL")
				assert.Zero(t, server.CountRequests("PUT", ""), "nothing was written")
				assert.NotContains(t, server.Page(existing.ID).Body, "Body.")
				return
			}
			require.NoError(t, err)
			assert.Contains(t, server.Page(existing.ID).Body, "Body.")
		})
	}
}

// TestPublishURLWithoutPageID: a --url that names a page without its id is
// refused before anything is sent, rather than the document's own headers
// deciding where it goes; a short link, which carries the id, publishes to
// the page it names.
func TestPublishURLWithoutPageID(t *testing.T) {
	noDefaultConfig(t)

	for _, tc := range []struct {
		name    string
		pageURL func(server, id string) string
		refused bool
	}{
		{name: "display form", refused: true, pageURL: func(server, _ string) string {
			return server + "/display/DOCS/Page"
		}},
		{name: "bare id", refused: true, pageURL: func(_, id string) string { return id }},
		{name: "short link", pageURL: func(server, id string) string {
			link, err := confluence.GenerateTinyLink(server, id)
			require.NoError(t, err)
			return link
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := confluencetest.New(t)
			home := server.AddPage("DOCS", "Home", "page", "")
			server.SetHomepage("DOCS", home.ID)
			existing := server.AddPage("DOCS", "Page", "page", home.ID)

			dir := t.TempDir()
			config := writeConfig(t, dir, "mark.toml", "base-url = \""+server.URL+"\"\n")
			document := filepath.Join(dir, "page.md")
			require.NoError(t, os.WriteFile(document,
				[]byte("<!-- Space: DOCS -->\n<!-- Title: Another page -->\n\nBody.\n"), 0o600))

			_, _, err := runMark(t, "-c", config, "--color", "never", "-u", "user", "-p", "token",
				"publish", "--url", tc.pageURL(server.URL, existing.ID), "--files", document)

			if tc.refused {
				require.ErrorIs(t, err, ErrNoPageID)
				assert.Zero(t, server.CountRequests("POST", ""), "no page was created")
				assert.Zero(t, server.CountRequests("PUT", ""), "nothing was written")
				return
			}
			require.NoError(t, err)
			assert.Contains(t, server.Page(existing.ID).Body, "Body.")
			assert.Zero(t, server.CountRequests("POST", "/content"), "no page was created")
		})
	}
}

// TestPublishURLSetAsideOnTheCommandLine: an empty --url sets aside a url the
// configuration file keeps for mark export, and the document's headers name
// the page.
func TestPublishURLSetAsideOnTheCommandLine(t *testing.T) {
	noDefaultConfig(t)

	server := confluencetest.New(t)
	home := server.AddPage("DOCS", "Home", "page", "")
	server.SetHomepage("DOCS", home.ID)

	dir := t.TempDir()
	config := writeConfig(t, dir, "mark.toml",
		"base-url = \""+server.URL+"\"\nurl = \""+server.URL+"/display/DOCS/Home\"\n")
	document := filepath.Join(dir, "page.md")
	require.NoError(t, os.WriteFile(document,
		[]byte("<!-- Space: DOCS -->\n<!-- Title: Another page -->\n\nBody.\n"), 0o600))

	_, _, err := runMark(t, "-c", config, "--color", "never", "-u", "user", "-p", "token",
		"publish", "--files", document)
	require.ErrorIs(t, err, ErrNoPageID)
	assert.ErrorContains(t, err, "configuration file")
	assert.Zero(t, server.CountRequests("POST", ""), "no page was created")

	_, _, err = runMark(t, "-c", config, "--color", "never", "-u", "user", "-p", "token",
		"publish", "--url", "", "--files", document)
	require.NoError(t, err)
	assert.Equal(t, 1, server.CountRequests("POST", "/content"), "the page the headers name was created")
}

// TestDefaultRenderingMatchesTheCommandLine holds mark.DefaultRendering to
// what publish settles on when no rendering flag is given, so the two cannot
// drift apart.
func TestDefaultRenderingMatchesTheCommandLine(t *testing.T) {
	noDefaultConfig(t)
	for _, name := range []string{
		"MARK_FEATURES", "MARK_MERMAID_ENGINE", "MARK_MERMAID_SCALE", "MARK_MERMAID_OUTPUT",
		"MARK_D2_OUTPUT", "MARK_D2_SCALE", "MARK_MATH_OUTPUT", "MARK_MATH_SCALE",
	} {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}

	cmd := parseCommandLine(t, "mark", "publish", "--files", "a.md")

	got, err := renderingConfig(cmd)
	require.NoError(t, err)
	assert.Equal(t, mark.DefaultRendering(), got)
}
