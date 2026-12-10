//go:build unix

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// The flag is a first-effect probe in the real Cobra parser, not an enrollment
// substitute. Startup's disposable flag copies must not execute its Set method.
// Returning an error stops before any business handler or external engine runs.
type m0CreatingFlag struct{ t *testing.T }

func (p m0CreatingFlag) String() string { return "" }
func (p m0CreatingFlag) Type() string   { return "m0-effect" }
func (p m0CreatingFlag) Set(string) error {
	p.t.Helper()
	layout, err := runtimepath.Current()
	if err != nil {
		p.t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(layout.Root, "maintenance", "index.json"))
	if err != nil {
		p.t.Fatalf("first effect has no maintenance scope: %v", err)
	}
	var index struct {
		Cohorts map[string]struct {
			PID                        int
			ID, Nonce, Role            string
			Identity                   procidentity.Identity
			Closing, Finished, Pending bool
			Interests                  []struct{ Root string }
		}
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		p.t.Fatal(err)
	}
	live, err := procidentity.Probe(os.Getpid())
	if err != nil {
		p.t.Fatal(err)
	}
	root, err := os.Getwd()
	if err != nil {
		p.t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		p.t.Fatal(err)
	}
	found := false
	var observed []string
	for key, record := range index.Cohorts {
		if record.PID != os.Getpid() || record.Role != "cli-start" || record.Closing || record.Finished || record.Pending || record.ID != key || record.Nonce == "" || !record.Identity.Matches(live) {
			continue
		}
		for _, interest := range record.Interests {
			observed = append(observed, interest.Root)
			if interest.Root == root {
				found = true
			}
		}
	}
	// Record the interest roots the child actually enrolled, even on a mismatch,
	// so a regression test can name the wrong root instead of only seeing the
	// fatal below.
	if marker := os.Getenv("GO_M0_ROOT_MARKER"); marker != "" {
		dir, err := os.OpenRoot(filepath.Dir(marker))
		if err != nil {
			p.t.Fatal(err)
		}
		defer func() { _ = dir.Close() }()
		if err := dir.WriteFile(filepath.Base(marker), []byte(strings.Join(observed, "\n")), 0600); err != nil {
			p.t.Fatal(err)
		}
	}
	if !found {
		p.t.Fatal("first effect has no live, identity-bound global root interest")
	}
	marker := os.Getenv("GO_M0_EFFECT_MARKER")
	files, err := os.OpenRoot(filepath.Dir(marker))
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	if err := files.WriteFile(filepath.Base(marker), []byte("enrolled before effect\n"), 0600); err != nil {
		p.t.Fatal(err)
	}
	return errors.New("first effect observed after enrollment")
}

func TestM0ExecuteEnrollmentProcess(t *testing.T) {
	if os.Getenv("GO_M0_EFFECT_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg != "m0-effect-child" {
			continue
		}
		rootCmd.PersistentFlags().Var(m0CreatingFlag{t}, "m0-effect-probe", "test first-effect boundary")
		os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
		Execute()
		t.Fatal("Execute returned without reaching the first-effect probe")
	}
	t.Fatal("missing child arguments")
}

// m0PhysicalDir returns an EvalSymlinks'd private temp directory. Each child
// owns its own physical directories; do not use t.Setenv or t.Chdir here because
// the generated route subtests run concurrently.
func m0PhysicalDir(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// m0MarkOwnProject plants a project marker in dir so findProjectRoot resolves to
// dir instead of walking up to a marked ancestor (the host's temp root can sit
// under a directory with .git or .weft). A .git directory is the normal repo
// marker; unlike a .weft directory it does not make
// registerStartupPluginCommands boot the App for every probe.
func m0MarkOwnProject(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
}

// m0ChildEnvironment returns the child's private environment: its own HOME,
// WEFT_HOME and runtime roots, with WEFT_DB cleared so the child resolves its
// store through project-root discovery. The caller supplies the child's cwd.
func m0ChildEnvironment(t *testing.T, selected map[string]string) []string {
	t.Helper()
	home := m0PhysicalDir(t)
	overrides := map[string]string{
		"HOME":                      home,
		"USERPROFILE":               home,
		"WEFT_HOME":                 filepath.Join(home, ".weft"),
		"WEFT_DB":                   "",
		"WEFT_API_TOKEN":            "",
		"WEFT_AUTH_TOKEN":           "",
		"WEFT_AUTH_TOKEN_PATH":      "",
		"WEFT_TENANT_ID":            "",
		"WEFT_WORKER_CREDENTIAL":    "",
		"WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "cold-cache"),
		runtimepath.AuthorityEnv:    m0PhysicalDir(t),
		runtimepath.Env:             m0PhysicalDir(t),
		"GO_M0_INVENTORY_CHILD":     "",
		"GO_M0_EFFECT_CHILD":        "",
		"GO_M0_EFFECT_MARKER":       "",
		"GO_M0_ROOT_MARKER":         "",
	}
	for key, value := range selected {
		overrides[key] = value
	}
	var environment []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[key]; !replaced {
			environment = append(environment, entry)
		}
	}
	for key, value := range overrides {
		environment = append(environment, key+"="+value)
	}
	return environment
}

// m0ExecuteChildFixture creates a private child cwd that is its own project and
// returns it with the child environment.
func m0ExecuteChildFixture(t *testing.T, selected map[string]string) (string, []string) {
	t.Helper()
	return m0ExecuteChildFixtureAt(t, m0PhysicalDir(t), selected)
}

