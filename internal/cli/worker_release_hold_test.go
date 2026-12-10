package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestWorkerReleaseHoldCLIFlags(t *testing.T) {
	var commandFound bool
	for _, cmd := range workerCmd.Commands() {
		if cmd.Name() == "release-hold" {
			commandFound = true
			for _, name := range []string{"expected-revision", "reason", "request-id", "json"} {
				if cmd.Flags().Lookup(name) == nil {
					t.Errorf("missing flag %s", name)
				}
			}
			for _, name := range []string{"actor", "who", "operator", "force", "all", "age"} {
				if cmd.Flags().Lookup(name) != nil {
					t.Errorf("unapproved flag %s", name)
				}
			}
		}
	}
	if !commandFound {
		t.Fatal("missing stable worker release-hold leaf")
	}
}
func TestWorkerReleaseHoldUnsupportedBeforeRPC(t *testing.T) {
	tr := withDrainListingRouter(t, false, false)
	cmd, _, err := workerCmd.Find([]string{"release-hold"})
	if err != nil || cmd == workerCmd {
		t.Fatal("missing release command")
	}
	// Exercise a fresh leaf so flags and a cancelled test context cannot leak
	// into the shared command tree used by other package tests.
	cmd = newWorkerReleaseHoldCommand()
	var out, diagnostic bytes.Buffer
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostic)
	defer func() { cmd.SetOut(nil); cmd.SetErr(nil) }()
	if err := cmd.Flags().Parse([]string{"--expected-revision", "1", "--reason", "accept risk", "--request-id", "11111111-1111-4111-8111-111111111111", "--json"}); err != nil {
		t.Fatal(err)
	}
	err = cmd.RunE(cmd, []string{"hold"})
	coded, ok := err.(interface{ ExitCode() int })
	if !ok || coded.ExitCode() != 3 {
		t.Fatalf("unsupported exit: %v", err)
	}
	if len(tr.captured) != 0 {
		t.Fatal("unsupported provider received RPC")
	}
	var body struct {
		Error struct{ Code, Message string }
	}
	if json.Unmarshal(out.Bytes(), &body) != nil || body.Error.Code != "process_hold_release_unsupported" || body.Error.Message != "provider provider does not support audited process-hold release" {
		t.Fatalf("unstable error: %s", &out)
	}
	if strings.Contains(diagnostic.String(), "release operation_id=") {
		t.Fatal("announced mutating send on unsupported provider")
	}
}

type releaseCLITransport struct {
	fakeDaemonTransport
	protocol *plugin.ProtocolError
	failure  error
	result   json.RawMessage
}

func (tr *releaseCLITransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	_, _ = tr.fakeDaemonTransport.Send(ctx, req)
	return &plugin.Response{Type: plugin.TypeResponse, Result: tr.result, Error: tr.protocol, RequestID: req.RequestID}, tr.failure
}
func releaseCLIRouter(t *testing.T, tr *releaseCLITransport) {
	t.Helper()
	prior := newOneShotDaemonRouter
	t.Cleanup(func() { newOneShotDaemonRouter = prior })
	newOneShotDaemonRouter = func(_, _, _ string) (*plugin.ComponentRouter, func(), error) {
		pm := plugin.NewPluginManager()
		pm.InsertTestPlugin("provider", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainHold}}}})}, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: tr})
		return plugin.NewComponentRouter(pm), func() { _ = pm.Close() }, nil
	}
}

const releaseCLIOperation = "11111111-1111-4111-8111-111111111111"

