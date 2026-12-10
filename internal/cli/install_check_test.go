package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/install"
)

func TestInstallCheckAssetsAbsentAndPrivacy(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	buf, home, cleanup := withInstallTestEnv(t)
	defer cleanup()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cache"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg"))
	sentinel := []byte("{PRIVATE_CONFIG_SENTINEL invalid json")
	path := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(path, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	err = execCmd(t, "install", "--check-assets", "--client", "claude-code")
	if commandExitCode(err) != 3 {
		t.Fatalf("absent index exit=%d want 3: %v", commandExitCode(err), err)
	}
	out := buf.String()
	assertAssetRootIsTempHome(t, home)
	if _, err := os.Stat(filepath.Join(home, ".claude", ".weft-managed-index.json")); !os.IsNotExist(err) {
		t.Fatalf("negative arm fixture index must be absent under temp home: %v", err)
	}
	for _, want := range []string{install.AssetStateIndexAbsent, "binary=", "version=", "revision=", "comparison="} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s: %s", want, out)
		}
	}
	assertCurrencyScope(t, out)
	if strings.Contains(out, "PRIVATE_CONFIG_SENTINEL") || strings.Contains(out, "IN_SYNC") {
		t.Fatalf("privacy/absence regression: %s", out)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(sentinel) || !before.ModTime().Equal(after.ModTime()) || before.Mode() != after.Mode() {
		t.Fatal("client config changed")
	}
	if _, err = os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("client asset directory created: %v", err)
	}
}

func TestInstallCheckAssetsValidation(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--client", "codex"}, {"--client", "claude-code", "--all"},
		{"--client", "claude-code", "--force"}, {"--client", "claude-code", "--dry-run"},
		{"--client", "claude-code", "--install-db", "x"}, {"--client", "claude-code", "--scope", "bad"},
		{"--client", "claude-code", "extra"},
		{"--client", "claude-code", "--unknown-check-flag"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			invocation := append([]string{"install", "--check-assets"}, args...)
			setInstallRawArgs(t, invocation)
			_, err := runCmd(t, invocation...)
			if err == nil || commandExitCode(err) != 2 {
				t.Fatalf("invalid invocation exit=%d want 2: %v", commandExitCode(err), err)
			}
		})
	}
}

