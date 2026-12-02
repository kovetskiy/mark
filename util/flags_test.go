package util

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	markdown "github.com/kovetskiy/mark/v17/markdown"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

// TestConfigFileCheck covers the reason issue #613 was so hard to diagnose.
//
// Settings are read from the file lazily, one flag at a time, so a file that
// cannot be parsed yields nothing at all and says nothing about it. Every
// setting disappears at once, and the first sign of trouble is whichever
// required value went with them -- which is how an unquoted list produces
// "confluence password should be specified".
func TestConfigFileCheck(t *testing.T) {
	noDefaultConfig(t)

	write := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "mark.toml")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}

	run := func(t *testing.T, args ...string) error {
		t.Helper()
		file := newConfigFile(new(string))
		cmd := &cli.Command{
			Flags:  globalFlags(file),
			Action: func(context.Context, *cli.Command) error { return nil },
		}
		mustParse(t, cmd, args...)
		return file.check()
	}

	t.Run("a file that cannot be parsed is reported", func(t *testing.T) {
		path := write(t, "username = \"u\"\nfeatures = [frontmatter,mention]\n")
		err := run(t, "mark", "--config", path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("%q", path), "the message must name the file")
		assert.Contains(t, err.Error(), "line 2", "and where in it to look")
	})

	t.Run("a valid file passes", func(t *testing.T) {
		path := write(t, "username = \"u\"\npassword = \"p\"\nbase-url = \"http://example.invalid\"\n")
		assert.NoError(t, run(t, "mark", "--config", path))
	})

	t.Run("a named file that is absent is reported", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "nope.toml")
		err := run(t, "mark", "--config", missing)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not exist")
	})

	t.Run("nothing at the default location is fine", func(t *testing.T) {
		// The overwhelmingly common case: no config file, everything passed as
		// flags. Complaining here would break every such invocation.
		assert.NoError(t, run(t, "mark"))
	})
}

// mustParse runs a command far enough to populate its flags.
func mustParse(t *testing.T, cmd *cli.Command, args ...string) *cli.Command {
	t.Helper()
	var parsed *cli.Command
	cmd.Action = func(_ context.Context, c *cli.Command) error {
		parsed = c
		return nil
	}
	require.NoError(t, cmd.Run(context.Background(), args))
	require.NotNil(t, parsed)
	return parsed
}

// parseCommandLine runs mark's own command line -- global flags, commands, the
// configuration file and all -- far enough to resolve every flag, and returns
// the command that would have run.
func parseCommandLine(t *testing.T, args ...string) *cli.Command {
	t.Helper()

	var parsed *cli.Command
	capture := func(_ context.Context, c *cli.Command) error {
		parsed = c
		return nil
	}
	cmd := buildCommand("test", capture, capture)

	require.NoError(t, cmd.Run(context.Background(), args))
	require.NotNil(t, parsed)

	return parsed
}

// The configuration file and the environment are read once per process, as
// mark itself reads them, and a case changes both. Each case below therefore
// resolves its flags in a subprocess.

// TestConfigSubprocess is the worker for the cases below and does nothing
// unless a parent names it.
func TestConfigSubprocess(t *testing.T) {
	wanted := os.Getenv("MARK_TEST_FLAGS")
	if wanted == "" {
		t.Skip("not a subprocess case")
	}

	args := []string{"mark"}
	if extra := os.Getenv("MARK_TEST_ARGS"); extra != "" {
		var extraArgs []string
		require.NoError(t, json.Unmarshal([]byte(extra), &extraArgs))
		args = append(args, extraArgs...)
	}

	parsed := parseCommandLine(t, args...)

	resolved := map[string]string{}
	for _, name := range strings.Split(wanted, ",") {
		resolved[name] = fmt.Sprint(parsed.Value(name))
	}

	encoded, err := json.Marshal(resolved)
	require.NoError(t, err)

	fmt.Printf("\nRESOLVED%sRESOLVED\n", encoded)
}

// resolveFlags runs TestConfigSubprocess in a fresh process and returns what
// the named flags came out as.
func resolveFlags(t *testing.T, environment map[string]string, names []string, args ...string) map[string]string {
	t.Helper()

	encodedArgs, err := json.Marshal(args)
	require.NoError(t, err)

	worker := exec.Command(os.Args[0], "-test.run=^TestConfigSubprocess$", "-test.v")
	worker.Env = append(os.Environ(),
		"MARK_TEST_FLAGS="+strings.Join(names, ","),
		"MARK_TEST_ARGS="+string(encodedArgs),
	)
	for name, value := range environment {
		worker.Env = append(worker.Env, name+"="+value)
	}

	output, err := worker.CombinedOutput()
	require.NoError(t, err, string(output))

	_, after, found := strings.Cut(string(output), "RESOLVED")
	require.True(t, found, "worker printed no result: %s", output)
	encoded, _, found := strings.Cut(after, "RESOLVED")
	require.True(t, found, "worker printed no result: %s", output)

	var resolved map[string]string
	require.NoError(t, json.Unmarshal([]byte(encoded), &resolved))

	return resolved
}

