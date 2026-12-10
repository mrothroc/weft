package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestCodexCachePoolOptOut(t *testing.T) {
	root := isolatedCodexHome(t)
	runtime := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepath.Env, runtime)
	goCache, lintCache := filepath.Join(root, "ambient-go"), filepath.Join(root, "ambient-lint")
	t.Setenv("GOCACHE", goCache)
	t.Setenv("GOLANGCI_LINT_CACHE", lintCache)
	binary := filepath.Join(root, "codex")
	file := binary + ".launch"
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
printf '%s\n' "${GOCACHE-<unset>}" "${GOLANGCI_LINT_CACHE-<unset>}" "$@" > "$0.launch"
cat >/dev/null
echo complete
`)
	fixture := managedCodexRepo(t, root)
	fixture.lease.Run.Placement = "pool"
	factory := NewWorkerAdapterFactory(coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
	for _, profile := range []struct {
		name             string
		allowlist        []string
		wantGo, wantLint string
	}{
		{name: "default", wantGo: "<unset>", wantLint: "<unset>"},
		{name: "opt-in", allowlist: []string{"PATH", "GOCACHE", "GOLANGCI_LINT_CACHE"}, wantGo: goCache, wantLint: lintCache},
	} {
		t.Run(profile.name, func(t *testing.T) {
			adapter, err := factory(executor.ExecutorConfig{EnvAllowlist: profile.allowlist})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := invokeManagedCodex(t.Context(), fixture, adapter, testQuest()); err != nil {
				t.Fatal(err)
			}
			launch := recordedCodexArgs(t, file)
			if len(launch) < 2 || launch[0] != profile.wantGo || launch[1] != profile.wantLint {
				t.Fatalf("pool cache env = %q, want %q and %q", launch, profile.wantGo, profile.wantLint)
			}
			var roots []string
			for _, arg := range launch[2:] {
				if value, ok := strings.CutPrefix(arg, "sandbox_workspace_write.writable_roots="); ok {
					if err := json.Unmarshal([]byte(value), &roots); err != nil {
						t.Fatal(err)
					}
				}
				if strings.HasPrefix(arg, "shell_environment_policy.set") {
					t.Errorf("pool received a Codex cache override: %q", arg)
				}
			}
			if want := expectedManagedRoots(t, fixture); !reflect.DeepEqual(roots, want) {
				t.Errorf("pool roots=%q, want %q", roots, want)
			}
		})
	}
	if entries, err := os.ReadDir(runtime); err != nil || len(entries) != 0 {
		t.Errorf("pool unexpectedly changed private runtime: %v (%v)", entries, err)
	}
}
