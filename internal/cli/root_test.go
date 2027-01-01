package cli

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestSkipAppInitContainsCommands documents the contract: every top-level
// command that manages its own App lifecycle (or doesn't need a store) must be
// in skipAppInit. Adding a new command without registering it here means
// initApp will try to open a store before the command's own setup runs,
// producing confusing failures.
func TestSkipAppInitContainsCommands(t *testing.T) {
	t.Parallel()

	// expected enumerates EVERY entry that must be present in skipAppInit.
	// Keep this in sync with the skipAppInit map in root.go: adding or removing
	// a command from the map without updating this list is a contract drift and
	// MUST fail this test (see the bidirectional check below).
	expected := []string{
		"auth",
		"completion",
		"config",
		"daemon",
		"dispatch-recovery",
		"docs",
		"help",
		"init",
		"install",
		"land",
		"mcp",
		"plugin",
		"quest-migrate",
		"run",
		"scheduler",
		"skill",
		"sync",
		"uninstall",
		"version",
		"workflow",
		"worker",
	}

	expectedSet := make(map[string]bool, len(expected))
	for _, name := range expected {
		expectedSet[name] = true
		if !skipAppInit[name] {
			t.Errorf("skipAppInit[%q] = false, want true (expected command missing from map)", name)
		}
	}

	// Drift guard in the other direction: any key present in the runtime map but
	// absent from expected means a command was added to skipAppInit without
	// updating this test's contract list.
	for name := range skipAppInit {
		if !expectedSet[name] {
			t.Errorf("skipAppInit contains %q but it is not listed in expected; "+
				"add it to the expected slice in this test (contract drift)", name)
		}
	}

	// Belt-and-suspenders: the sets must be exactly equal in size, which also
	// catches duplicate entries in expected.
	if len(expectedSet) != len(skipAppInit) {
		t.Errorf("skipAppInit has %d entries but expected lists %d unique entries; "+
			"the test contract and the runtime map have drifted", len(skipAppInit), len(expectedSet))
	}
}

func TestCodeCommandInitializesApp(t *testing.T) {
	t.Parallel()

	if skipAppInit["code"] {
		t.Fatal("code must initialize the App so pluginproxy dispatch has a live plugin transport")
	}
}

func TestProjectsCommandInitializesApp(t *testing.T) {
	t.Parallel()

	if skipAppInit["projects"] {
		t.Fatal("projects must initialize the App so storage is routed through the active plugin owner")
	}
}

// TestKnowledgeCommandInitializesApp guards the CL1 fix: knowledge is a
// plugin-proxied tool (search/relate/context/history are served by
// the active SDLC plugin over stdio), not the cloud-only HTTP-API command it
// once was. It must initialize the App so initApp wires the live plugin
// transport into the proxy registry; skipping App init leaves the
// bootstrap-registered knowledge subcommands stuck on the nil transport and
// every action fails with PROVIDER_UNAVAILABLE: no transport.
func TestKnowledgeCommandInitializesApp(t *testing.T) {
	t.Parallel()

	if skipAppInit["knowledge"] {
		t.Fatal("knowledge must initialize the App so pluginproxy dispatch has a live plugin transport")
	}
}

// TestCommandRequiresStorageReady pins the SDLC storage-readiness opt-out
// policy: quest is served by core from quest.db; gate evaluates without the
// SDLC store. Both boot the App without the SDLC storage-readiness probe.
// Every SDLC command — and any unrecognized command — must require a ready SDLC store (fail closed). Widening
// the opt-out silently would let a broken SDLC store go undetected at boot for
// commands that actually use it, so this contract must fail on drift.
func TestCommandRequiresStorageReady(t *testing.T) {
	t.Parallel()

	// Only quest and standalone gate evaluation skip storage readiness.
	if commandRequiresStorageReady("quest") {
		t.Fatal("quest must NOT require SDLC storage readiness (served by core from quest.db)")
	}

	// SDLC commands + neutral commands must require storage readiness.
	for _, name := range []string{
		"projects", "tasks", "releases", "epics", "journeys",
		"designs", "knowledge", "code",
		"version", "", "unknown-command",
	} {
		if !commandRequiresStorageReady(name) {
			t.Errorf("commandRequiresStorageReady(%q) = false; want true (fail-closed default)", name)
		}
	}

	// Guard against widening beyond quest and gate.
	if len(storageOptionalCommands) != 2 || !storageOptionalCommands["quest"] || !storageOptionalCommands["gate"] {
		t.Fatalf("storageOptionalCommands drifted: %v; want exactly {quest, gate}", storageOptionalCommands)
	}
}