func writeConfig(t *testing.T, dir, name, content string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

// TestConfigFromTheEnvironmentAppliesToEveryFlag: every other flag finds the
// configuration file through a pointer to the "config" flag's destination,
// which is filled in as the flags are resolved -- in the order they are
// declared. "config" sat at index 17, so every flag declared before it looked
// for its TOML value while that pointer was still empty.
//
// A path on the command line happened to survive that. One in MARK_CONFIG did
// not, so "MARK_CONFIG=/etc/mark.toml mark" silently ignored files, username,
// password, url, base-url and log-level while honouring space, parents
// and features -- and the only sign of it was the misleading "confluence
// password should be specified using -p flag".
func TestConfigFromTheEnvironmentAppliesToEveryFlag(t *testing.T) {
	path := writeConfig(t, t.TempDir(), "mark.toml",
		"files = \"from-config.md\"\nusername = \"cfguser\"\n"+
			"password = \"cfgpass\"\nspace = \"CFG\"\n")

	resolved := resolveFlags(t,
		map[string]string{"MARK_CONFIG": path},
		[]string{"files", "username", "password", "space"},
		"publish",
	)

	// Declared after "config", and honoured even before the fix.
	assert.Equal(t, "CFG", resolved["space"])

	// Declared before it, and silently dropped.
	assert.Equal(t, "from-config.md", resolved["files"])
	assert.Equal(t, "cfguser", resolved["username"])
	assert.Equal(t, "cfgpass", resolved["password"])
}

// TestConfigOnTheCommandLineStillWins: the environment must not overtake a path
// the caller named explicitly.
func TestConfigOnTheCommandLineStillWins(t *testing.T) {
	dir := t.TempDir()
	fromEnv := writeConfig(t, dir, "env.toml", "username = \"env\"\n")
	fromFlag := writeConfig(t, dir, "flag.toml", "username = \"flag\"\n")

	resolved := resolveFlags(t,
		map[string]string{"MARK_CONFIG": fromEnv},
		[]string{"username", "config"},
		"publish", "--config", fromFlag,
	)

	assert.Equal(t, "flag", resolved["username"])
	assert.Equal(t, fromFlag, resolved["config"])
}

// withoutConfigDir is an environment in which os.UserConfigDir has no answer:
// a minimal container, or a systemd unit, with neither variable set.
var withoutConfigDir = map[string]string{"HOME": "", "XDG_CONFIG_HOME": ""}

func skipWithoutUnixConfigDir(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("the user config directory does not come from $HOME here")
	}
}

// userConfigDir is the directory os.UserConfigDir answers with once home is
// $HOME and XDG_CONFIG_HOME is empty: $HOME/.config on Linux and the BSDs,
// $HOME/Library/Application Support on macOS.
func userConfigDir(t *testing.T, home string) string {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	dir, err := os.UserConfigDir()
	require.NoError(t, err)

	return dir
}

// TestConfigFilePathWithoutAConfigDir: the default is evaluated while the flags
// are declared, so it used to log.Fatal during package initialisation and take
// every invocation down with it -- --version and --help included.
func TestConfigFilePathWithoutAConfigDir(t *testing.T) {
	skipWithoutUnixConfigDir(t)
	for name, value := range withoutConfigDir {
		t.Setenv(name, value)
	}

	assert.Empty(t, ConfigFilePath())
}

// TestFlagsResolveWithoutAConfigDir drives the same thing through a fresh
// process, which is the only place it ever failed: before the fix the worker
// exited with status 1 before a single flag was read.
func TestFlagsResolveWithoutAConfigDir(t *testing.T) {
	skipWithoutUnixConfigDir(t)

	t.Run("there is no default file", func(t *testing.T) {
		resolved := resolveFlags(t, withoutConfigDir, []string{"config"}, "publish")
		assert.Empty(t, resolved["config"])
	})

	t.Run("a named file is still read", func(t *testing.T) {
		path := writeConfig(t, t.TempDir(), "mark.toml", "username = \"cfguser\"\n")
		resolved := resolveFlags(t, withoutConfigDir, []string{"config", "username"}, "publish", "--config", path)
		assert.Equal(t, path, resolved["config"])
		assert.Equal(t, "cfguser", resolved["username"])
	})
}

// TestConfigFileCheckAcceptsNoDefault: with no default, having no file at all
// is still the ordinary case and must not be reported.
func TestConfigFileCheckAcceptsNoDefault(t *testing.T) {
	assert.NoError(t, newConfigFile(new(string)).check())
}

