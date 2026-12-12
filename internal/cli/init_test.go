package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
)

// stubLookPath sets up a mock lookPathFunc and isInteractiveFunc for tests.
// Returns a cleanup function to restore originals.
func stubLookPath(t *testing.T, found map[string]string) func() {
	t.Helper()
	origLookPath := lookPathFunc
	origIsInteractive := isInteractiveFunc

	lookPathFunc = func(name string) (string, error) {
		if path, ok := found[name]; ok {
			return path, nil
		}
		return "", fmt.Errorf("not found: %s", name)
	}
	// Default to non-interactive in tests.
	isInteractiveFunc = func(*os.File) bool { return false }

	return func() {
		lookPathFunc = origLookPath
		isInteractiveFunc = origIsInteractive
	}
}

func chdirForTest(t *testing.T, dir string) {
	t.Helper()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origDir); err != nil {
			t.Fatalf("restore working directory: %v", err)
		}
	})
}

func TestWeftInit_CreatesDirectory(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Call runInit directly to bypass PersistentPreRunE.
	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	// Verify .weft/ directory was created.
	weftDir := filepath.Join(tmpDir, ".weft")
	info, err := os.Stat(weftDir)
	if err != nil {
		t.Fatalf(".weft directory was not created: %v", err)
	}
	if !info.IsDir() {
		t.Fatal(".weft should be a directory")
	}

	// Verify .weft/workflows/ directory was created.
	workflowsDir := filepath.Join(weftDir, "workflows")
	info, err = os.Stat(workflowsDir)
	if err != nil {
		t.Fatalf(".weft/workflows directory was not created: %v", err)
	}
	if !info.IsDir() {
		t.Fatal(".weft/workflows should be a directory")
	}

	// Verify output message.
	output := buf.String()
	if !strings.Contains(output, "Initialized weft project in") {
		t.Errorf("expected success message, got: %s", output)
	}
	for _, want := range []string{"weft docs get --topic multi-executor", "weft projects create --name <name>"} {
		if !strings.Contains(output, want) {
			t.Errorf("expected %q in output, got: %s", want, output)
		}
	}
	for _, absent := range []string{"No executors detected on PATH", "Executor detection results", "add-executor"} {
		if strings.Contains(output, absent) {
			t.Errorf("default output should omit %q, got: %s", absent, output)
		}
	}
}

func TestWeftInit_AlreadyExists(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Pre-create .weft/ directory.
	if err := os.MkdirAll(filepath.Join(tmpDir, ".weft"), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit should not fail: %v", err)
	}

	// An empty .weft is a partial .weft: init must complete the layout
	// rather than report it as untouched.
	output := buf.String()
	if strings.Contains(output, "Already initialized") {
		t.Errorf("partial .weft must not report 'Already initialized', got: %s", output)
	}
	if !strings.Contains(output, "config.json") {
		t.Errorf("completion message should name what was missing, got: %s", output)
	}
}

// TestWeftInit_PartialWeftCompletesLayout covers a .weft that already holds
// unrelated runtime state (the common HOME-is-the-project case): init must
// complete the missing layout without disturbing what was already there.
func TestWeftInit_PartialWeftCompletesLayout(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	// The runtime root comes from its one owner, so this fixture does not
	// derive runtime paths of its own.
	layout, err := runtimepath.Resolve("", tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	runtimeDir := layout.Root
	if err := os.MkdirAll(filepath.Join(runtimeDir, "workers"), 0755); err != nil {
		t.Fatal(err)
	}
	keepPath := filepath.Join(runtimeDir, "keep.bin")
	keepBytes := []byte{0x00, 0x01, 0xfe, 0xff, 'w', 'e', 'f', 't'}
	if err := os.WriteFile(keepPath, keepBytes, 0640); err != nil {
		t.Fatal(err)
	}
	before := snapshotTree(t, runtimeDir)

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	weftDir := filepath.Join(tmpDir, ".weft")
	for _, name := range []string{"config.json", projectMarker, filepath.Join("workflows", "default.yaml")} {
		if !regularProjectEntry(weftDir, name) {
			t.Errorf("expected %s to exist after completing a partial .weft", name)
		}
	}

	after := snapshotTree(t, runtimeDir)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("runtime/ tree changed: before=%v after=%v", before, after)
	}
	gotBytes, err := os.ReadFile(keepPath)
	if err != nil {
		t.Fatalf("read preserved runtime file: %v", err)
	}
	if string(gotBytes) != string(keepBytes) {
		t.Errorf("runtime file bytes changed: got %q want %q", gotBytes, keepBytes)
	}

	output := buf.String()
	if !strings.Contains(output, "Completed the weft project") {
		t.Errorf("expected completion message, got: %s", output)
	}
	if !strings.Contains(output, "config.json") {
		t.Errorf("completion message should name config.json, got: %s", output)
	}
	if strings.Contains(output, "Already initialized") {
		t.Errorf("partial .weft must not report 'Already initialized', got: %s", output)
	}
}

