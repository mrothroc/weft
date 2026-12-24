package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/redaction"
)

func TestEnvironmentProblemDisplay(t *testing.T) {
	if !strings.Contains(newTasksDispatchCommand().Long, "environment_problem") {
		t.Error("missing outcome in command help")
	}
	diagnostic := &executor.FailureDiagnostic{Reason: "ENVIRONMENT_PROBLEM/credential", Message: "registry refused"}
	for _, tc := range []struct {
		accepted   bool
		diagnostic *executor.FailureDiagnostic
		want       string
	}{
		{false, diagnostic, ""},
		{true, nil, ""},
		{true, &executor.FailureDiagnostic{Reason: "ENVIRONMENT_PROBLEM/other", Message: diagnostic.Message}, ""},
		{true, &executor.FailureDiagnostic{Reason: diagnostic.Reason, Message: "other"}, ""},
		{true, diagnostic, "environment_problem kind=\"credential\" detail=\"registry refused\"\n"},
	} {
		var buf bytes.Buffer
		p := executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: "ENVIRONMENT_PROBLEM/v1 credential registry refused", Diagnostic: tc.diagnostic}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := renderConfirmedEngineFailure(&buf, []executor.EventReceipt{{Accepted: tc.accepted, Event: &executor.RunEvent{Kind: "terminal_outcome", Payload: raw}}}); err != nil {
			t.Fatal(err)
		}
		if got := buf.String(); got != tc.want {
			t.Errorf("accepted=%t diagnostic=%+v report=%q want %q", tc.accepted, tc.diagnostic, got, tc.want)
		}
	}
}

func withEnvironmentProblemRouter(t *testing.T, responses map[string]json.RawMessage, supported bool) *fakeDaemonTransport {
	t.Helper()
	transport := &fakeDaemonTransport{responses: responses}
	var capabilities []plugin.CapabilityDecl
	if supported {
		capabilities = []plugin.CapabilityDecl{{Name: daemonproto.CapabilityEnvironmentProblems, Category: "execution", Trust: "local"}}
	}
	orig := newOneShotDaemonRouter
	t.Cleanup(func() { newOneShotDaemonRouter = orig })
	newOneShotDaemonRouter = func(_, _, _ string) (*plugin.ComponentRouter, func(), error) {
		pm := plugin.NewPluginManager()
		pm.InsertTestPlugin("fake-daemon", &plugin.ManagedPlugin{
			Discovered: plugin.DiscoveredPlugin{
				Manifest: &plugin.Manifest{Name: "fake-daemon", Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"daemon": {Enabled: true, Capabilities: capabilities},
				})},
				Source: plugin.SourceUser,
			},
			Transport:   transport,
			State:       plugin.StateActive,
			ActiveComps: map[string]bool{"daemon": true},
		})
		return plugin.NewComponentRouter(pm), func() { _ = pm.Close() }, nil
	}
	return transport
}

func TestEnvironmentProblemReadUnsupportedProvider(t *testing.T) {
	root := t.TempDir()
	seedAdhocOperation(t, root, `{"kind":"fail","version":1,"value":{"reason":"ENVIRONMENT_PROBLEM/v1 credential hidden detail"}}`)
	transport := withEnvironmentProblemRouter(t, nil, false)
	out, err := inspectFixture(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "environment_problem") {
		t.Fatalf("unsupported provider emitted a section: %s", out)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.captured) != 0 {
		t.Fatalf("unsupported provider was called %d times", len(transport.captured))
	}
}

