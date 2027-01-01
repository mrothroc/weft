//go:build unix

package runcomposition_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/testutil/nativecapture"
)

const cacheLegacyWorkflow = `process: {name: opaque, version: "1"}
initial: alpha
states:
 - {name: alpha, executor_action: compose}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
`

// These tests exercise the real launch and cleanup with a synchronous fake
// engine. Supply census data for this fixture without depending on the host's
// permission to inspect unrelated processes.
type cacheFixtureProbe struct{}

func (cacheFixtureProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "cache-fixture"}, nil
}

func (cacheFixtureProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, nil
}

type codexCacheFixture struct {
	*nativeCompositionFixture
	runtime, ambient string
}

func newCodexCacheFixture(t *testing.T, workflow, sandbox string, conflict bool, allowlist ...string) codexCacheFixture {
	t.Helper()
	f := nativeComposition(t, workflow)
	layout, err := f.deps.Adhoc.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	ambient := t.TempDir()
	for _, key := range []string{"GOCACHE", "GOLANGCI_LINT_CACHE", "GOMODCACHE", "XDG_CACHE_HOME"} {
		path := filepath.Join(ambient, key)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "original"), []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		if !conflict && (key == "GOCACHE" || key == "GOLANGCI_LINT_CACHE") {
			t.Setenv(key, "")
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		} else {
			t.Setenv(key, path)
		}
	}
	// Only engine turns record argv, env and simulated cache writes. The version
	// and readiness probes exit before the recorder starts.
	binary := nativecapture.NewNamedNativeCapture(t, f.capture, "codex", `
CACHE_TEST_RUNTIME='`+strings.ReplaceAll(layout.Root, "'", "'\\''")+`'
record="$WEFT_NATIVE_CAPTURE/codex-$n.cache"
printf '%s\000' "${GOCACHE-<unset>}" "${GOLANGCI_LINT_CACHE-<unset>}" "${TMPDIR-}" "${GOTMPDIR-}" "${GOMODCACHE-}" "${XDG_CACHE_HOME-}" > "$record"
for dir in "${GOCACHE-}" "${GOLANGCI_LINT_CACHE-}"; do
 mode=missing
 if [ -d "$dir" ]; then mode=$(LC_ALL=C ls -ld "$dir" | cut -c1-10); fi
 printf '%s\000' "$mode" >> "$record"
done
marker=absent
case "${GOCACHE-}" in
 "$CACHE_TEST_RUNTIME"/*)
  if [ -f "$GOCACHE/reuse-marker" ]; then marker=$(cat "$GOCACHE/reuse-marker"); fi
  printf 'launch-%s\n' "$n" > "$GOCACHE/reuse-marker";;
esac
case "${GOLANGCI_LINT_CACHE-}" in
 "$CACHE_TEST_RUNTIME"/*) printf 'lint-%s\n' "$n" > "$GOLANGCI_LINT_CACHE/facts-marker";;
esac
printf '%s\000' "$marker" >> "$record"
printf '%s\n' '{"type":"thread.started","thread_id":"cache-session"}' '{"type":"item.completed","item":{"type":"agent_message","text":"cache fixture"}}' '{"type":"turn.completed"}'
`, "login", "status")
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("codex", codex.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "base-model", Sandbox: sandbox, MaxConcurrent: 1, EnvAllowlist: allowlist}}); err != nil {
		t.Fatal(err)
	}
	f.deps.Registry = registry
	f.deps.BootConfig.ExecutorDefaults = registry.ExecutionDefaults()
	f.deps.Adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	return codexCacheFixture{nativeCompositionFixture: f, runtime: layout.Root, ambient: ambient}
}

func (f codexCacheFixture) dispatch(t *testing.T) (dispatch.DispatchOutcome, error) {
	t.Helper()
	ctx := execproc.WithProcessIdentityProbe(t.Context(), cacheFixtureProbe{})
	return dispatch.NewService(f.deps).Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "cache fixture", Executor: "native"}})
}

type cacheLaunchRecord struct {
	goCache, lintCache, tmp, goTmp, modCache, xdgCache string
	goMode, lintMode, marker                           string
}

func (f codexCacheFixture) cacheRecord(t *testing.T, n int) cacheLaunchRecord {
	t.Helper()
	path := filepath.Join(f.capture, fmt.Sprintf("codex-%d.cache", n))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	if len(fields) != 9 {
		t.Fatalf("invalid cache record %q", fields)
	}
	return cacheLaunchRecord{fields[0], fields[1], fields[2], fields[3], fields[4], fields[5], fields[6], fields[7], fields[8]}
}

