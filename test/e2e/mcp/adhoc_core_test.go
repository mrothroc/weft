//go:build unix

package mcp

import (
	"debug/buildinfo"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
	hostmcp "wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// coreOnlyHost removes bundled assets at the build input, rather than leaving
// an enabled SDLC provider available to satisfy execution accidentally. The
// overlay is private to the fixture; the checked-out sources are never changed.
func coreOnlyHost(t *testing.T) string {
	t.Helper()
	fixture := t.TempDir()
	source := filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "bundled", "bundled.go")
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	original := string(body)
	body = []byte(strings.ReplaceAll(strings.ReplaceAll(original, `"embed"`, `"testing/fstest"
 "io/fs"`), "//go:embed staged inventory.json\nvar FS embed.FS", `var FS = fstest.MapFS{"staged": &fstest.MapFile{Mode: fs.ModeDir | 0700}, "inventory.json": &fstest.MapFile{Data: []byte("{\"entries\":[],\"aggregate_size_bytes\":0}")}}`))
	if string(body) == original || strings.Contains(string(body), "//go:embed") {
		t.Fatal("core-only fixture did not remove embedded plugin assets")
	}
	replacement := filepath.Join(fixture, "bundled.go")
	writeAdhocFixture(t, replacement, string(body), 0600)
	// The legacy embedded tier is a separate asset surface from bundled FS.
	// Remove it as well so there is no discoverable SDLC manifest in this host.
	builtinSource := filepath.Join(e2eutil.FindRepoRoot(), "plugins", "builtin.go")
	builtinReplacement := filepath.Join(fixture, "builtin.go")
	writeAdhocFixture(t, builtinReplacement, "package plugins\nimport \"testing/fstest\"\nvar BuiltinFS = fstest.MapFS{}\n", 0600)
	discoverySource := filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "embedded_builtin.go")
	discoveryBody, err := os.ReadFile(discoverySource)
	if err != nil {
		t.Fatal(err)
	}
	const dirs = "var embeddedPluginDirs = []string{\n\t\"weft-local\",\n\t\"weft-platform\",\n\t\"weft-sdlc\",\n}"
	if !strings.Contains(string(discoveryBody), dirs) {
		t.Fatal("embedded discovery fixture source changed; re-verify the core-only boundary")
	}
	discoveryReplacement := filepath.Join(fixture, "embedded_builtin.go")
	writeAdhocFixture(t, discoveryReplacement, strings.Replace(string(discoveryBody), dirs, "var embeddedPluginDirs = []string{}", 1), 0600)
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{source: replacement, builtinSource: builtinReplacement, discoverySource: discoveryReplacement}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(fixture, "overlay.json")
	writeAdhocFixture(t, overlayPath, string(overlay), 0600)
	binary := filepath.Join(fixture, "weft-core-only")
	revision, err := exec.Command("git", "-C", e2eutil.FindRepoRoot(), "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	stamps := "-X wefthq.dev/weft/internal/cli.Version=r3524-core-only-fixture -X wefthq.dev/weft/internal/mcp.developmentBuildRevision=" + strings.TrimSpace(string(revision)) + " -X wefthq.dev/weft/internal/mcp.developmentBuildModified=true"
	if err := e2ehost.BuildBinary(t.Context(), e2eutil.FindRepoRoot(), binary, nil, "-overlay", overlayPath, "-ldflags", stamps); err != nil {
		t.Fatalf("core-only build: %v", err)
	}
	return binary
}
func writeAdhocFixture(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	// #nosec G703 -- callers supply only owned t.TempDir fixture paths; repository sources are read-only.
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
func adhocGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func TestTasklessAdhocWithoutSDLCPlugin(t *testing.T) {
	coreBinary := coreOnlyHost(t)
	for _, tc := range []struct {
		name, binary string
		disabled     bool
	}{
		{"absent", coreBinary, false}, {"installed_but_disabled", e2eutil.HeadBinary(t, "MCP ad hoc parity"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home, bin, runtimeDir := t.TempDir(), t.TempDir(), t.TempDir()
			runtimeDir, err = filepath.EvalSymlinks(runtimeDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(runtimeDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			cfg := `{"plugins":{},"install":{"auto_sync_disabled":true}}`
			if tc.disabled {
				cfg = `{"plugins_disabled":["weft-local","weft-platform","weft-sdlc"],"install":{"auto_sync_disabled":true}}`
			}
			writeAdhocFixture(t, filepath.Join(root, ".weft", "config.json"), cfg, 0600)
			e2eutil.WriteDaemonConfig(t, root, "executors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 1\n    env_allowlist: [PATH, TMPDIR, E2E_ENGINE_EXEC_LOG]\n")
			writeAdhocFixture(t, filepath.Join(root, "result.txt"), "", 0600)
			writeAdhocFixture(t, filepath.Join(root, ".gitignore"), ".weft/daemon.db*\n", 0600)
			adhocGit(t, root, "init", "-q")
			adhocGit(t, root, "add", ".")
			adhocGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
			base := adhocGit(t, root, "rev-parse", "HEAD")
			// A real fixture executable commits a delivery. The builtin-only lead-in
			// lets the independent process observer capture this owned launch before
			// exec replaces it with git; it creates no short-lived untracked children.
			writeAdhocFixture(t, filepath.Join(bin, "codex"), executortest.WithReadinessArgv(`#!/bin/sh
if [ "${1:-}" = --version ]; then echo "codex-cli 0.172.0"; exit; fi
set -eu
while [ "$#" -gt 0 ]; do
 if [ "$1" = "-C" ]; then shift; cd "$1"; fi
 shift
done
i=0; while [ "$i" -lt 100000 ]; do i=$((i+1)); done
printf '%s\n' "$PWD" > "$E2E_ENGINE_EXEC_LOG"
printf 'core-only delivery\n' >> result.txt
exec git -c maintenance.auto=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam delivery
`, "login", "status"), 0700)
			for _, name := range []string{"osascript", "notify-send"} {
				writeAdhocFixture(t, filepath.Join(bin, name), "#!/bin/sh\nexit 0\n", 0700)
			}
			logPath := filepath.Join(home, "engine-root")
			env := e2eutil.BuildTestEnv(home, "", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "WEFT_RUNTIME_DIR="+runtimeDir, "E2E_ENGINE_EXEC_LOG="+logPath, "WEFT_DB=", "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(home, "cache"))
			version := exec.Command(tc.binary, "--version")
			version.Env = env
			version.Dir = root
			if output, err := version.CombinedOutput(); err != nil {
				t.Fatalf("fixture version: %v %s", err, output)
			} else {
				if tc.name == "absent" && !strings.Contains(string(output), "r3524-core-only-fixture") {
					t.Fatalf("wrong core-only fixture binary: %s", output)
				}
				t.Logf("fixture %s: %s", tc.name, output)
				info, err := buildinfo.ReadFile(tc.binary)
				if err != nil {
					t.Fatal(err)
				}
				pin, err := os.ReadFile(filepath.Join(e2eutil.FindRepoRoot(), "go.work"))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(pin), "toolchain "+info.GoVersion) {
					t.Fatalf("binary_toolchain_mismatch: %s", info.GoVersion)
				}
				t.Logf("fixture %s build toolchain: %s", tc.name, info.GoVersion)
			}
			session := e2eutil.StartMCPWithBinary(t, tc.binary, "", root, env...)
			catalog := session.Send("tools/list", nil)
			var tools struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(catalog.Result, &tools); err != nil || catalog.Error != nil {
				t.Fatalf("tools/list: %s %s %v", catalog.Result, catalog.Error, err)
			}
			daemon := false
			for _, tool := range tools.Tools {
				if tool.Name == "daemon" {
					daemon = true
				}
				if isSDLCFixtureTool(tool.Name) {
					t.Fatalf("SDLC provider contaminates core-only fixture: %s", tool.Name)
				}
			}
			if !daemon {
				t.Fatal("no core daemon tool: absence check lacked its positive control")
			}
			raw := session.CallTool("daemon", map[string]any{"action": "enqueue", "placement": "adhoc", "prompt": "commit the fixture delivery", "executor": "codex"})
			result := e2eutil.ParseToolResult(t, raw)
			if result.IsError {
				t.Fatalf("taskless ad hoc failed with no SDLC provider: %s", raw)
			}
			var outcome hostmcp.AdhocDispatchResult
			if err := json.Unmarshal([]byte(e2eutil.ToolText(t, raw)), &outcome); err != nil {
				t.Fatal(err)
			}
			if outcome.Status != "completed" || outcome.Placement != "adhoc" || outcome.RunID == "" || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Result == nil {
				t.Fatalf("missing host-authorized delivery: %+v", outcome)
			}
			if head := adhocGit(t, root, "rev-parse", outcome.Result.RefName); head != outcome.Result.HeadCommit || head == base {
				t.Fatalf("unreachable or empty result: %s %+v", head, outcome.Result)
			}
			if content := adhocGit(t, root, "show", outcome.Result.HeadCommit+":result.txt"); content != "core-only delivery" {
				t.Fatalf("missing delivery: %q", content)
			}
			engineRoot, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			workspace := strings.TrimSpace(string(engineRoot))
			if workspace == root || workspace == "" {
				t.Fatalf("engine used live checkout: %q", workspace)
			}
			relative, err := filepath.Rel(runtimeDir, workspace)
			if err != nil || filepath.IsAbs(relative) || strings.HasPrefix(relative, "..") || !strings.HasPrefix(relative, "workspaces"+string(os.PathSeparator)) {
				t.Fatalf("workspace escaped private runtime: %s %v", workspace, err)
			}
			// #nosec G703 -- observed fixture path is checked inside this run's private runtime above.
			if _, err := os.Stat(workspace); !os.IsNotExist(err) {
				t.Fatalf("completed per-lease workspace survived: %v", err)
			}
			if adhocGit(t, root, "rev-parse", "HEAD") != base {
				t.Fatal("single-shot changed source HEAD")
			}
			if content, err := os.ReadFile(filepath.Join(root, "result.txt")); err != nil || len(content) != 0 {
				t.Fatalf("live source changed: %s %v", content, err)
			}
			for _, name := range []string{"sdlc.db", "quest.db"} {
				if _, err := os.Stat(filepath.Join(root, ".weft", name)); !os.IsNotExist(err) {
					t.Fatalf("taskless run created plugin/task storage %s: %v", name, err)
				}
			}
			db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(root, ".weft", "daemon.db"))
			var grants int
			if err := db.QueryRow("SELECT count(*) FROM adhoc_grants WHERE run_id = ?", outcome.RunID).Scan(&grants); err != nil || grants != 1 {
				t.Fatalf("missing core authority grant: %d %v", grants, err)
			}
		})
	}
	// Positive control for the provider-absence oracle: install the actual staged
	// SDLC manifest and executable in a separate fixture, then inspect its live
	// tool catalog. No authority/store substitute is involved and nothing runs.
	t.Run("contamination_control", func(t *testing.T) {
		root, home, runtimeDir := t.TempDir(), t.TempDir(), t.TempDir()
		if err := os.Chmod(runtimeDir, 0700); err != nil {
			t.Fatal(err)
		}
		installed := filepath.Join(root, ".weft", "plugins", "weft-local")
		if err := os.MkdirAll(filepath.Dir(installed), 0700); err != nil {
			t.Fatal(err)
		}
		staged := filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "bundled", "staged", "weft-local")
		// Copy just the shipped plugin package, including its required schemas,
		// into this subtest's owned directory; t.Cleanup removes it immediately.
		if err := os.CopyFS(installed, os.DirFS(staged)); err != nil {
			t.Fatal(err)
		}

		writeAdhocFixture(t, filepath.Join(root, ".weft", "config.json"), `{"install":{"auto_sync_disabled":true}}`, 0600)
		session := e2eutil.StartMCPWithBinary(t, coreBinary, "", root, e2eutil.BuildTestEnv(home, "", "WEFT_DB=", "WEFT_RUNTIME_DIR="+runtimeDir)...)
		response := session.Send("tools/list", nil)
		var catalog struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(response.Result, &catalog); err != nil || response.Error != nil {
			t.Fatalf("contamination tools/list: %v %s", err, response.Error)
		}
		for _, tool := range catalog.Tools {
			if isSDLCFixtureTool(tool.Name) {
				return
			}
		}
		t.Fatal("absence oracle failed its positive control: real installed SDLC provider not detected")
	})

}

func isSDLCFixtureTool(name string) bool {
	switch name {
	case "tasks", "projects", "releases", "designs", "knowledge", "code", "decisions", "epics", "journeys":
		return true
	default:
		return false
	}
}
