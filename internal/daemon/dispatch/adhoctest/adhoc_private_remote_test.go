//go:build darwin || linux

package adhoctest

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

func TestAdhocPrivateRemoteRefusalAndEngineEnvironment(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("helper-%t", enabled), func(t *testing.T) {
			const secret = "opaque-adhoc-credential-fixture"
			t.Setenv("HOME", t.TempDir())
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
				t.Setenv(key, "")
			}
			root, _, gates, a, deps := New(t, false)
			served := t.TempDir()
			bare := filepath.Join(served, "destination.git")
			Git(t, root, "clone", "--bare", "-q", root, bare)
			fixtureGitDisableBackgroundMaintenance(t, bare)
			Git(t, bare, "update-server-info")
			files := http.FileServer(http.Dir(served))
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, pass, ok := r.BasicAuth()
				if !ok || user != "fixture" || pass != secret {
					w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				files.ServeHTTP(w, r)
			}))
			defer server.Close()
			dir := t.TempDir()
			ca, config, marker := filepath.Join(dir, "ca"), filepath.Join(dir, "config"), filepath.Join(dir, "engine-environment")
			if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
				t.Fatal(err)
			}
			Git(t, root, "config", "--file", config, "http.sslCAInfo", ca)
			if enabled {
				helper := filepath.Join(dir, "helper")
				if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat >/dev/null\nif [ \"$1\" = get ]; then printf 'username=fixture\\npassword="+secret+"\\n'; fi\n"), 0700); err != nil {
					t.Fatal(err)
				}
				Git(t, root, "config", "--file", config, "credential.helper", helper)
			}
			t.Setenv("GIT_CONFIG_GLOBAL", config)
			Git(t, root, "remote", "add", "origin", server.URL+"/destination.git")
			a.Provisioner = sharedFactory
			configurePrivateRemoteFixtureEngine(t, a, marker)
			out, err := dispatch.NewService(deps).Dispatch(t.Context(), Input())
			if enabled {
				checkPrivateRemoteFixtureComplete(t, out, err, marker, secret)
			} else {
				var failure *executor.ExternalEffectCheckError
				if !errors.As(err, &failure) || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
					t.Fatalf("expected confirmed baseline escalation: %v", err)
				}
				if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
					t.Fatal("engine launched or marker indeterminate")
				}
				terminals := 0
				var event executor.EscalationEvent
				for _, delivery := range out.Observation.Events {
					if delivery.Event != nil && delivery.Event.Kind == "terminal_outcome" {
						terminals++
						var payload executor.TerminalPayload
						if err := json.Unmarshal(delivery.Event.Payload, &payload); err != nil {
							t.Fatal(err)
						}
						event = payload.Event
					}
				}
				if terminals != 1 || len(gates.inputs) != 0 {
					t.Fatalf("terminal events=%d gate calls=%d", terminals, len(gates.inputs))
				}
				if failure.Evidence.Reason != "remote_baseline_authentication_failed" || event.Metadata["external_effect_reason"] != failure.Evidence.Reason {
					t.Errorf("reason=%s event reason=%s, escalations=%d engine launches=0", failure.Evidence.Reason, event.Metadata["external_effect_reason"], terminals)
				}
				if !strings.Contains(event.Question, "Configure a credential helper for this remote in the operator's global or system Git configuration") || !strings.Contains(event.Question, `remote "origin" (fetch URL #1)`) {
					t.Error("missing remote identity or credential remedy")
				}
			}
			wire, marshalErr := json.Marshal(out.Observation)
			if marshalErr != nil || strings.Contains(string(wire), secret) || (err != nil && strings.Contains(err.Error(), secret)) {
				t.Fatal("credential disclosed outside the helper protocol")
			}
		})
	}
}

