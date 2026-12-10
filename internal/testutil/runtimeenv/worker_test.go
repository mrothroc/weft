package runtimeenv

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/workerscope"
)

const keychainEnv = "WEFT_WORKER_KEYCHAIN"

var validScope = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestRunWorkerSelectsOffAndScopeThenRestores(t *testing.T) {
	t.Setenv(keychainEnv, "operator-sentinel")
	t.Setenv(workerscope.ScopeEnv, "")
	var scope string
	code := RunWorker(func() int {
		if got := os.Getenv(keychainEnv); got != "off" {
			t.Errorf("%s = %q inside RunWorker, want off", keychainEnv, got)
		}
		scope = os.Getenv(workerscope.ScopeEnv)
		return 5
	})
	if code != 5 {
		t.Fatalf("exit = %d, want 5", code)
	}
	if !validScope.MatchString(scope) {
		t.Fatalf("scope = %q, want 32 lowercase hex", scope)
	}
	if os.Getenv(keychainEnv) != "operator-sentinel" || os.Getenv(workerscope.ScopeEnv) != "" {
		t.Fatal("worker settings not restored")
	}
}

func TestRunWorkerGivesEachOuterRunItsOwnScope(t *testing.T) {
	t.Setenv(workerscope.ScopeEnv, "")
	var scopes []string
	for range 2 {
		RunWorker(func() int { scopes = append(scopes, os.Getenv(workerscope.ScopeEnv)); return 0 })
	}
	if scopes[0] == scopes[1] {
		t.Fatalf("outer runs shared scope %q", scopes[0])
	}
}

func TestRunWorkerKeepsAnInheritedScope(t *testing.T) {
	const inherited = "0123456789abcdef0123456789abcdef"
	t.Setenv(workerscope.ScopeEnv, inherited)
	RunWorker(func() int {
		if got := os.Getenv(workerscope.ScopeEnv); got != inherited {
			t.Errorf("re-entered scope = %q, want inherited %q", got, inherited)
		}
		return 0
	})
}

func TestRunWorkerRefusesAMalformedScope(t *testing.T) {
	t.Setenv(workerscope.ScopeEnv, "not-a-scope")
	ran := false
	if code := RunWorker(func() int { ran = true; return 0 }); code != 1 || ran {
		t.Fatalf("exit = %d, ran = %v; want refusal before the callback", code, ran)
	}
}

func TestRunAppliesWorkerSetupOnTheMarkerFastPath(t *testing.T) {
	t.Setenv(MarkerEnv, "1")
	t.Setenv(keychainEnv, "")
	t.Setenv(workerscope.ScopeEnv, "")
	Run(func() int {
		if os.Getenv(keychainEnv) != "off" || !validScope.MatchString(os.Getenv(workerscope.ScopeEnv)) {
			t.Errorf("marker descendant ran without worker isolation: %s=%q scope=%q",
				keychainEnv, os.Getenv(keychainEnv), os.Getenv(workerscope.ScopeEnv))
		}
		return 0
	})
}

func TestWorkerEnvTransfersTheCurrentSettingsOnly(t *testing.T) {
	const scope = "0123456789abcdef0123456789abcdef"
	t.Setenv(keychainEnv, "off")
	t.Setenv(workerscope.ScopeEnv, scope)
	got := WorkerEnv([]string{"HOME=/fixture", keychainEnv + "=on", workerscope.ScopeEnv + "=stale", workerscope.GuardEnv + "=/stale"})
	want := []string{"HOME=/fixture", keychainEnv + "=off", workerscope.ScopeEnv + "=" + scope}
	if startup := workerscope.Receipt(); startup != "" {
		want = append(want, workerscope.GuardEnv+"="+startup)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("WorkerEnv = %q, want %q", got, want)
	}
}

func TestWorkerEnvNeverSynthesizesOff(t *testing.T) {
	t.Setenv(keychainEnv, "")
	if err := os.Unsetenv(keychainEnv); err != nil {
		t.Fatal(err)
	}
	t.Setenv(workerscope.ScopeEnv, "")
	t.Setenv(workerscope.GuardEnv, "")
	got := WorkerEnv([]string{"HOME=/fixture"})
	// The only key WorkerEnv may add here is the receipt this process started
	// with, which a gate run (make check, the split check) sets; off is never
	// synthesized and nothing else is added.
	want := []string{"HOME=/fixture"}
	if startup := workerscope.Receipt(); startup != "" {
		want = append(want, workerscope.GuardEnv+"="+startup)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("WorkerEnv = %q, want %q", got, want)
	}
}

// TestWorkerEnvCarriesTheStartupReceipt: a parent test that redirects or clears
// the guard key cannot move where its children record keychain attempts.
func TestWorkerEnvCarriesTheStartupReceipt(t *testing.T) {
	var want []string
	if startup := workerscope.Receipt(); startup != "" {
		want = []string{workerscope.GuardEnv + "=" + startup}
	}
	for _, value := range []string{"/redirected/receipt", ""} {
		t.Setenv(keychainEnv, "")
		t.Setenv(workerscope.ScopeEnv, "")
		t.Setenv(workerscope.GuardEnv, value)
		var guard []string
		for _, entry := range WorkerEnv(nil) {
			if strings.HasPrefix(entry, workerscope.GuardEnv+"=") {
				guard = append(guard, entry)
			}
		}
		if !slices.Equal(guard, want) {
			t.Fatalf("after t.Setenv(%q): child guard = %q, want the startup receipt %q", value, guard, want)
		}
	}
}
