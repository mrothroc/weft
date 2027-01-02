//go:build unix

package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/execproc"
	core "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

const routerModel = "openrouter/deepseek/deepseek-v4.1-flash:nitro"

func TestPiProbeReadinessProviderCredential(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_TASK_TOKEN", "ambient")
	t.Setenv("OPENAI_API_KEY", "other")
	for _, name := range []string{"pi", "pig"} {
		binary := filepath.Join(t.TempDir(), name)
		script := `#!/bin/sh
if [ "$#" = 6 ] && [ "$*" = "auth check --model ` + routerModel + ` --json --no-refresh" ] && [ -z "$WEFT_TASK_TOKEN$OPENAI_API_KEY" ]; then
 if [ -n "${OPENROUTER_API_KEY## }" ] || [ -f "$HOME/stored" ]; then
 echo '{"status":"ready","provider":"openrouter","authType":"api_key"}'
 exit 0
 fi
 echo '{"status":"not_ready","provider":"openrouter","reason":"credentials_not_configured"}'
 exit 1
fi
exit 9
`
		if name == "pi" {
			script = "#!/bin/sh\necho started > \"$0.started\"\nexit 9\n"
		}
		executortest.WriteFakeEngine(t, binary, script)
		for _, tc := range []struct {
			label, key string
			profile    []string
			want       executor.Readiness
		}{
			{"missing", "", nil, executor.ReadinessUnavailable},
			{"filtered", "fixture", nil, executor.ReadinessUnavailable},
			{"empty", "", []string{"OPENROUTER_API_KEY"}, executor.ReadinessUnavailable},
			{"blank", " ", []string{"OPENROUTER_API_KEY"}, executor.ReadinessUnavailable},
			{"present", "fixture", []string{"OPENROUTER_API_KEY"}, executor.ReadinessReady},
		} {
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				t.Setenv("OPENROUTER_API_KEY", tc.key)
				for _, factory := range []executor.AdapterFactory{NewAdapterFactory(nil), NewWorkerAdapterFactory(false, core.VerbosityQuiet, nil)} {
					for _, inv := range []*executor.InvocationSettings{nil, {}} {
						instance, err := factory(executor.ExecutorConfig{BinaryPath: binary, Model: routerModel, EnvAllowlist: tc.profile, Invocation: inv})
						if err != nil {
							t.Fatal(err)
						}
						probe, ok := instance.(executor.ReadinessProbe)
						if !ok {
							t.Fatalf("%T lacks readiness", instance)
						}
						if got, err := probe.ProbeReadiness(t.Context()); err != nil || got != tc.want {
							t.Fatalf("%T got %v %v want %v", instance, got, err, tc.want)
						}
					}
				}
			})
		}
		if name == "pig" {
			if err := os.WriteFile(filepath.Join(home, "stored"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			probe := NewExecutor(Config{BinaryPath: binary, Model: routerModel})
			if state, err := probe.ProbeReadiness(t.Context()); err != nil || state != executor.ReadinessReady {
				t.Fatalf("stored login: %v %v", state, err)
			}
		}
		if _, err := os.Stat(binary + ".started"); !os.IsNotExist(err) {
			t.Fatal("stock pi was launched")
		}
	}
}

// PiG 1.7.0, --mode json --model openrouter/deepseek/deepseek-v4.1-flash:nitro,
// empty HOME and no provider key. The temporary root is normalized. A session header preceded the stderr refusal.
func TestPiCapturedOpenRouterRefusalIsEngineUnauthenticated(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "pig")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
while IFS= read -r line; do :; done
printf '%s' '{"type":"session","version":3,"id":"01a2d3e5-fee1-7234-9b77-2dce70a7e2a8","timestamp":"2027-01-02T00:56:35.297Z","cwd":"/fixture/cwd"}
'
printf '%s' 'No API key found for openrouter.

Use /login to log into a provider via OAuth or API key. See:
  /fixture/home/.pig/docs/bundle-79b4c26597c9682f/providers.md
  /fixture/home/.pig/docs/bundle-79b4c26597c9682f/models.md
' >&2
exit 1
`)
	a := NewExecutor(Config{BinaryPath: binary, Model: routerModel, Timeout: executortest.Timeout()})
	events, err := a.Execute(t.Context(), t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "fixture", Description: "credential diagnostic only"}})
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for event := range events {
		switch ev := event.(type) {
		case executor.CompleteEvent:
			t.Fatal("unexpected completion")
		case executor.FailedEvent:
			failed++
			var exit *core.EngineExitError
			if !errors.As(ev.Err, &exit) || exit.LegacyRetry || exit.FailureCode != core.EvidenceProviderAuth || exit.Diagnostic.Reason != "ENGINE_UNAUTHENTICATED" {
				t.Errorf("unexpected failure %v", ev.Err)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("failed events %d", failed)
	}
}

func TestPiReadinessInconclusive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []Config{
		{Model: routerModel}, // native login may be available
		{Model: routerModel, EnvAllowlist: []string{}},
		{Model: "sonnet"},
		{Model: "openrouter/*"},
		{Model: "other/model"},
		{Model: routerModel, BinaryPath: "wrapper"},
	} {
		if got, err := NewExecutor(cfg).ProbeReadiness(t.Context()); got != executor.ReadinessUnknown || err != nil {
			t.Errorf("got %v %v", got, err)
		}
	}
	binary := filepath.Join(t.TempDir(), "pig")
	blocked, fire := executortest.ReadinessTimeout(t)
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\n"+blocked)
	ctx, cancel := execproc.TimeoutContext(t.Context(), executor.DefaultReadinessProbeTimeout, fire)
	defer cancel()
	if got, err := NewExecutor(Config{BinaryPath: binary, Model: routerModel}).ProbeReadiness(ctx); got != executor.ReadinessUnknown || err != nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("blocked: %v %v %v", got, err, ctx.Err())
	}
}

func TestPigReadinessRejectsAmbiguousEvidence(t *testing.T) {
	const missing = `{"provider":"openrouter","status":"not_ready","reason":"credentials_not_configured"}`
	for _, result := range []execproc.Result{
		{Class: execproc.ExitError, ExitCode: 1, Stdout: "not JSON"},
		{Class: execproc.ExitError, ExitCode: 1, Stdout: `{"provider":"openrouter","status":"ready","status":"not_ready","reason":"credentials_not_configured"}`},
		{Class: execproc.ExitError, ExitCode: 1, Stdout: `{"provider":"openai","status":"not_ready","reason":"credentials_not_configured"}`},
		{Class: execproc.ExitError, ExitCode: 1, Stdout: `{"provider":"openrouter","status":"not_ready","reason":"expired"}`},
		{Class: execproc.ExitError, ExitCode: 1, Stdout: missing, StdoutTruncated: true},
		{Class: execproc.ExitError, ExitCode: 1, Stdout: missing, Stderr: "warning"},
		{Class: execproc.ExitError, ExitCode: 2, Stdout: missing},
		{Class: execproc.Success, Stdout: missing},
	} {
		if got := pigReadiness(result, "openrouter"); got != executor.ReadinessUnknown {
			t.Errorf("accepted ambiguous reply %+v", result)
		}
	}
}
