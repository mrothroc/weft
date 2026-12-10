package runtime

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// helpTierPluginManifest declares a PROJECT-TIER plugin that shadows the
// bundled `code` tool, adding a property no bundled or embedded plugin
// declares.
//
// Shadowing is essential, not incidental. A tool only a higher tier declares
// does not reproduce the defect: the bootstrap tree never learns the name, so
// `rootCmd.Find` fails, `startupHelpRequested` answers false, and the ordinary
// live-registration path runs and renders correct help. (Measured on
// unmodified main: a project-tier-only tool reports `unknown command` there
// too, so a test built on one would assert a scenario that never worked.)
//
// The defect only appears when BOTH tiers declare the name — then the
// bootstrap tree resolves it, the help predicate answers true, live
// registration is skipped, and whatever the bootstrap built is what renders.
// That is exactly `code review` with a bundled and an installed plugin both
// declaring `code`.
const helpTierPluginManifest = `{
  "name": "help-tier-probe",
  "version": "0.0.1",
  "description": "project-tier probe for the help composition guard",
  "transport": "stdio",
  "binary": "weft",
  "entry_point": "weft",
  "bundle": {
    "tools": [{
      "name": "code",
      "description": "project-tier shadow of the bundled code tool",
      "schema": {
        "type": "object",
        "properties": {
          "action": {"type": "string", "enum": ["review"]},
          "tier_only_flag": {"type": "string", "description": "declared only by the project-tier plugin"}
        }
      }
    }]
  }
}`

// TestHelpRendersActivePluginFlags asserts that help for a project-tier
// plugin's action shows that plugin's flag.
func TestHelpRendersActivePluginFlags(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	weftDir := filepath.Join(home, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"basic"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The project carries the weft init marker; its plugin is project tier.
	pluginDir := filepath.Join(project, ".weft", "plugins", "help-tier-probe")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(helpTierPluginManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, project)

	runHelp := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(e2eutil.HeadBinary(t, "help composition"), args...)
		cmd.Dir = project
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=" + os.Getenv("PATH"),
			"WEFT_NO_KEYCHAIN=1",
		}
		var out, errBuf strings.Builder
		cmd.Stdout = &out
		cmd.Stderr = &errBuf
		// `--help` exits 0; a non-zero exit means help did not render and the
		// assertions below would be reading an empty or error string.
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v --help: %v\nstdout=%s\nstderr=%s", args, err, out.String(), errBuf.String())
		}
		return out.String() + errBuf.String()
	}

	output := runHelp("code", "review", "--help")

	// Guard the guard FIRST: an empty or error capture must not silently
	// satisfy the absence assertion below.
	if !strings.Contains(output, "Usage:") {
		t.Fatalf("help output does not look like rendered help; the assertions below would be vacuous:\n%s", output)
	}

	if !strings.Contains(output, "--tier-only-flag") {
		t.Fatalf("help for a project-tier plugin's action does not show that plugin's flag.\n"+
			"The pre-dispatch tree rendered by --help is built from a lower tier than the one that "+
			"serves the command, so help is describing a different plugin than the one dispatch uses.\n"+
			"Got:\n%s", output)
	}

	// Positive control on the same instrument: a flag that exists nowhere must
	// be absent. Without this, a rendering that emitted everything — or an
	// assertion reading the wrong buffer — would look like a pass.
	const neverDeclared = "--no-plugin-declares-this-flag"
	if strings.Contains(output, neverDeclared) {
		t.Fatalf("control failed: %s appears in help though no plugin declares it; "+
			"the presence assertion above proves nothing.\nGot:\n%s", neverDeclared, output)
	}
}

func TestHelpListsCoreQuest(t *testing.T) {
	binary := e2eutil.HeadBinary(t, "quest help composition")
	home := t.TempDir()
	run := func(t *testing.T, dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=/usr/bin:/bin",
			"WEFT_NO_KEYCHAIN=1",
			"WEFT_API_URL=",
		}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("weft %q: %v\nstdout=%s\nstderr=%s", args, err, output, &stderr)
		}
		return string(output)
	}

	t.Run("initialized_project", func(t *testing.T) {
		project := t.TempDir()
		e2eutil.MarkProjectInitialized(t, project)
		help := topLevelHelpCommands(run(t, project, "--help"))
		completion := make(map[string]bool)
		for line := range strings.SplitSeq(run(t, project, "__complete", ""), "\n") {
			if line != "" && !strings.HasPrefix(line, ":") {
				name, _, _ := strings.Cut(line, "\t")
				completion[name] = true
			}
		}
		if !help["tasks"] || !completion["tasks"] {
			t.Fatalf("expected tasks in both command sets; help=%v completion=%v",
				slices.Sorted(maps.Keys(help)), slices.Sorted(maps.Keys(completion)))
		}
		if !completion["quest"] {
			t.Fatal("live completion does not list quest")
		}
		const undeclared = "no-such-weft-command"
		if help[undeclared] || completion[undeclared] {
			t.Fatalf("control failed: a command that was never declared appeared: %s", undeclared)
		}

		onlyIn := func(left, right map[string]bool) []string {
			var diff []string
			for _, name := range slices.Sorted(maps.Keys(left)) {
				if !right[name] {
					diff = append(diff, name)
				}
			}
			return diff
		}
		helpOnly, completionOnly := onlyIn(help, completion), onlyIn(completion, help)
		t.Logf("help=%d completion=%d help-only=%v completion-only=%v",
			len(help), len(completion), helpOnly, completionOnly)
		if len(helpOnly)+len(completionOnly) != 0 {
			t.Fatal("top-level help and completion command sets differ")
		}
	})

	t.Run("empty_directory", func(t *testing.T) {
		dir := t.TempDir()
		help := topLevelHelpCommands(run(t, dir, "--help"))
		if !help["tasks"] {
			t.Fatalf("expected tasks in rendered help; got %v", slices.Sorted(maps.Keys(help)))
		}
		if help["quest"] {
			t.Error("weft --help lists quest outside an initialized project")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("weft --help wrote to the empty directory: %v", entries)
		}
		t.Log("weft --help left the directory empty")
	})
}

func topLevelHelpCommands(output string) map[string]bool {
	_, commands, _ := strings.Cut(output, "\nAvailable Commands:\n")
	names := make(map[string]bool)
	for line := range strings.SplitSeq(commands, "\n") {
		fields := strings.Fields(line)
		if !strings.HasPrefix(line, "  ") || len(fields) == 0 {
			break
		}
		names[fields[0]] = true
	}
	return names
}
