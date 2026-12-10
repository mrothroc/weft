package builtins

import (
	"slices"
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// TestRegister_RegisteredAdaptersMatchBuiltinAdapterNames is the pin that keeps
// executor.BuiltinAdapterNames honest. That constant is the single source of
// truth the daemon (enabled_executors presets, the generated daemon.yaml
// header) and the CLI (`weft init` offers, add-executor error text) derive
// their user-facing adapter lists from. If Register ever adds or drops an
// adapter without updating the constant, every consumer would advertise a set
// that does not match what the host can instantiate -- exactly the drift that
// produced an offered `gemini` with no gemini adapter behind it.
//
// Both surfaces are checked: the in-process registry and the
// worker surface (`weft worker start` / `weft scheduler start`) must register
// the same adapter names.
func TestRegister_RegisteredAdaptersMatchBuiltinAdapterNames(t *testing.T) {
	want := append([]string(nil), executor.BuiltinAdapterNames...)
	slices.Sort(want)

	for _, surface := range []Surface{SurfaceInProcess, SurfaceWorker} {
		r := executor.NewExecutorRegistry()
		Register(r, Options{Surface: surface, LookPath: stubLookPath})

		got := r.RegisteredAdapterNames()
		if !slices.Equal(got, want) {
			t.Errorf("surface %v: RegisteredAdapterNames = %v, executor.BuiltinAdapterNames = %v; "+
				"update BuiltinAdapterNames in the same change that changes Register", surface, got, want)
		}
		for _, name := range want {
			if !executor.IsRegisteredAdapter(name) {
				t.Errorf("surface %v: IsRegisteredAdapter(%q) = false, want true", surface, name)
			}
		}
	}
}

// TestIsRegisteredAdapter_RejectsUnregisteredNames guards the negative side:
// names that historically appeared in docs or offers must not pass the gate.
func TestIsRegisteredAdapter_RejectsUnregisteredNames(t *testing.T) {
	for _, name := range []string{"gemini", "stdio", "", "claude-code", "gpt"} {
		if executor.IsRegisteredAdapter(name) {
			t.Errorf("IsRegisteredAdapter(%q) = true, want false", name)
		}
	}
}

// TestSupportedAdaptersHint_ListsBuiltinAdapters pins the one producer of the
// user-facing list (help text, error text, generated daemon.yaml header).
func TestSupportedAdaptersHint_ListsBuiltinAdapters(t *testing.T) {
	const want = "claude, codex, opencode, pi"
	if got := executor.SupportedAdaptersHint(); got != want {
		t.Fatalf("SupportedAdaptersHint = %q, want %q", got, want)
	}
}