// TestWeftInit_FullyInitializedIsUntouched pins the no-op path: a project with
// the marker and config.json already present keeps every entry untouched and
// reports that it was already initialized.
func TestWeftInit_FullyInitializedIsUntouched(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("first runInit failed: %v", err)
	}

	weftDir := filepath.Join(tmpDir, ".weft")
	before := snapshotTree(t, weftDir)
	configPath := filepath.Join(weftDir, "config.json")
	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}

	cmd2 := &cobra.Command{}
	buf := new(strings.Builder)
	cmd2.SetOut(buf)
	if err := runInit(cmd2, nil); err != nil {
		t.Fatalf("second runInit failed: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Already initialized") {
		t.Errorf("fully initialized project should report 'Already initialized', got: %s", output)
	}

	after := snapshotTree(t, weftDir)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("fully initialized .weft changed: before=%v after=%v", before, after)
	}
	configAfter, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(configAfter) != string(configBefore) {
		t.Error("config.json bytes changed on a second init")
	}
}

func TestWeftInit_CreatesConfig(t *testing.T) {
	// Deployment mode is retired: `weft init` writes an empty config object and
	// never a "mode" key.
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	home := t.TempDir()
	t.Setenv("HOME", home)

	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	configPath := filepath.Join(tmpDir, ".weft", "config.json")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("config.json was not created: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("config.json is not valid JSON: %v", err)
	}
	if _, ok := raw["mode"]; ok {
		t.Errorf("generated config.json must not contain a 'mode' key; got %v", raw)
	}
}

func TestWeftInit_GeneratedConfigResolves(t *testing.T) {
	// The generated config must Resolve cleanly with no deployment mode.
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	home := t.TempDir()
	t.Setenv("HOME", home)

	project := t.TempDir()
	chdirForTest(t, project)

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	resolved, err := config.Resolve(project)
	if err != nil {
		t.Fatalf("Resolve generated project config: %v", err)
	}
	if resolved.Mode != "" {
		t.Errorf("resolved.Mode = %q, want empty (deployment mode retired)", resolved.Mode)
	}
}

func TestWeftInit_CreatesDefaultWorkflow(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	// Verify .weft/workflows/default.yaml was created.
	workflowPath := filepath.Join(tmpDir, ".weft", "workflows", "default.yaml")
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("default.yaml was not created: %v", err)
	}

	want, err := defaultWorkflowYAML(tmpDir, nil)
	if err != nil {
		t.Fatalf("defaultWorkflowYAML failed: %v", err)
	}
	if string(data) != string(defaultWorkflowFile(want)) {
		t.Error("default.yaml content is not the guidance header plus the bundled software-engineering process")
	}
}

