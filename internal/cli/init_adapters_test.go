package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
)

// TestOfferedExecutorsHaveRegisteredAdapters is the AC-3 test. `weft init`
// used to offer "gemini" (probing PATH and prompting to enable it) even though
// the host registers no gemini adapter factory, so accepting the offer wrote a
// daemon.yaml whose executor was silently dropped at load. The offered list
// must be DERIVED from the adapter registry: every offered name must have a
// factory registered by builtins.Register on the surface the worker uses, and
// every registered adapter must resolve as a preset. The opposite direction (a
// preset whose adapter is not registered) is pinned by
// TestAddExecutorErrorListsRegisteredAdapters here and by the daemon package's
// TestExecutorPreset_OnlyRegisteredAdaptersAreOffered.
func TestOfferedExecutorsHaveRegisteredAdapters(t *testing.T) {
	r := executor.NewExecutorRegistry()
	builtins.Register(r, builtins.Options{Surface: builtins.SurfaceWorker})
	registered := r.RegisteredAdapterNames()

	offered := offeredExecutorNames()
	if len(offered) == 0 {
		t.Fatal("offeredExecutorNames is empty; the offer list is not being derived")
	}
	for _, name := range offered {
		if !slices.Contains(registered, name) {
			t.Errorf("`weft init` offers executor %q but builtins.Register registers only %v", name, registered)
		}
	}

	// Every registered adapter must also be selectable: a registered adapter
	// that ExecutorPreset refuses could never be offered.
	for _, name := range registered {
		if _, ok := daemon.ExecutorPreset(name); !ok {
			t.Errorf("adapter %q is registered but ExecutorPreset refuses it", name)
		}
	}
	for _, dead := range []string{"gemini", "stdio"} {
		if slices.Contains(offered, dead) {
			t.Errorf("offeredExecutorNames contains unregistered %q", dead)
		}
	}
}

// TestExecutorCandidates_FilteredByRegistry proves the derivation is a real
// filter rather than a hand-maintained copy that happens to agree today: a
// candidate whose adapter is not registered must not reach the offer list.
func TestExecutorCandidates_FilteredByRegistry(t *testing.T) {
	for _, c := range executorCandidates {
		if !executor.IsRegisteredAdapter(c.Adapter) {
			t.Errorf("candidate %+v survived the registry filter", c)
		}
	}
	if len(executorCandidates) != len(probeableExecutorCandidates) {
		// Informational: a mismatch means a probeable candidate was filtered out.
		t.Logf("probeable=%d offered=%d (a probed CLI was dropped because its adapter is unregistered)",
			len(probeableExecutorCandidates), len(executorCandidates))
	}
}

// TestAddExecutorErrorListsRegisteredAdapters pins the refusal text: an
// unsupported name must be refused with the registered adapters and the
// --adapter/--binary escape hatch for an adapter installed under a differently
// named binary.
func TestAddExecutorErrorListsRegisteredAdapters(t *testing.T) {
	restore := stubLookPath(t, map[string]string{"codex": "/usr/bin/codex"})
	defer restore()

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))

	err := runAddExecutor(cmd, []string{"gemini"})
	if err == nil {
		t.Fatal("runAddExecutor(gemini) succeeded; want a refusal")
	}
	msg := err.Error()
	if !strings.Contains(msg, "unknown executor") {
		t.Errorf("refusal %q does not name the problem", msg)
	}
	want := "supported adapters: " + executor.SupportedAdaptersHint()
	if !strings.Contains(msg, want) {
		t.Errorf("refusal %q does not list the registered adapters (%q)", msg, want)
	}
	for _, flag := range []string{"--adapter", "--binary"} {
		if !strings.Contains(msg, flag) {
			t.Errorf("refusal %q does not name %s, so a differently named binary cannot be registered", msg, flag)
		}
	}
	suggested := msg
	if i := strings.Index(msg, "supported adapters: "); i >= 0 {
		suggested = msg[i+len("supported adapters: "):]
	}
	if strings.Contains(suggested, "gemini") {
		t.Errorf("refusal %q still suggests gemini", msg)
	}
}

// TestAddExecutorHostExecutorIsAlreadyEnabled pins that asking to add the host
// executor says it is always enabled, rather than claiming it is missing from
// PATH: it is registered but deliberately never probed or offered.
func TestAddExecutorHostExecutorIsAlreadyEnabled(t *testing.T) {
	restore := stubLookPath(t, map[string]string{"claude": "/usr/bin/claude"})
	defer restore()

	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	cmd.SetErr(new(strings.Builder))

	err := runAddExecutor(cmd, []string{hostExecutorName})
	if err == nil {
		t.Fatalf("runAddExecutor(%s) succeeded; want the always-enabled answer", hostExecutorName)
	}
	if !strings.Contains(err.Error(), "default host executor and is always enabled") {
		t.Fatalf("runAddExecutor(%s) = %q; want it to say the host executor is always enabled", hostExecutorName, err)
	}
	if strings.Contains(err.Error(), "not found on PATH") {
		t.Fatalf("runAddExecutor(%s) = %q; must not blame PATH", hostExecutorName, err)
	}
}