// Frozen bytes independently pin the capstone's public command output.
const releaseCLIAuditJSON = `{"audit_id":"audit","operation_id":"11111111-1111-4111-8111-111111111111","provider":"provider","worker_id":"worker","hold_id":"hold","expected_hold_revision":1,"resulting_hold_revision":2,"actor":"uid:123","actor_source":"local_os_project_owner","reason":"accept risk","recorded_at":"2026-10-31T12:00:00Z","task_id":"task","lease_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","disposition":"operator_released_unproven","queue_effect":"requeued","snapshot":{"captured_at":"2026-10-31T12:00:00Z","process_drain":{"state":"unknown","evidence":[]},"fresh_census_state":"unavailable","unavailable_reason":"no_authenticated_engine_host_observer"},"snapshot_digest":"ae1bb093e7d63f36b206a4b2dc541fd715609ea3c5eca0fd37b2d26804ffac43"}`

func releaseCLIReceipt(t *testing.T) public.WorkerReleaseHoldResult {
	t.Helper()
	r, err := public.DecodeWorkerReleaseHoldResult([]byte(`{"audit":` + releaseCLIAuditJSON + `,"replayed":false}`))
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func invokeReleaseCLI(t *testing.T, jsonMode bool) (string, string, error) {
	t.Helper()
	cmd := newWorkerReleaseHoldCommand()
	var out, diagnostic bytes.Buffer
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostic)
	args := []string{"hold", "--expected-revision", "1", "--reason", "accept risk", "--request-id", releaseCLIOperation}
	if jsonMode {
		args = append(args, "--json")
	}
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), diagnostic.String(), err
}
func TestWorkerReleaseHoldCLIContractFor8430(t *testing.T) {
	tr := &releaseCLITransport{}
	releaseCLIRouter(t, tr)
	for _, replay := range []bool{false, true} {
		raw := []byte(fmt.Sprintf(`{"audit":%s,"replayed":%t}`, releaseCLIAuditJSON, replay))
		tr.result = raw
		out, diagnostic, err := invokeReleaseCLI(t, true)
		if err != nil || out != string(raw)+"\n" || diagnostic != "release operation_id="+releaseCLIOperation+"\n" {
			t.Fatalf("JSON contract: out=%s diagnostic=%s err=%v", out, diagnostic, err)
		}
		out, diagnostic, err = invokeReleaseCLI(t, false)
		audit := releaseCLIAuditJSON
		expected := fmt.Sprintf("released hold=hold revision=1->2 queue_effect=requeued audit_id=audit operation_id=%s replayed=%t\n%s\n", releaseCLIOperation, replay, audit)
		if err != nil || out != expected || diagnostic != "release operation_id="+releaseCLIOperation+"\n" {
			t.Fatalf("text contract: %s %s %v", out, diagnostic, err)
		}
	}
	if len(tr.captured) != 4 {
		t.Fatal("implicit retry")
	}
	for _, request := range tr.captured {
		if request.method != public.MethodWorkerReleaseHold {
			t.Fatal("wrong method")
		}
		p, err := public.DecodeWorkerReleaseHoldParams(request.params)
		if err != nil || p.OperationID != releaseCLIOperation || p.ExpectedHoldRevision != 1 || p.Reason != "accept risk" || p.HoldID != "hold" {
			t.Fatal("intent changed", err)
		}
	}
}
func TestWorkerReleaseHoldCLIErrorExitContract(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol *plugin.ProtocolError
		failure  error
		result   string
		exit     int
		code     string
	}{
		{name: "conflict", protocol: public.ErrorWithKind("CONFLICT", "secret-canary", public.ErrorKindProcessHoldConflict), exit: 4, code: "process_hold_conflict"},
		{name: "operator", protocol: public.ErrorWithKind("UNAUTHORIZED", "secret-canary", public.ErrorKindProcessHoldOperatorRequired), exit: 5, code: "process_hold_operator_required"},
		{name: "unsupported", protocol: public.ErrorWithKind("NOT_FOUND", "secret-canary", public.ErrorKindMethodNotFound), exit: 3, code: "process_hold_release_unsupported"},
		{name: "rollback", protocol: public.ErrorWithKind("INTERNAL", "secret-canary", "process_hold_release_failed"), exit: 1, code: "process_hold_release_failed"},
		{name: "transport", failure: errors.New("secret-canary"), exit: 6, code: "process_hold_release_outcome_unknown"},
		{name: "null", result: "null", exit: 6, code: "process_hold_release_outcome_unknown"},
		{name: "malformed", result: `{"secret":"secret-canary"}`, exit: 6, code: "process_hold_release_outcome_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &releaseCLITransport{protocol: tc.protocol, failure: tc.failure, result: json.RawMessage(tc.result)}
			releaseCLIRouter(t, tr)
			out, diagnostic, err := invokeReleaseCLI(t, true)
			coded, ok := err.(interface{ ExitCode() int })
			if !ok || coded.ExitCode() != tc.exit {
				t.Fatalf("wrong exit %v", err)
			}
			var body struct {
				Error struct {
					Code, Message string
					OperationID   string `json:"operation_id"`
				}
			}
			if json.Unmarshal([]byte(out), &body) != nil || body.Error.Code != tc.code || body.Error.OperationID != releaseCLIOperation {
				t.Fatalf("wrong error %s", out)
			}
			if strings.Contains(out+diagnostic+err.Error(), "secret-canary") {
				t.Fatal("secret leaked")
			}
			if len(tr.captured) != 1 {
				t.Fatal("stripped or repeated RPC")
			}
		})
	}
	t.Run("unrelated-receipt", func(t *testing.T) {
		r := releaseCLIReceipt(t)
		r.Audit.HoldID = "other"
		raw, _ := json.Marshal(r)
		tr := &releaseCLITransport{result: raw}
		releaseCLIRouter(t, tr)
		_, _, err := invokeReleaseCLI(t, true)
		if err.(interface{ ExitCode() int }).ExitCode() != 6 {
			t.Fatal("unrelated receipt accepted")
		}
	})
	t.Run("validation", func(t *testing.T) {
		cmd := newWorkerReleaseHoldCommand()
		cmd.SetArgs([]string{"hold", "--expected-revision", "0", "--reason", "accept risk"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		err := cmd.Execute()
		if err.(interface{ ExitCode() int }).ExitCode() != 2 {
			t.Fatal("wrong validation exit")
		}
	})
}

func TestWorkerReleaseHoldWorkerCredentialRefusedBeforeRPC(t *testing.T) {
	tr := withDrainListingRouter(t, true, false)
	t.Setenv("WEFT_WORKER_CREDENTIAL", "worker-credential-secret-canary")
	out, diagnostic, err := invokeReleaseCLI(t, true)
	if coded, ok := err.(interface{ ExitCode() int }); !ok || coded.ExitCode() != 5 {
		t.Fatalf("worker credential was sufficient operator authorization: %v", err)
	}
	if len(tr.captured) != 0 || strings.Contains(out+diagnostic, "worker-credential-secret-canary") {
		t.Fatal("worker intent reached RPC or leaked credential")
	}
}

type releaseFailWriter struct{}

func (releaseFailWriter) Write([]byte) (int, error) { return 0, errors.New("writer-secret-canary") }
func TestWorkerReleaseHoldUnknownOutcomeSurvivesOutputFailure(t *testing.T) {
	tr := &releaseCLITransport{failure: errors.New("transport-secret-canary")}
	releaseCLIRouter(t, tr)
	cmd := newWorkerReleaseHoldCommand()
	cmd.SetContext(t.Context())
	cmd.SetOut(releaseFailWriter{})
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"hold", "--expected-revision", "1", "--reason", "accept risk", "--request-id", releaseCLIOperation, "--json"})
	err := cmd.Execute()
	coded, ok := err.(interface{ ExitCode() int })
	if !ok || coded.ExitCode() != 6 {
		t.Fatalf("uncertain delivery became known rollback: %v", err)
	}
	if strings.Contains(err.Error(), "secret-canary") {
		t.Fatal("output error exposed arbitrary text")
	}
}