// TestWeftInit_WorkflowLoadsBackAfterInit proves a freshly initialized project
// resolves a valid, gate-bearing workflow through the real tier-2 loader, not
// only that the written bytes equal the provider's. It also pins where those
// bytes come from: the sdlc-contract software-engineering lifecycle.
func TestWeftInit_WorkflowLoadsBackAfterInit(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	chdirForTest(t, tmpDir)

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	workflowPath := filepath.Join(tmpDir, ".weft", "workflows", "default.yaml")
	written, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("default.yaml was not created: %v", err)
	}

	// Tier 2 resolution from the initialized project root, through the same
	// loader the runtime uses. This is the path `weft init` output must survive:
	// the loader validates gate metadata but, unlike tier 1, does not reject a
	// non-empty gate body.
	file, err := process.LoadProjectWorkflowFile(tmpDir)
	if err != nil {
		t.Fatalf("LoadProjectWorkflowFile(%q) failed after weft init: %v", tmpDir, err)
	}
	if file == nil {
		t.Fatal("LoadProjectWorkflowFile returned nil after weft init: no workflow resolved")
	}
	if file.Tier != 2 {
		t.Errorf("resolved tier = %d, want 2 (.weft/workflows/default.yaml)", file.Tier)
	}
	if len(file.Definition.States) < 4 {
		t.Errorf("resolved workflow has %d states, want at least 4", len(file.Definition.States))
	}
	if len(file.Definition.Gates) == 0 {
		t.Error("resolved workflow declares no gates; the shipped default is gate-bearing")
	}

	// Provenance: init copies the sdlc-contract lifecycle.
	if got := string(written); got != string(defaultWorkflowFile(readRepoFile(t, repoRelative(t, "sdlc-contract", "workflows", "software-engineering.yaml")))) {
		t.Error("weft init no longer writes the sdlc-contract software-engineering lifecycle")
	}
}

// repoRelative resolves a path from the repository root. Tests in this package
// run with the working directory set to the package directory.
func repoRelative(t *testing.T, elems ...string) string {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Join(append([]string{filepath.Dir(here), "..", ".."}, elems...)...)
}

func TestWeftInit_DoesNotOverwriteExistingWorkflow(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Pre-create the workflow file with custom content.
	workflowsDir := filepath.Join(tmpDir, ".weft", "workflows")
	if err := os.MkdirAll(workflowsDir, 0755); err != nil {
		t.Fatal(err)
	}
	customContent := []byte("# my custom workflow\n")
	workflowPath := filepath.Join(workflowsDir, "default.yaml")
	if err := os.WriteFile(workflowPath, customContent, 0644); err != nil {
		t.Fatal(err)
	}

	// Running init on this partial .weft completes the layout without
	// touching the file.
	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}

	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("failed to read workflow file: %v", err)
	}
	if string(data) != string(customContent) {
		t.Error("init overwrote existing custom workflow file")
	}
}

// --- Executor detection tests ---

func TestInitDevNullIsNotInteractive(t *testing.T) {
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if isInteractive(input) {
		t.Errorf("isInteractive reported %s as a terminal", os.DevNull)
	}
}

func TestInitDevNullIsCLIOnlyOutput(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	chdirForTest(t, root)
	t.Cleanup(stubLookPath(t, map[string]string{"codex": "/test/codex", "pi": "/test/pi"}))
	isInteractiveFunc = isInteractive
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	old := os.Stdin
	os.Stdin = input
	defer func() { os.Stdin = old }()

	cmd := &cobra.Command{}
	out := new(strings.Builder)
	cmd.SetOut(out)
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit failed: %v", err)
	}
	output := out.String()
	if strings.Contains(output, "[y/N]") {
		t.Errorf("unexpected interactive prompt in output:\n%s", output)
	}
	for _, absent := range []string{"Executor detection results:", "Detected executors:", "add-executor", "weft install"} {
		if strings.Contains(output, absent) {
			t.Errorf("non-interactive output should omit %q:\n%s", absent, output)
		}
	}
	for _, want := range []string{"weft docs get --topic multi-executor", "weft projects create --name <name>"} {
		if !strings.Contains(output, want) {
			t.Errorf("output missing %q: %q", want, output)
		}
	}
	if !strings.HasSuffix(output, nextCLIAction) {
		t.Errorf("output must end with the next CLI command %q:\n%s", nextCLIAction, output)
	}
}

