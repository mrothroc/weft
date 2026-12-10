package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestDaemonCostsAbsentStorePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, group string
		alternate   bool
	}{
		{name: "alternate", group: "executor", alternate: true},
		{name: "canonical-by-executor", group: "executor"},
		{name: "canonical-by-project", group: "project"},
		{name: "canonical-by-release", group: "release"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, selected, canonical, p := absentDaemonStoreFixture(t, tc.alternate)
			reg := NewRegistry()
			RegisterDaemonCostHandlers(reg, p)
			params := daemonproto.CostsSummaryParams{GroupBy: tc.group}
			raw, err := callStorePolicyDaemon(t, reg, daemonproto.MethodCostsSummary, params)
			if tc.alternate {
				assertDaemonStoreRefusal(t, err, selected, canonical)
				return
			}
			var summary daemonproto.CostsSummaryResult
			if err != nil || json.Unmarshal(raw, &summary) != nil || summary.GroupBy != tc.group ||
				len(summary.Executors) != 0 || len(summary.Groups) != 0 ||
				summary.Total == nil || *summary.Total != (daemonproto.CostTotalSummary{}) {
				t.Errorf("canonical absent costs = %s, %v", raw, err)
			}
			assertDaemonStoreAbsent(t, canonical)

			// Compare the same registered route against a subsequently created
			// empty store. An absent read must leave the backend retryable.
			s, err := storeinit.OpenSQLite(canonical, root, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			existing, err := callStorePolicyDaemon(t, reg, daemonproto.MethodCostsSummary, params)
			if err != nil || string(existing) != string(raw) {
				t.Errorf("existing empty costs = %s, %v, canonical absence was %s", existing, err, raw)
			}
		})
	}
}

func TestDaemonWorkerAbsentStorePolicy(t *testing.T) {
	for _, method := range []string{daemonproto.MethodWorkerList, daemonproto.MethodWorkerLiveness, daemonproto.MethodWorkerRegister} {
		t.Run(method, func(t *testing.T) {
			for _, name := range []string{"alternate", "canonical"} {
				t.Run(name, func(t *testing.T) {
					root, selected, canonical, p := absentDaemonStoreFixture(t, name == "alternate")
					reg := NewRegistry()
					RegisterDaemonWorkerHandlers(reg, p)
					identity := coreworker.WorkerIdentity{
						WorkerID: "absent-store-worker",
						Engines:  []string{"codex"},
						Labels:   map[string]string{coreworker.ProjectRootLabel: root},
					}
					var params any
					switch method {
					case daemonproto.MethodWorkerList:
						params = daemonproto.WorkerListParams{IncludeProcessDrains: true}
					case daemonproto.MethodWorkerLiveness:
						params = daemonproto.WorkerLivenessParams{ProjectRoot: root}
					case daemonproto.MethodWorkerRegister:
						params = daemonproto.WorkerRegisterParams{Identity: identity}
					}
					raw, err := callStorePolicyDaemon(t, reg, method, params)
					if name == "alternate" && method != daemonproto.MethodWorkerRegister {
						assertDaemonStoreRefusal(t, err, selected, canonical)
						return
					}
					if err != nil {
						t.Errorf("canonical %s: %v", method, err)
					}
					switch method {
					case daemonproto.MethodWorkerList:
						list, err := daemonproto.DecodeWorkerListResult(raw, true)
						if err != nil || list.ObservedAt == nil || list.Workers == nil || len(list.Workers) != 0 {
							t.Errorf("canonical absent list = %s, %v", raw, err)
						}
						assertDaemonStoreAbsent(t, canonical)
					case daemonproto.MethodWorkerLiveness:
						var liveness daemonproto.WorkerLivenessResult
						if err := json.Unmarshal(raw, &liveness); err != nil || liveness.ProjectRoot != root ||
							liveness.Found || liveness.WorkerID != "" || liveness.LastSeen != nil {
							t.Errorf("canonical absent liveness = %s, %v", raw, err)
						}
						assertDaemonStoreAbsent(t, canonical)
					case daemonproto.MethodWorkerRegister:
						var result coreworker.RegisterResponse
						if err := json.Unmarshal(raw, &result); err != nil || !result.Accepted || result.WorkerID != identity.WorkerID {
							t.Fatalf("canonical register = %s, %v", raw, err)
						}
						t.Cleanup(func() {
							if _, err := reg.HandleRequest(context.WithoutCancel(t.Context()), "deregister", daemonproto.ComponentDaemon, daemonproto.MethodWorkerDeregister, json.RawMessage("{}")); err != nil {
								t.Errorf("deregister: %v", err)
							}
						})
						if _, err := os.Stat(selected); err != nil {
							t.Errorf("successful registration did not create the selected store: %v", err)
						}
						if name == "alternate" {
							assertDaemonStoreAbsent(t, canonical)
						}
						raw, err := callStorePolicyDaemon(t, reg, daemonproto.MethodWorkerLiveness, daemonproto.WorkerLivenessParams{ProjectRoot: root})
						var liveness daemonproto.WorkerLivenessResult
						if err != nil || json.Unmarshal(raw, &liveness) != nil || !liveness.Found || liveness.WorkerID != identity.WorkerID {
							t.Errorf("read after registration = %s, %v", raw, err)
						}
					}
				})
			}
		})
	}
}

func absentDaemonStoreFixture(t *testing.T, alternate bool) (root, selected, canonical string, p *weftlocal.Plugin) {
	t.Helper()
	root = t.TempDir()
	state := filepath.Join(root, ".weft")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	canonical = filepath.Join(state, "sdlc.db")
	selected = canonical
	if alternate {
		selected = filepath.Join(root, "uncreated", "store.db")
	}
	var err error
	p, err = weftlocal.New(selected, weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return root, selected, canonical, p
}

func callStorePolicyDaemon(t *testing.T, reg *Registry, method string, params any) (json.RawMessage, error) {
	t.Helper()
	data, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return reg.HandleRequest(t.Context(), "store-policy", daemonproto.ComponentDaemon, method, data)
}

func assertDaemonStoreRefusal(t *testing.T, err error, selected, canonical string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), canonical) {
		t.Errorf("expected refusal naming %q and %q, got %v", selected, canonical, err)
	}
	assertDaemonStoreAbsent(t, selected, filepath.Dir(selected), canonical)
}

func assertDaemonStoreAbsent(t *testing.T, selected string, extra ...string) {
	t.Helper()
	for _, path := range append([]string{selected, selected + "-wal", selected + "-shm", selected + "-journal"}, extra...) {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %q to stay absent, stat error = %v", path, err)
		}
	}
}