func TestRunInspectEnvironmentProblemSupportedProviderRedacts(t *testing.T) {
	for _, key := range redaction.EnvKeys() {
		t.Setenv(key, "")
	}
	t.Setenv("WEFT_API_TOKEN", "synthetic-secret-canary")
	root := t.TempDir()
	seedAdhocOperation(t, root, `{"kind":"fail","version":1,"value":{"reason":"ENVIRONMENT_PROBLEM/v1 missing_input missing input synthetic-secret-canary"}}`)
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	params := daemonproto.EnvironmentProblemsParams{Version: 1, Mode: "inspect", Root: canonical, ProviderNamespace: "ns", RunID: "fixture"}
	result, err := json.Marshal(daemonproto.EnvironmentProblemsResult{
		EnvironmentProblemsParams: params,
		Items: []daemonproto.EnvironmentProblemRow{{
			Source: "adhoc", RunID: "fixture", Attempt: 1, ExecutionID: "exec", Generation: "1",
			ProjectID: "project", TaskID: "task", OccurredAt: "2026-12-01T00:00:00.000000000Z",
			Kind: "missing_input", Detail: "missing synthetic-secret-canary", Pending: true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	contract, err := json.Marshal(daemonproto.RunContractResult{Version: daemonproto.RunContractVersion, PoolAdmission: true, RunBinding: true, DedupNamespaceID: "ns"})
	if err != nil {
		t.Fatal(err)
	}
	withEnvironmentProblemRouter(t, map[string]json.RawMessage{
		daemonproto.MethodRunContract:         contract,
		daemonproto.MethodEnvironmentProblems: result,
	}, true)
	out, err := inspectFixture(t, root)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		EnvironmentProblem *struct {
			Kind   string `json:"kind"`
			Detail string `json:"detail"`
		} `json:"environment_problem"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.EnvironmentProblem == nil || report.EnvironmentProblem.Kind != "missing_input" {
		t.Fatalf("missing environment problem section: %s", out)
	}
	if strings.Contains(report.EnvironmentProblem.Detail, "synthetic-secret-canary") || report.EnvironmentProblem.Detail == "" {
		t.Fatalf("detail was not redacted: %q", report.EnvironmentProblem.Detail)
	}
	if len(report.EnvironmentProblem.Detail) > executor.EnvironmentProblemDetailLimit {
		t.Fatalf("detail exceeded limit: %d", len(report.EnvironmentProblem.Detail))
	}
}

func environmentInspectionFixture(t *testing.T, root, namespace, source, kind, detail string) map[string]json.RawMessage {
	t.Helper()
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	params := daemonproto.EnvironmentProblemsParams{Version: 1, Mode: "inspect", Root: canonical, ProviderNamespace: namespace, RunID: "fixture"}
	result, err := json.Marshal(daemonproto.EnvironmentProblemsResult{
		EnvironmentProblemsParams: params,
		Items: []daemonproto.EnvironmentProblemRow{{
			Source: source, RunID: "fixture", Attempt: 1, ExecutionID: "exec", Generation: "1",
			ProjectID: "project", TaskID: "task", OccurredAt: "2026-12-01T00:00:00.000000000Z",
			Kind: kind, Detail: detail,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]json.RawMessage{daemonproto.MethodEnvironmentProblems: result}
}

func TestRunInspectShowsEnvironmentProblemAdhoc(t *testing.T) {
	root := t.TempDir()
	seedAdhocOperation(t, root, `{"kind":"fail","version":1,"value":{"reason":"ENVIRONMENT_PROBLEM/v1 missing_input missing input"}}`)
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE adhoc_grants (lease_token TEXT, run_id TEXT, attempt INTEGER, source_root TEXT, task_ref TEXT);
CREATE TABLE adhoc_task_bindings (lease_token TEXT, plugin_owner TEXT, plugin_store_id TEXT, task_ref TEXT, phase TEXT);
INSERT INTO adhoc_grants VALUES ('lease', 'fixture', 1, ?, 'task');
INSERT INTO adhoc_task_bindings VALUES ('lease', 'weft-local', 'store-fixture', 'task', 'active');`, canonical); err != nil {
		t.Fatal(err)
	}
	const namespace = "weft-local-sqlite:v1:store-fixture"
	withEnvironmentProblemRouter(t, environmentInspectionFixture(t, root, namespace, "adhoc", "missing_input", "missing input"), true)
	output, err := inspectFixture(t, root)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		EnvironmentProblem *runInspectionEnvironmentProblem `json:"environment_problem"`
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.EnvironmentProblem == nil || report.EnvironmentProblem.Kind != "missing_input" || report.EnvironmentProblem.Source != "adhoc" || report.EnvironmentProblem.Detail != "missing input" {
		t.Fatalf("missing provider report: %s", output)
	}
}

func TestRunInspectShowsEnvironmentProblemPool(t *testing.T) {
	root := t.TempDir()
	seedAdhocOperation(t, root, `{"kind":"fail","version":1,"value":{"reason":"ordinary failure"}}`)
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := json.Marshal(poolstore.OperationRequest{Payload: []byte(`{"ref":{"scope":{"project_root":"` + canonical + `","provider_namespace":"ns-pool"}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE pool_runs (row_key TEXT, run_id TEXT, task_ref TEXT, request BLOB);
CREATE TABLE pool_operations (run_row TEXT, intent BLOB, created_at TEXT, op_key TEXT);
INSERT INTO pool_runs VALUES ('row', 'fixture', 'task', '{}');
INSERT INTO pool_operations VALUES ('row', ?, '2026-12-01T00:00:00.000000000Z', '0/adopt');`, intent); err != nil {
		t.Fatal(err)
	}
	withEnvironmentProblemRouter(t, environmentInspectionFixture(t, root, "ns-pool", "worker", "credential", "registry unavailable"), true)
	output, err := inspectFixture(t, root)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		EnvironmentProblem *runInspectionEnvironmentProblem `json:"environment_problem"`
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatal(err)
	}
	if report.EnvironmentProblem == nil || report.EnvironmentProblem.Kind != "credential" || report.EnvironmentProblem.Source != "worker" || report.EnvironmentProblem.Detail != "registry unavailable" {
		t.Fatalf("missing pool provider report: %s", output)
	}
}