func TestInit_DetectsExecutors(t *testing.T) {
	t.Run("detects_codex_on_PATH", func(t *testing.T) {
		cleanup := stubLookPath(t, map[string]string{
			"codex": "/usr/local/bin/codex",
		})
		defer cleanup()

		detected := DetectExecutors()

		var codex *DetectedExecutor
		for i := range detected {
			if detected[i].Name == "codex" {
				codex = &detected[i]
				break
			}
		}
		if codex == nil {
			t.Fatal("codex should be in detection results")
		}
		if !codex.Detected {
			t.Error("codex should be detected when on PATH")
		}
		if codex.Path != "/usr/local/bin/codex" {
			t.Errorf("expected path /usr/local/bin/codex, got %q", codex.Path)
		}
		if codex.Adapter != "codex" {
			t.Errorf("expected adapter 'codex', got %q", codex.Adapter)
		}
	})

	t.Run("detects_pi_on_PATH", func(t *testing.T) {
		cleanup := stubLookPath(t, map[string]string{
			"pi": "/opt/bin/pi",
		})
		defer cleanup()

		detected := DetectExecutors()

		var pi *DetectedExecutor
		for i := range detected {
			if detected[i].Name == "pi" {
				pi = &detected[i]
				break
			}
		}
		if pi == nil {
			t.Fatal("pi should be in detection results")
		}
		if !pi.Detected {
			t.Error("pi should be detected when on PATH")
		}
		if pi.Path != "/opt/bin/pi" {
			t.Errorf("expected path /opt/bin/pi, got %q", pi.Path)
		}
	})

	t.Run("skips_when_not_on_PATH", func(t *testing.T) {
		cleanup := stubLookPath(t, nil) // nothing found
		defer cleanup()

		detected := DetectExecutors()

		for _, d := range detected {
			if d.Detected {
				t.Errorf("%s should not be detected when not on PATH", d.Name)
			}
			if d.Path != "" {
				t.Errorf("%s should have empty path when not detected, got %q", d.Name, d.Path)
			}
		}
	})

	t.Run("interactive_prompts_accepts", func(t *testing.T) {
		cleanup := stubLookPath(t, map[string]string{
			"codex": "/usr/local/bin/codex",
		})
		defer cleanup()

		tmpDir := t.TempDir()
		weftDir := filepath.Join(tmpDir, ".weft")
		if err := os.MkdirAll(weftDir, 0755); err != nil {
			t.Fatal(err)
		}

		detected := DetectExecutors()

		// Simulate user typing "y\n" for codex.
		input := strings.NewReader("y\n")
		out := new(strings.Builder)

		if err := promptEnableExecutors(detected, input, out, weftDir); err != nil {
			t.Fatalf("promptEnableExecutors failed: %v", err)
		}

		// Verify daemon.yaml was created.
		daemonPath := filepath.Join(weftDir, "daemon.yaml")
		data, err := os.ReadFile(daemonPath)
		if err != nil {
			t.Fatalf("daemon.yaml was not created: %v", err)
		}

		content := string(data)
		if !strings.Contains(content, "codex") {
			t.Error("daemon.yaml should contain codex executor")
		}
		resolved, err := daemon.LoadConfig(tmpDir)
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Executors[len(resolved.Executors)-1].Sandbox != "workspace-write" {
			t.Error("codex executor should resolve sandbox: workspace-write")
		}

		// Verify output contains the prompt and confirmation.
		output := out.String()
		if !strings.Contains(output, "Found codex at") {
			t.Errorf("expected prompt message, got: %s", output)
		}
		if !strings.Contains(output, "Enabled executor: codex") {
			t.Errorf("expected enabled confirmation, got: %s", output)
		}
	})

	t.Run("interactive_prompts_declines", func(t *testing.T) {
		cleanup := stubLookPath(t, map[string]string{
			"codex": "/usr/local/bin/codex",
		})
		defer cleanup()

		tmpDir := t.TempDir()
		weftDir := filepath.Join(tmpDir, ".weft")
		if err := os.MkdirAll(weftDir, 0755); err != nil {
			t.Fatal(err)
		}

		detected := DetectExecutors()

		// Simulate user typing "n\n" for codex.
		input := strings.NewReader("n\n")
		out := new(strings.Builder)

		if err := promptEnableExecutors(detected, input, out, weftDir); err != nil {
			t.Fatalf("promptEnableExecutors failed: %v", err)
		}

		// Verify daemon.yaml was NOT created when user declines.
		daemonPath := filepath.Join(weftDir, "daemon.yaml")
		if _, err := os.Stat(daemonPath); !os.IsNotExist(err) {
			t.Error("daemon.yaml should not be created when user declines all executors")
		}
	})

	t.Run("non_interactive_is_cli_only_and_does_not_enable", func(t *testing.T) {
		cleanup := stubLookPath(t, map[string]string{
			"codex": "/usr/local/bin/codex",
			"pi":    "/opt/bin/pi",
		})
		defer cleanup()

		tmpDir := t.TempDir()
		origDir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(tmpDir); err != nil {
			t.Fatal(err)
		}
		defer os.Chdir(origDir)

		// isInteractiveFunc is already set to false by stubLookPath.
		cmd := &cobra.Command{}
		buf := new(strings.Builder)
		cmd.SetOut(buf)
		if err := runInit(cmd, nil); err != nil {
			t.Fatalf("runInit failed: %v", err)
		}

		output := buf.String()

		// Verify executor detection is not dumped to a CLI-only user.
		if strings.Contains(output, "Executor detection results:") {
			t.Error("non-interactive output should omit executor detection")
		}
		if strings.Contains(output, "add-executor") {
			t.Error("non-interactive output should not name add-executor")
		}

		// Verify the guide pointer and the closing next command are present.
		if !strings.Contains(output, "weft docs get --topic multi-executor") {
			t.Error("expected multi-executor docs reference in output")
		}
		if !strings.HasSuffix(output, nextCLIAction) {
			t.Errorf("output must end with the next CLI command %q:\n%s", nextCLIAction, output)
		}

		// Verify no daemon.yaml was created (non-interactive does not enable).
		daemonPath := filepath.Join(tmpDir, ".weft", "daemon.yaml")
		if _, err := os.Stat(daemonPath); !os.IsNotExist(err) {
			t.Error("daemon.yaml should not be created in non-interactive mode")
		}
	})
}