func (f codexCacheFixture) assertCacheLaunch(t *testing.T, n int, expectedMode string) cacheLaunchRecord {
	t.Helper()
	argv := f.argv(t, "codex", n)
	if argv[0] != "exec" || argv[len(argv)-1] != "-" || (expectedMode == "resume") != (argv[1] == "resume") ||
		(expectedMode == "legacy") == slices.Contains(argv, "--json") {
		t.Errorf("unexpected %s argv %q", expectedMode, argv)
	}
	if expectedMode == "resume" && argv[2] != "cache-session" {
		t.Errorf("resumed wrong session: %q", argv)
	}
	var config struct {
		Sandbox struct {
			Roots []string `toml:"writable_roots"`
		} `toml:"sandbox_workspace_write"`
		Shell struct {
			Set map[string]string `toml:"set"`
		} `toml:"shell_environment_policy"`
	}
	var overrides []string
	grant := -1
	for i, arg := range argv {
		if i > 0 && argv[i-1] == "-c" {
			overrides = append(overrides, arg)
			if strings.HasPrefix(arg, "sandbox_workspace_write.writable_roots=") {
				grant = i
			}
		}
	}
	wantMCP := executortest.CodexDocsOnlyMCPOverride(t, codexTestBinary(t), nil)
	if start := grant + 1; grant < 0 || len(argv)-start < len(wantMCP) || !slices.Equal(argv[start:start+len(wantMCP)], wantMCP) {
		t.Errorf("docs-only MCP overrides must follow the writable-roots override: %q", argv)
	}
	if err := toml.Unmarshal([]byte(strings.Join(overrides, "\n")), &config); err != nil {
		t.Fatalf("invalid or duplicate launch config: %v", err)
	}
	got := f.cacheRecord(t, n)
	wantGo := filepath.Join(f.runtime, "codex-go-build")
	wantLint := filepath.Join(got.tmp, "golangci-lint")
	t.Logf("fake received GOCACHE=%q GOLANGCI_LINT_CACHE=%q TMPDIR=%q", got.goCache, got.lintCache, got.tmp)
	if got.goCache != wantGo || got.lintCache != wantLint {
		t.Errorf("cache env mismatch: want GOCACHE=%q GOLANGCI_LINT_CACHE=%q", wantGo, wantLint)
	}
	if !slices.Contains(config.Sandbox.Roots, wantGo) {
		t.Errorf("missing exact Go cache grant %q; fake GOCACHE=%q", wantGo, got.goCache)
	}
	if !slices.Contains(config.Sandbox.Roots, wantLint) {
		t.Errorf("missing exact linter cache grant %q", wantLint)
	}
	var gitRoots []string
	if _, value, ok := strings.Cut(f.grant(t, n), "="); !ok || json.Unmarshal([]byte(value), &gitRoots) != nil {
		t.Fatal("invalid Git fixture grant")
	}
	if want := append(gitRoots, wantGo, wantLint, got.tmp, filepath.Join(f.runtime, "maintenance")); !reflect.DeepEqual(config.Sandbox.Roots, want) {
		t.Errorf("writable roots = %q, want exactly %q", config.Sandbox.Roots, want)
	}
	if config.Shell.Set["GOCACHE"] != wantGo || config.Shell.Set["GOLANGCI_LINT_CACHE"] != wantLint {
		t.Errorf("Codex shell cache overrides = %q", config.Shell.Set)
	}
	alloc := filepath.Dir(got.tmp)
	if filepath.Dir(alloc) != filepath.Join(f.runtime, "codex-engine-tmp") || !strings.HasPrefix(filepath.Base(alloc), "weft-engine-") || filepath.Base(got.tmp) != "tmp" || got.goTmp != got.tmp {
		t.Errorf("launch lacks private runtime temp: TMPDIR=%q GOTMPDIR=%q", got.tmp, got.goTmp)
	}
	if got.modCache != "" || got.xdgCache != "" {
		t.Errorf("default launch inherited the ambient module cache or XDG setting: %+v", got)
	}
	return got
}

func TestAdhocCodexCacheLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, workflow string
		conflict       bool
		allowlist      []string
	}{
		{name: "legacy", workflow: cacheLegacyWorkflow},
		{name: "native", workflow: executionTwoStates, conflict: true, allowlist: []string{"PATH", "GOCACHE", "GOLANGCI_LINT_CACHE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexCacheFixture(t, tc.workflow, "workspace-write", tc.conflict, tc.allowlist...)
			if _, err := f.dispatch(t); err != nil {
				t.Fatal(err)
			}
			if tc.name == "legacy" {
				f.assertCacheLaunch(t, 1, "legacy")
			} else {
				f.assertCacheLaunch(t, 1, "fresh")
				f.assertCacheLaunch(t, 2, "resume")
			}
		})
	}
}