// m0ExecuteChildFixtureAt is m0ExecuteChildFixture with a caller-chosen cwd, so
// a regression test can place the child beneath a marked ancestor.
func m0ExecuteChildFixtureAt(t *testing.T, cwd string, selected map[string]string) (string, []string) {
	t.Helper()
	m0MarkOwnProject(t, cwd)
	return cwd, m0ChildEnvironment(t, selected)
}

// m0RunExecuteEffectChild runs the production first-effect probe child at cwd
// for args. It returns the combined output plus the effect-marker and recorded
// interest-root contents. A failed child still records its roots (written before
// the probe's fatal), which is what a regression test needs to name a wrong root.
func m0RunExecuteEffectChild(t *testing.T, cwd string, args []string) (output, effect, roots []byte, runErr error) {
	t.Helper()
	dir := t.TempDir()
	effectMarker := filepath.Join(dir, "effect")
	rootMarker := filepath.Join(dir, "roots")
	root, environment := m0ExecuteChildFixtureAt(t, cwd, map[string]string{
		"GO_M0_EFFECT_CHILD":  "1",
		"GO_M0_EFFECT_MARKER": effectMarker,
		"GO_M0_ROOT_MARKER":   rootMarker,
	})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	childArgs := []string{"-test.run=^TestM0ExecuteEnrollmentProcess$", "--", "m0-effect-child"}
	childArgs = append(childArgs, args...)
	childArgs = append(childArgs, "--m0-effect-probe=1")
	child := exec.CommandContext(t.Context(), executable, childArgs...)
	child.Dir = root
	child.Env = environment
	output, runErr = child.CombinedOutput()
	effect, _ = os.ReadFile(effectMarker)
	roots, _ = os.ReadFile(rootMarker)
	return output, effect, roots, runErr
}

// m0ObserveExecuteEffectAt runs args under a caller-chosen child cwd and requires
// the first creating effect to be reached already enrolled. It is the shared
// production probe path.
func m0ObserveExecuteEffectAt(t *testing.T, cwd string, args []string) {
	t.Helper()
	output, effect, roots, runErr := m0RunExecuteEffectChild(t, cwd, args)
	if runErr == nil || !bytes.Equal(effect, []byte("enrolled before effect\n")) {
		t.Fatalf("first creating effect was not protected: exit=%v marker=%q roots=%q output=%s",
			runErr, effect, roots, output)
	}
}

// m0ObserveExecuteEffect probes args under a fresh private project cwd.
func m0ObserveExecuteEffect(t *testing.T, args []string) {
	t.Helper()
	m0ObserveExecuteEffectAt(t, m0PhysicalDir(t), args)
}

// Inventory runs in its own process because proxy registration reparents static
// commands. The generated walk must not alter other tests' command tree.
type m0RunnableEntry struct {
	Args   []string
	Reason string
	Hidden bool
}

func TestM0ExecuteCommandInventoryProcess(t *testing.T) {
	if os.Getenv("GO_M0_INVENTORY_CHILD") != "1" {
		return
	}
	if err := bootstrapEmbeddedProxyTools(nil); err != nil {
		t.Fatal(err)
	}
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()
	var entries []m0RunnableEntry
	var walk func(*cobra.Command)
	walk = func(command *cobra.Command) {
		if command.Runnable() {
			entry := m0RunnableEntry{Args: strings.Fields(command.CommandPath())[1:], Hidden: command.Hidden}
			switch {
			case command.DisableFlagParsing:
				entry.Reason = "consumes raw arguments outside parser probe"
			case skipsMaintenanceEnrollment(resolveInvocation(rootCmd, entry.Args)):
				// The read-only allowlist creates no state, so the
				// enrolled-before-effect probe does not apply. Its
				// replacement proof is TestReadOnlyCommandsCreateNoState.
				entry.Reason = "read-only allowlist creates no state"
			case commandOnlyDisplaysHelp(command), command == versionCmd, issuerContextInvocation(resolveInvocation(rootCmd, entry.Args)):
				entry.Reason = "noncreating/static fast path outside global scope"
			}
			entries = append(entries, entry)
		}
		// Commands includes hidden commands; do not filter by help visibility.
		for _, child := range command.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)
	if err := json.NewEncoder(os.Stdout).Encode(entries); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func TestM0ExecuteCommandTreeEnrollmentBeforeEffects(t *testing.T) {
	// This supplements the runtime probe at parsing with the actual pre-parser
	// creating boundaries: App/plugin construction must also follow the hook.
	source, err := os.ReadFile("root.go")
	if err != nil {
		t.Fatal(err)
	}
	if !startupBarrierOrdered(source) {
		t.Error("pre-parser creating work precedes global enrollment")
	}
	root, environment := m0ExecuteChildFixture(t, map[string]string{"GO_M0_INVENTORY_CHILD": "1"})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestM0ExecuteCommandInventoryProcess$")
	child.Dir = root
	child.Env = environment
	var diagnostic bytes.Buffer
	child.Stderr = &diagnostic
	raw, err := child.Output()
	if err != nil {
		t.Fatalf("inventory: %v %s", err, diagnostic.Bytes())
	}
	var entries []m0RunnableEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("inventory: %v %s", err, raw)
	}
	count, hidden := 0, 0
	for _, entry := range entries {
		name := strings.Join(entry.Args, "/")
		if entry.Reason != "" {
			t.Logf("outside probe: %q: %s", name, entry.Reason)
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m0ObserveExecuteEffect(t, entry.Args)
		})
		count++
		if entry.Hidden {
			hidden++
		}
	}
	if count == 0 {
		t.Fatal("empty runnable command inventory")
	}
	t.Logf("probed runnable commands=%d hidden=%d (including embedded dynamic declarations)", count, hidden)
}