func TestAddExecutor_AddsCodex(t *testing.T) {
	cleanup := stubLookPath(t, map[string]string{
		"codex": "/usr/local/bin/codex",
	})
	defer cleanup()

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runAddExecutor(cmd, []string{"codex"}); err != nil {
		t.Fatalf("runAddExecutor failed: %v", err)
	}

	daemonPath := filepath.Join(tmpDir, ".weft", "daemon.yaml")
	if _, err := os.Stat(daemonPath); err != nil {
		t.Fatal(err)
	}
	cfg, err := daemon.LoadConfig(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	var codex *daemon.ExecutorDefinition
	for i := range cfg.Executors {
		if cfg.Executors[i].Name == "codex" {
			codex = &cfg.Executors[i]
			break
		}
	}
	if codex == nil {
		t.Fatal("codex executor was not added")
	}
	if codex.Adapter != "codex" {
		t.Errorf("expected adapter codex, got %q", codex.Adapter)
	}
	if codex.MaxConcurrent != 1 {
		t.Errorf("expected max_concurrent 1, got %d", codex.MaxConcurrent)
	}
}

func TestAddExecutor_RejectsDuplicate(t *testing.T) {
	cleanup := stubLookPath(t, map[string]string{
		"codex": "/usr/local/bin/codex",
	})
	defer cleanup()

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)

	if err := runAddExecutor(cmd, []string{"codex"}); err != nil {
		t.Fatalf("first runAddExecutor failed: %v", err)
	}
	if err := runAddExecutor(cmd, []string{"codex"}); err != nil {
		t.Fatalf("second runAddExecutor failed: %v", err)
	}

	if !strings.Contains(buf.String(), "Executor codex is already configured") {
		t.Fatalf("expected duplicate message, got: %s", buf.String())
	}
}

func TestAddExecutor_RejectsUnknown(t *testing.T) {
	cleanup := stubLookPath(t, map[string]string{
		"codex": "/usr/local/bin/codex",
	})
	defer cleanup()

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))

	if err := runAddExecutor(cmd, []string{"unknown"}); err == nil {
		t.Fatal("expected error for unknown executor")
	}
}

func TestAddExecutor_RejectsMissingCLI(t *testing.T) {
	cleanup := stubLookPath(t, nil)
	defer cleanup()

	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))

	err = runAddExecutor(cmd, []string{"codex"})
	if err == nil {
		t.Fatal("expected error when codex is not on PATH")
	}
	if !strings.Contains(err.Error(), "executor codex not found on PATH") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// fileSnapshot records the identity of one entry under a tree: its path
// relative to the snapshot root, its mode and its size.
type fileSnapshot struct {
	Path string
	Mode os.FileMode
	Size int64
}

// snapshotTree lists every entry under root (not root itself) in path order.
func snapshotTree(t *testing.T, root string) []fileSnapshot {
	t.Helper()
	var out []fileSnapshot
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, fileSnapshot{Path: rel, Mode: info.Mode(), Size: info.Size()})
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func readRepoFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}
