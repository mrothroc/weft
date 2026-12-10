package builtins_test

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
)

// TestReadinessProbesReachableViaRegistry builds the in-process registry the
// daemon uses for ad hoc dispatch (builtins.SurfaceInProcess), then proves the
// instance Get returns for each probe-bearing engine implements
// executor.ReadinessProbe and maps a logged-out fake binary to Unavailable.
// Without this, a probe could exist and never be reached by the preflight.
func TestReadinessProbesReachableViaRegistry(t *testing.T) {
	loggedOut := map[string]string{
		// Recorded codex-cli 0.173.0 / Claude Code 2.1.337, 2026-12-06.
		"codex": `#!/bin/sh
if [ "${1:-}" = login ] && [ "${2:-}" = status ]; then
  echo 'Not logged in'
  exit 1
fi
exit 9
`,
		"claude": `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  printf '%s' '{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}'
  exit 1
fi
exit 9
`,
	}
	for name, script := range loggedOut {
		t.Run(name, func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), name)
			executortest.WriteFakeEngine(t, binary, script)
			registry := executor.NewExecutorRegistry()
			builtins.Register(registry, builtins.Options{
				Surface:  builtins.SurfaceInProcess,
				LookPath: func(string) (string, error) { return binary, nil },
			})
			if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: name, Adapter: name, BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
				t.Fatalf("LoadFromConfig: %v", err)
			}
			instance, err := registry.Get(name)
			if err != nil {
				t.Fatalf("Get(%s): %v", name, err)
			}
			probe, ok := instance.(executor.ReadinessProbe)
			if !ok {
				t.Fatalf("Get(%s) returned %T, which does not implement executor.ReadinessProbe", name, instance)
			}
			state, err := probe.ProbeReadiness(t.Context())
			if err != nil {
				t.Fatalf("ProbeReadiness: %v", err)
			}
			if state != executor.ReadinessUnavailable {
				t.Fatalf("logged-out %s readiness = %v, want Unavailable", name, state)
			}
		})
	}
}
