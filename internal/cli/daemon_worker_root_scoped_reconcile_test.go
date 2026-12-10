package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/config"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

func TestLoadWorkerPlugins_RootScopedDerivationAfterReconcile(t *testing.T) {
	binary := registrationProbeBinary(t)

	for _, tc := range []struct {
		name                        string
		reconcileFails, deriveFails bool
	}{
		{"reconcile_ok", false, false},
		{"reconcile_warns", true, false},
		{"reconcile_warns_derivation_fails", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupRootScopedSelectorTest(t)
			root := t.TempDir()
			base := rootScopedTestCredential(rootScopedBaseWorkerID, "root-scope-base-access-token")
			base.AccessTokenExpiry = time.Now().Add(time.Hour)
			setRootScopedCredentialEnv(t, base)
			mustWriteWorkerPin(t, base.WorkerID, rootScopedRepoA)
			derivedID := deriveRootScopedWorkerID(base.WorkerID, root)
			child := rootScopedTestCredential(derivedID, "root-scope-child-access-token")
			child.AccessTokenExpiry = base.AccessTokenExpiry
			result, err := json.Marshal(daemonproto.WorkerDeriveRootCredentialResult{
				Credential: child, WorkerID: derivedID, ParentWorkerID: base.WorkerID,
				RootFingerprint: computeRootFingerprint(base.WorkerID, root),
			})
			if err != nil {
				t.Fatal(err)
			}
			response := transport.Response{Result: result}
			if tc.deriveFails {
				response = transport.Response{Error: &transport.ProtocolError{Code: transport.ProtocolCodeInternal, Message: "fixture derivation refused"}}
			}
			raw, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "derive-response.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}

			oldDiscover, oldRegistry := workerPluginDiscoverEnabled, DaemonCapabilityRegistry
			t.Cleanup(func() { workerPluginDiscoverEnabled, DaemonCapabilityRegistry = oldDiscover, oldRegistry })
			DaemonCapabilityRegistry = capability.New()
			workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
				discovered := []plugin.DiscoveredPlugin{{
					Source: plugin.SourceUser, Dir: filepath.Dir(binary),
					Manifest: &plugin.Manifest{
						Name: "remote-worker", Version: "1.0.0", Transport: "stdio", Binary: binary,
						ConsumesCredentials: true,
						Components: plugin.NewComponentMap(map[string]*plugin.Component{
							"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{
								{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
							}},
						}),
					},
				}}
				if tc.reconcileFails {
					discovered = append(discovered, plugin.DiscoveredPlugin{
						Source: plugin.SourceProject, Dir: root,
						Manifest: &plugin.Manifest{
							Name: "broken-gates", Version: "1.0.0", Transport: "stdio", Binary: "true",
							Components: plugin.NewComponentMap(map[string]*plugin.Component{"gates": {Enabled: true}}),
						},
					})
				}
				return discovered, nil
			}
			var logs bytes.Buffer
			oldLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(oldLogger) })

			_, pm, selected, loadErr := loadWorkerPlugins(context.Background(), root, "https://api.example.invalid")
			t.Cleanup(func() { _ = pm.Close() })
			const reconcileCause = "activating [gates] on broken-gates"
			if warned := strings.Contains(logs.String(), reconcileCause); warned != tc.reconcileFails {
				t.Fatalf("reconcile warning=%v, want %v: %s", warned, tc.reconcileFails, logs.String())
			}
			requestBytes, err := os.ReadFile(filepath.Join(root, "derive-request.json"))
			if err != nil {
				t.Fatalf("daemon plugin never received %s (selected WorkerID=%q, load error=%v): %v", daemonproto.MethodWorkerDeriveRootCredential, selected.credential.WorkerID, loadErr, err)
			}
			var req transport.Request
			if err := json.Unmarshal(requestBytes, &req); err != nil {
				t.Fatal(err)
			}
			if req.Component != "daemon" || req.Method != daemonproto.MethodWorkerDeriveRootCredential {
				t.Fatalf("transport received %s.%s, want daemon.%s", req.Component, req.Method, daemonproto.MethodWorkerDeriveRootCredential)
			}
			var params daemonproto.WorkerDeriveRootCredentialParams
			if err := json.Unmarshal(req.Params, &params); err != nil || params.ProjectRoot != root {
				t.Fatalf("derive project root=%q, want %q: %v", params.ProjectRoot, root, err)
			}
			if tc.deriveFails {
				if loadErr == nil || !strings.Contains(loadErr.Error(), reconcileCause) || !strings.Contains(loadErr.Error(), "fixture derivation refused") {
					t.Fatalf("want reconcile and derivation causes, got %v", loadErr)
				}
				var drift *errProjectRootDrift
				if !errors.As(loadErr, &drift) || drift.workerID != base.WorkerID || drift.resolved != root {
					t.Fatalf("derivation failure must retain wrapped root drift: %v", loadErr)
				}
				if selected.credential.WorkerID != "" {
					t.Fatalf("failed derivation returned selected worker %q", selected.credential.WorkerID)
				}
				assertNoWorkerPin(t, derivedID)
				return
			}
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if selected.credential.WorkerID != derivedID || !selected.derived {
				t.Fatalf("selected WorkerID=%q derived=%v, want child %q", selected.credential.WorkerID, selected.derived, derivedID)
			}
			assertWorkerPin(t, derivedID, root)
			mp, _ := pm.GetPlugin("remote-worker")
			var forwarded workercred.Credential
			if err := json.Unmarshal([]byte(mp.Discovered.Env[workercred.EnvCredentialVariable]), &forwarded); err != nil || forwarded.WorkerID != derivedID {
				t.Fatalf("restart credential WorkerID=%q, want %q: %v", forwarded.WorkerID, derivedID, err)
			}
		})
	}
}