// TestFeaturesRejectsAnUnknownName: every feature is read with a plain
// slices.Contains where it takes effect, so a misspelling was indistinguishable
// from a feature deliberately left off -- "--features=mermaidd" published the
// page with mermaid quietly not running, and said nothing.
func TestFeaturesRejectsAnUnknownName(t *testing.T) {
	cmd := &cli.Command{Flags: publishFlags(newConfigFile(new(string)))}
	_, err := checkPublishFlags(mustParseArgs(t, cmd, "mark", "--features", "mermaidd"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "mermaidd", "the message names the value")
	assert.Contains(t, err.Error(), "mermaid", "and what was expected instead")
}

// TestFeaturesRejectsAnUntrimmedName: --features "math, mermaid" hands the
// second one over with its leading space still attached, and it goes
// unrecognised where it is read. Saying so beats switching it off in silence.
func TestFeaturesRejectsAnUntrimmedName(t *testing.T) {
	cmd := &cli.Command{Flags: publishFlags(newConfigFile(new(string)))}
	_, err := checkPublishFlags(mustParseArgs(t, cmd, "mark", "--features", "math, mermaid"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "features")
}

// TestFeaturesAcceptsEveryKnownName guards the list against drifting from the
// names the code actually looks for.
func TestFeaturesAcceptsEveryKnownName(t *testing.T) {
	for _, feature := range markdown.KnownFeatures() {
		t.Run(feature, func(t *testing.T) {
			cmd := &cli.Command{Flags: publishFlags(newConfigFile(new(string)))}
			_, err := checkPublishFlags(mustParseArgs(t, cmd, "mark", "--features", feature))
			assert.NoError(t, err)
		})
	}
}

// mustParseArgs is mustParse with the context checkPublishFlags wants alongside.
func mustParseArgs(t *testing.T, cmd *cli.Command, args ...string) (context.Context, *cli.Command) {
	t.Helper()

	return context.Background(), mustParse(t, cmd, args...)
}

// TestSplitParentsDropsEmptyFields: a delimiter is a separator, not a parent.
// "/A/B" split to ["", "A", "B"], and the guard that consumes this checks only
// element zero -- so a leading delimiter silently discarded the whole list and
// the page published under whatever ancestry the document itself named. "A//B"
// and "A/B/" went the other way and put a parent with no title into the chain,
// which ancestry resolution looks up and, finding nothing, creates.
func TestSplitParentsDropsEmptyFields(t *testing.T) {
	for _, test := range []struct {
		name     string
		written  string
		expected []string
	}{
		{"plain", "A/B", []string{"A", "B"}},
		{"leading", "/A/B", []string{"A", "B"}},
		{"trailing", "A/B/", []string{"A", "B"}},
		{"doubled", "A//B", []string{"A", "B"}},
		{"only delimiters", "//", nil},
		{"empty", "", nil},
		{"spaced", "Parent / Sub", []string{"Parent", "Sub"}},
		{"padded", "  A/B\t", []string{"A", "B"}},
		{"blank field", "A/ /B", []string{"A", "B"}},
		{"single", "A", []string{"A"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, splitParents(test.written, "/"))
		})
	}
}

// TestImageAlignIsCheckedBeforeAnythingIsCreated: --content-appearance and
// --math-output are both checked here, and --image-align was not -- it was
// validated inside the publish, after CreatePage and after attachments had
// gone up. A misspelling therefore left an empty page in Confluence and then
// failed the run.
func TestImageAlignIsCheckedBeforeAnythingIsCreated(t *testing.T) {
	cmd := &cli.Command{Flags: publishFlags(newConfigFile(new(string)))}
	_, err := checkPublishFlags(mustParseArgs(t, cmd, "mark", "--image-align", "centre"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "centre")
	assert.Contains(t, err.Error(), "center")
}

func TestImageMaxWidthRefusesANegativeWidth(t *testing.T) {
	cmd := &cli.Command{Flags: publishFlags(newConfigFile(new(string)))}
	_, err := checkPublishFlags(mustParseArgs(t, cmd, "mark", "--image-max-width", "-5"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--image-max-width")
}

// A cap needs a display width, and --image-fit publishes none.
func TestImageFitRefusesAMaxWidth(t *testing.T) {
	cmd := &cli.Command{Flags: publishFlags(newConfigFile(new(string)))}
	_, err := checkPublishFlags(mustParseArgs(t, cmd, "mark", "--image-fit", "--image-max-width", "900"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--image-fit")
	assert.Contains(t, err.Error(), "--image-max-width")

	_, err = checkPublishFlags(mustParseArgs(t, cmd, "mark", "--image-fit"))
	require.NoError(t, err)
}

func TestExportImageMaxWidthRefusesANegativeWidth(t *testing.T) {
	cmd := &cli.Command{Flags: exportFlags(newConfigFile(new(string)))}
	_, err := CheckExportFlags(mustParseArgs(t, cmd, "mark", "--page-id", "1", "--image-max-width", "-5"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--image-max-width")
}

func TestImageAlignAcceptsWhatItDocuments(t *testing.T) {
	for _, align := range []string{"left", "center", "right", "CENTER", " right "} {
		t.Run(align, func(t *testing.T) {
			cmd := &cli.Command{Flags: publishFlags(newConfigFile(new(string)))}
			_, err := checkPublishFlags(mustParseArgs(t, cmd, "mark", "--image-align", align))
			assert.NoError(t, err)
		})
	}
}