func TestAdhocCodexCachePlacement(t *testing.T) {
	f := newCodexCacheFixture(t, cacheLegacyWorkflow, "workspace-write", true)
	var launches []cacheLaunchRecord
	var firstID string
	for n := 1; n <= 2; n++ {
		out, err := f.dispatch(t)
		if err != nil {
			t.Fatal(err)
		}
		if out.RunID == "" || out.RunID == firstID {
			t.Fatalf("expected distinct ad hoc runs, got %q and %q", firstID, out.RunID)
		}
		firstID = out.RunID
		launches = append(launches, f.assertCacheLaunch(t, n, "legacy"))
	}
	first, second := launches[0], launches[1]
	if first.goCache != second.goCache || first.marker != "absent" || second.marker != "launch-1" {
		t.Errorf("Go cache was not reused: %+v then %+v", first, second)
	}
	if first.lintCache == second.lintCache || first.tmp == second.tmp {
		t.Errorf("two runs share their linter cache or temp root: %+v then %+v", first, second)
	}
	for _, launched := range launches {
		if launched.goMode != "drwx------" || launched.lintMode != "drwx------" {
			t.Errorf("expected 0700 directories at launch: %+v", launched)
		}
		if _, err := os.Lstat(launched.lintCache); !os.IsNotExist(err) {
			t.Errorf("linter cache survived clean teardown: %q (%v)", launched.lintCache, err)
		}
	}
	if marker, err := os.ReadFile(filepath.Join(f.runtime, "codex-go-build", "reuse-marker")); err != nil || string(marker) != "launch-2\n" {
		t.Errorf("shared cache did not survive: %q %v", marker, err)
	}
	for _, key := range []string{"GOCACHE", "GOLANGCI_LINT_CACHE", "GOMODCACHE", "XDG_CACHE_HOME"} {
		dir := filepath.Join(f.ambient, key)
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != "original" {
			t.Errorf("ambient directory %q changed: %v (%v)", dir, entries, err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, "original")); err != nil || string(data) != key {
			t.Errorf("ambient marker %q changed: %q (%v)", dir, data, err)
		}
	}
}

func TestAdhocCodexCacheExplicitSandboxOptOut(t *testing.T) {
	for _, sandbox := range []string{"read-only", "danger-full-access"} {
		t.Run(sandbox, func(t *testing.T) {
			f := newCodexCacheFixture(t, cacheLegacyWorkflow, sandbox, true)
			if _, err := f.dispatch(t); err != nil {
				t.Fatal(err)
			}
			got := f.cacheRecord(t, 1)
			if got.goCache != "<unset>" || got.lintCache != "<unset>" {
				t.Errorf("%s received cache variables without explicit opt-in: %+v", sandbox, got)
			}
			for _, arg := range f.argv(t, "codex", 1) {
				if strings.Contains(arg, "writable_roots") || strings.Contains(arg, "shell_environment_policy.set") || strings.HasPrefix(arg, "mcp_servers.") {
					t.Errorf("%s received managed configuration: %q", sandbox, arg)
				}
			}
			if _, err := os.Lstat(filepath.Join(f.runtime, "codex-engine-tmp")); !os.IsNotExist(err) {
				t.Errorf("%s allocated a managed Codex temp parent: %v", sandbox, err)
			}
		})
	}
}

func TestAdhocCodexCacheRefusesRedirect(t *testing.T) {
	for _, leaf := range []string{"codex-go-build", "codex-engine-tmp"} {
		t.Run(leaf, func(t *testing.T) {
			f := newCodexCacheFixture(t, cacheLegacyWorkflow, "workspace-write", false)
			outside := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(f.runtime, leaf)); err != nil {
				t.Fatal(err)
			}
			out, err := f.dispatch(t)
			if err == nil && (out.Observation == nil || out.Observation.Terminal.Kind == executor.TerminalReportComplete) {
				t.Errorf("redirected %s did not refuse execution", leaf)
			}
			if _, err := os.Lstat(filepath.Join(f.capture, "codex-1.cache")); !os.IsNotExist(err) {
				t.Errorf("fake started with a redirected destination: %v", err)
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Errorf("redirected destination changed: %v (%v)", entries, err)
			}
		})
	}
}