func TestInstallCheckAssetsRefreshAndNoWrites(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	buf, home, cleanup := withInstallTestEnv(t)
	defer cleanup()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cache"))
	project := t.TempDir()
	t.Chdir(project)
	if err := os.Mkdir(filepath.Join(project, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
		t.Fatal(err)
	}
	// Actual embedded source is installed through the same command operators use.
	path := filepath.Join(home, ".claude", "skills", "agent-dispatch-burndown", "SKILL.md")
	correct, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.Join(strings.Fields(strings.ToLower(string(correct))), " ")
	if strings.Contains(lower, "gate-enforced as of v9.1") {
		t.Fatal("retired assurance in installed fixture")
	}
	snapshot := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		err := filepath.Walk(filepath.Join(home, ".claude"), func(p string, info os.FileInfo, e error) error {
			if e != nil {
				return e
			}
			value := fmt.Sprintf("%s %s", info.Mode(), info.ModTime())
			if !info.IsDir() {
				//nolint:gosec // G122: p comes from walking this test's own t.TempDir() HOME; no concurrent writer and filepath.Walk does not follow symlinks.
				b, e := os.ReadFile(p)
				if e != nil {
					return e
				}
				value += string(b)
			}
			out[p] = value
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := snapshot()
	buf.Reset()
	if err = execCmd(t, "install", "--check-assets", "--client", "claude-code"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("check mutated client assets/index")
	}
	first := buf.String()
	buf.Reset()
	if err = execCmd(t, "install", "--check-assets", "--client", "claude-code"); err != nil {
		t.Fatal(err)
	}
	if first != buf.String() {
		t.Fatal("output not deterministic")
	}
	assertAssetRootIsTempHome(t, home)
	assertCurrencyScope(t, first)
	if !strings.Contains(first, "result="+install.AssetStateInSync) {
		t.Fatalf("match missing %s: %s", install.AssetStateInSync, first)
	}
	if err = os.WriteFile(path, []byte("Gate-enforced as of v9.1"), 0o644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	err = execCmd(t, "install", "--check-assets", "--client", "claude-code")
	if commandExitCode(err) != 1 || !strings.Contains(buf.String(), "DRIFT") {
		t.Fatalf("drift exit/report: %v %s", err, buf)
	}
	assertCurrencyScope(t, buf.String())
	if !strings.Contains(buf.String(), "result="+install.AssetStateChangesRequired) {
		t.Fatalf("drift missing %s: %s", install.AssetStateChangesRequired, buf.String())
	}
}

func TestInstallCheckAssetsEmptyIndexCurrencyScope(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	buf, home, cleanup := withInstallTestEnv(t)
	defer cleanup()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cache"))
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(home, ".claude", ".weft-managed-index.json")
	if err := os.WriteFile(index, []byte("{\"version\":1,\"entries\":[]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := execCmd(t, "install", "--check-assets", "--client", "claude-code")
	out := buf.String()
	if commandExitCode(err) != 3 || !strings.Contains(out, install.AssetStateEmptyIndex) {
		t.Fatalf("empty index exit/report: %v %s", err, out)
	}
	assertAssetRootIsTempHome(t, home)
	assertCurrencyScope(t, out)
	if strings.Contains(out, "IN_SYNC") {
		t.Fatalf("empty index must not report IN_SYNC: %s", out)
	}
}

// TestInstallCheckAssetsCurrencyScopeCoverage runs every state install.AssetStates
// can emit. The case list is derived from that function, so a newly added state
// fails here instead of being invisible. Invalid invocation is not a state; it
// returns before the comparison line and is covered by
// TestInstallCheckAssetsInvalidInvocationOmitsCurrencyScope. Exit 2 after
// discovery is AssetStateError only when printAssetStatus sees it; a discovery
// failure returns before that and is covered by TestInstallCheckAssetsDiscoveryFailure.
func TestInstallCheckAssetsCurrencyScopeCoverage(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	for _, state := range install.AssetStates() {
		t.Run(state, func(t *testing.T) {
			buf, home, cleanup := withInstallTestEnv(t)
			defer cleanup()
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cache"))
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg"))
			wantExit, wantResult := prepareCurrencyScopeFixture(t, home, state)
			err := execCmd(t, "install", "--check-assets", "--client", "claude-code")
			out := buf.String()
			gotExit := 0
			if err != nil {
				gotExit = commandExitCode(err)
			}
			if gotExit != wantExit {
				t.Fatalf("exit=%d want %d: %v\n%s", gotExit, wantExit, err, out)
			}
			assertAssetRootIsTempHome(t, home)
			assertCurrencyScope(t, out)
			if wantResult != "" && !strings.Contains(out, "result="+wantResult) {
				t.Fatalf("missing result=%s: %s", wantResult, out)
			}
			if state == install.AssetStateError && strings.Contains(out, "result=") {
				t.Fatalf("discovery failure must not print a result: %s", out)
			}
			if state != install.AssetStateInSync && strings.Contains(out, "IN_SYNC") {
				t.Fatalf("non-match reported IN_SYNC: %s", out)
			}
		})
	}
}

func prepareCurrencyScopeFixture(t *testing.T, home, state string) (int, string) {
	t.Helper()
	switch state {
	case install.AssetStateIndexAbsent:
		return 3, install.AssetStateIndexAbsent
	case install.AssetStateEmptyIndex:
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
			t.Fatal(err)
		}
		//nolint:gosec // G122: path is this test's t.TempDir() HOME plus a fixed relative name.
		if err := os.WriteFile(filepath.Join(home, ".claude", ".weft-managed-index.json"), []byte("{\"version\":1,\"entries\":[]}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return 3, install.AssetStateEmptyIndex
	case install.AssetStateInSync, install.AssetStateChangesRequired:
		project := t.TempDir()
		t.Chdir(project)
		if err := os.Mkdir(filepath.Join(project, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := execCmd(t, "install", "--client", "claude-code"); err != nil {
			t.Fatal(err)
		}
		if state == install.AssetStateChangesRequired {
			path := filepath.Join(home, ".claude", "skills", "agent-dispatch-burndown", "SKILL.md")
			//nolint:gosec // G122: path is this test's t.TempDir() HOME plus a fixed skill name.
			if err := os.WriteFile(path, []byte("drift"), 0o644); err != nil {
				t.Fatal(err)
			}
			return 1, install.AssetStateChangesRequired
		}
		return 0, install.AssetStateInSync
	case install.AssetStateError:
		project := t.TempDir()
		t.Chdir(project)
		markProjectFixture(t, project)
		dir := filepath.Join(project, ".weft", "plugins", "broken")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("[invalid yaml"), 0o600); err != nil {
			t.Fatal(err)
		}
		return 2, ""
	default:
		t.Fatalf("currency scope fixture missing for %s; AssetStates grew", state)
		return 0, ""
	}
}

func TestInstallCheckAssetsInvalidInvocationOmitsCurrencyScope(t *testing.T) {
	buf, err := runCmd(t, "install", "--check-assets", "--client", "codex")
	if err == nil || commandExitCode(err) != 2 {
		t.Fatalf("invalid invocation exit=%d want 2: %v", commandExitCode(err), err)
	}
	if strings.Contains(buf.String(), "currency=not_evaluated") || strings.Contains(buf.String(), "comparison=") {
		t.Fatalf("invalid invocation printed scope fields: %s", buf.String())
	}
}

func assertAssetRootIsTempHome(t *testing.T, home string) {
	t.Helper()
	if os.Getenv("HOME") != home {
		t.Fatalf("HOME=%q, fixture home=%q; check would not read the fixture", os.Getenv("HOME"), home)
	}
	resolved, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if resolved != home {
		t.Fatalf("UserHomeDir=%q, fixture home=%q; asset root is not the fixture", resolved, home)
	}
}

func assertCurrencyScope(t *testing.T, out string) {
	t.Helper()
	for _, want := range []string{
		"reference=binary-active-plugins",
		"provenance=this-process",
		"currency=not_evaluated",
		"reason=not_in_scope",
		"binary_stamp=",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s: %s", want, out)
		}
	}
	if strings.Contains(out, "network=") {
		t.Fatalf("scope line must not look like a network probe: %s", out)
	}
	switch {
	case strings.Contains(out, "binary_stamp=present"):
	case strings.Contains(out, "binary_stamp=absent"):
	default:
		t.Fatalf("binary_stamp neither present nor absent: %s", out)
	}
}

func TestAssetStatusExitMapping(t *testing.T) {
	for state, code := range map[string]int{install.AssetStateInSync: 0, install.AssetStateChangesRequired: 1, install.AssetStateError: 2, install.AssetStateIndexAbsent: 3, install.AssetStateEmptyIndex: 3} {
		t.Run(state, func(t *testing.T) {
			var buf bytes.Buffer
			err := printAssetStatus(&buf, &install.AssetStatus{State: state, Index: &install.ManagedIndex{}})
			got := 0
			if err != nil {
				got = commandExitCode(err)
			}
			if got != code {
				t.Fatalf("exit=%d want %d", got, code)
			}
		})
	}
}

func TestInstallCheckAssetsDiscoveryFailure(t *testing.T) {
	buf, home, cleanup := withInstallTestEnv(t)
	defer cleanup()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cache"))
	project := t.TempDir()
	t.Chdir(project)
	markProjectFixture(t, project)
	dir := filepath.Join(project, ".weft", "plugins", "broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("[invalid yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := execCmd(t, "install", "--check-assets", "--client", "claude-code")
	if err == nil || commandExitCode(err) != 2 || !strings.Contains(err.Error(), "discover plugins") {
		t.Fatalf("incomplete discovery must fail evaluation: %v", err)
	}
	assertAssetRootIsTempHome(t, home)
	assertCurrencyScope(t, buf.String())
}

// Match production raw arguments as well as Cobra's SetArgs test input.
func setInstallRawArgs(t *testing.T, args []string) {
	t.Helper()
	previous := os.Args
	os.Args = append([]string{"weft"}, args...)
	t.Cleanup(func() { os.Args = previous })
}

func TestInstallFlagErrorScope(t *testing.T) {
	// Built origin/main (5b8f853d6c01a78b6853e7035453bbe78944dce0)
	// ./cmd/weft in an isolated HOME and observed `install --bogus` exit 1.
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"check", []string{"--check-assets", "--bogus"}, 2},
		{"ordinary", []string{"--bogus"}, 1},
		{"check_after_error", []string{"--bogus", "--check-assets"}, 2},
		{"explicit_true", []string{"--bogus", "--check-assets=true"}, 2},
		{"explicit_false", []string{"--bogus", "--check-assets=false"}, 1},
		{"terminator", []string{"--bogus", "--", "--check-assets"}, 1},
		{"terminator_true", []string{"--bogus", "--", "--check-assets=true"}, 1},
		{"last_false", []string{"--check-assets", "--bogus", "--check-assets=false"}, 1},
		{"last_true", []string{"--check-assets=false", "--bogus", "--check-assets=true"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"install"}, tc.args...)
			setInstallRawArgs(t, args)
			_, err := runCmd(t, args...)
			if err == nil || commandExitCode(err) != tc.want {
				t.Fatalf("install flag error exit=%d want %d: %v", commandExitCode(err), tc.want, err)
			}
		})
	}
}