// The Git transport stand-in keeps dispatch, lease admission and terminal
// delivery real on hosts that prohibit TCP loopback.
func TestAdhocPrivateRemoteRefusalWithoutNetwork(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(key, "")
	}
	root, engine, gates, _, deps := New(t, false)
	deps.Adhoc.Provisioner = sharedFactory
	Git(t, root, "remote", "add", "origin", "https://example.invalid/private.git")
	installPrivateRemoteFixtureGit(t, `printf '%s\n' "fatal: could not read Username for 'https://example.invalid': terminal prompts disabled" >&2
exit 128`)
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), Input())
	var failure *executor.ExternalEffectCheckError
	if !errors.As(err, &failure) || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
		t.Fatalf("expected confirmed baseline escalation: %v", err)
	}
	terminals := 0
	var event executor.EscalationEvent
	for _, delivery := range out.Observation.Events {
		if delivery.Event != nil && delivery.Event.Kind == "terminal_outcome" {
			terminals++
			var payload executor.TerminalPayload
			if err := json.Unmarshal(delivery.Event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			event = payload.Event
		}
	}
	if terminals != 1 || len(engine.roots) != 0 || len(gates.inputs) != 0 {
		t.Fatalf("escalations=%d engine launches=%d gates=%d", terminals, len(engine.roots), len(gates.inputs))
	}
	if failure.Evidence.Reason != "remote_baseline_authentication_failed" || event.Metadata["external_effect_reason"] != failure.Evidence.Reason {
		t.Fatalf("reason=%s event reason=%s, escalations=%d engine launches=%d", failure.Evidence.Reason, event.Metadata["external_effect_reason"], terminals, len(engine.roots))
	}
	if !strings.Contains(event.Question, "Configure a credential helper for this remote in the operator's global or system Git configuration") || !strings.Contains(event.Question, `remote "origin" (fetch URL #1)`) {
		t.Error("missing remote identity or credential remedy")
	}
}

func configurePrivateRemoteFixtureEngine(t *testing.T, a *dispatch.AdhocDeps, marker string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(filepath.Dir(marker))
	if err != nil {
		t.Fatal(err)
	}
	marker = filepath.Join(dir, filepath.Base(marker))
	binary := filepath.Join(dir, "engine")
	// Drain stdin and capture the exported environment with shell builtins.
	// Join the commit before announcing completion, which cancels the engine.
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
while IFS= read -r request; do :; done
case "$1" in
  /*) ;;
  *) exit 3 ;;
esac
case "$1" in "$PWD"/*) exit 3 ;; esac
export -p > "$1"
git config --list --show-origin >> "$1"
printf 'fixture stage\n' >> result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid \
  -c commit.gpgsign=false -c core.hooksPath=/dev/null -c maintenance.auto=false \
  commit -qam fixture
printf '%s\n' '{"action":"complete","task_id":"fixture","evidence":[]}'
`)
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", stdio.NewFactory())
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", BinaryPath: binary, Args: []string{marker}, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	a.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
}

func checkPrivateRemoteFixtureComplete(t *testing.T, out dispatch.DispatchOutcome, err error, marker, secret string) {
	t.Helper()
	if err != nil {
		var reason string
		if out.Observation != nil {
			for _, delivery := range out.Observation.Events {
				if delivery.Event != nil && delivery.Event.Kind == "terminal_outcome" {
					var payload executor.TerminalPayload
					if err := json.Unmarshal(delivery.Event.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					reason = payload.Reason
					if reason == "" {
						reason = payload.Event.Reason
					}
				}
			}
		}
		var drainReasons []string
		var collectDrainReasons func(error)
		collectDrainReasons = func(cause error) {
			if observation, ok := cause.(*execproc.ProcessObservationError); ok && observation.Evidence != nil {
				drainReasons = append(drainReasons, observation.Evidence.Reason)
			}
			if joined, ok := cause.(interface{ Unwrap() []error }); ok {
				for _, child := range joined.Unwrap() {
					collectDrainReasons(child)
				}
			} else if child := errors.Unwrap(cause); child != nil {
				collectDrainReasons(child)
			}
		}
		collectDrainReasons(err)
		t.Fatalf("credentialed run did not complete: %v (terminal reason: %q, drain evidence reasons: %q)", err, reason, drainReasons)
	}
	env, err := os.ReadFile(marker)
	if err != nil || strings.Contains(string(env), secret) {
		t.Fatalf("engine environment check failed: %v", err)
	}
}

func installPrivateRemoteFixtureGit(t *testing.T, action string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = -c ] && [ "$3" = ls-remote ] && [ "$4" = --refs ]; then
` + action + `
fi
exec '` + realGit + `' "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestAdhocPrivateRemoteEngineEnvironmentWithoutNetwork(t *testing.T) {
	const secret = "opaque-adhoc-credential-fixture"
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, _, _, a, deps := New(t, false)
	a.Provisioner = sharedFactory
	head := Git(t, root, "rev-parse", "HEAD")
	Git(t, root, "remote", "add", "origin", "https://example.invalid/private.git")
	installPrivateRemoteFixtureGit(t, "printf '%s\\trefs/heads/main\\n' "+head+"; exit 0")
	marker := filepath.Join(t.TempDir(), "engine-environment")
	configurePrivateRemoteFixtureEngine(t, a, marker)
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), Input())
	checkPrivateRemoteFixtureComplete(t, out, err, marker, secret)
}