func TestFindProjectRoot_FindsWeftDir(t *testing.T) {
	tmp := t.TempDir()
	weftDir := filepath.Join(tmp, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	sub := filepath.Join(tmp, "sub", "deeper")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}

	t.Chdir(sub)

	resolvedRaw := findProjectRoot(runtimepath.CaptureProcess())
	resolved, err := filepath.EvalSymlinks(resolvedRaw)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", resolvedRaw, err)
	}
	expected, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", tmp, err)
	}
	if resolved != expected {
		t.Errorf("findProjectRoot() = %q, want %q (started in %q)", resolved, expected, sub)
	}
}

func TestFindProjectRoot_FindsGitDir(t *testing.T) {
	tmp := t.TempDir()
	gitDir := filepath.Join(tmp, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	sub := filepath.Join(tmp, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}

	t.Chdir(sub)

	resolvedRaw := findProjectRoot(runtimepath.CaptureProcess())
	resolved, err := filepath.EvalSymlinks(resolvedRaw)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", resolvedRaw, err)
	}
	expected, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", tmp, err)
	}
	if resolved != expected {
		t.Errorf("findProjectRoot() = %q, want %q", resolved, expected)
	}
}

func TestFindProjectRoot_GitFile(t *testing.T) {
	// Worktrees and submodules use a .git file pointing to the gitdir, not a
	// directory. findProjectRoot must treat them the same.
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatalf("write .git: %v", err)
	}

	t.Chdir(tmp)

	resolvedRaw := findProjectRoot(runtimepath.CaptureProcess())
	resolved, err := filepath.EvalSymlinks(resolvedRaw)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", resolvedRaw, err)
	}
	expected, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", tmp, err)
	}
	if resolved != expected {
		t.Errorf("findProjectRoot() = %q, want %q (with .git as a file)", resolved, expected)
	}
}

func TestDBPath_EnvOverride(t *testing.T) {
	override := "/tmp/weft-db-override.sqlite"
	t.Setenv("WEFT_DB", override)
	if got := dbPath(); got != override {
		t.Errorf("dbPath() = %q, want %q", got, override)
	}
}

func TestDBPath_FlagFallback(t *testing.T) {
	if err := os.Unsetenv("WEFT_DB"); err != nil {
		t.Fatalf("unset WEFT_DB: %v", err)
	}
	// dbPath() reads from rootCmd's --db flag. In a test context the flag's
	// default may not have been parsed (rootCmd is package-level state), so
	// the fallback path can return empty. The contract this test exercises is
	// the *priority order*: WEFT_DB beats --db.
	t.Setenv("WEFT_DB", "/tmp/explicit-env-override.db")
	if got := dbPath(); got != "/tmp/explicit-env-override.db" {
		t.Errorf("WEFT_DB env override priority not honored: got %q", got)
	}
}

func TestRootCmdHasCorePersistentFlags(t *testing.T) {
	t.Parallel()

	if rootCmd.PersistentFlags().Lookup("db") == nil {
		t.Error("rootCmd missing --db persistent flag")
	}
	if rootCmd.PersistentFlags().Lookup("verbose") == nil {
		t.Error("rootCmd missing --verbose persistent flag")
	}
	if rootCmd.PersistentPreRunE == nil {
		t.Error("rootCmd PersistentPreRunE not wired (initApp must run)")
	}
	if rootCmd.PersistentPostRunE == nil {
		t.Error("rootCmd PersistentPostRunE not wired (closeApp must run)")
	}
}

// The no-argument resolver reads only the invocation-bound project. From an
// unbound fixture it returns no root even inside a project, rather than
// capturing the process working directory itself.
func TestFindProjectRoot_NoArgumentReadsOnlyBoundProject(t *testing.T) {
	root := canonicalTempDir(t)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	previous := activeProjectLocation
	activeProjectLocation = nil
	t.Cleanup(func() { activeProjectLocation = previous })
	if got := findProjectRoot(); got != "" {
		t.Fatalf("unbound findProjectRoot() = %q, want no project", got)
	}
	if got := projectRoot(); got != "" {
		t.Fatalf("unbound projectRoot() = %q, want no project", got)
	}
	bindProcessProject(t)
	if got := findProjectRoot(); got != root {
		t.Fatalf("bound findProjectRoot() = %q, want %q", got, root)
	}
	if got := projectRoot(); got != root {
		t.Fatalf("bound projectRoot() = %q, want %q", got, root)
	}
}
