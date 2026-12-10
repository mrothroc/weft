package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

const (
	discardHeldOperation   = "22222222-2222-4222-8222-222222222222"
	discardHeldFingerprint = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// Frozen bytes pin the public receipt the command prints.
const discardHeldAuditJSON = `{"audit_id":"audit","operation_id":"22222222-2222-4222-8222-222222222222","provider":"weft-local","lease_fingerprint":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","lease_generation":"3","actor":"uid:123","actor_source":"local_os_project_owner","reason":"exported checkout","recorded_at":"2026-12-05T12:00:00Z","task_id":"task","run_id":"run","hold_reason":"tmpdir_uncovered_changes","runtime_locator":"/tmp/allocation","disposition":"operator_discarded","queue_status":"failed","task_effect":"released"}`

func TestWorkspaceRecoveryDiscardHeldCLIFlags(t *testing.T) {
	cmd, _, err := workspaceCmd.Find([]string{"recovery-discard-held"})
	if err != nil || cmd == workspaceCmd {
		t.Fatal("missing workspace recovery-discard-held leaf")
	}
	for _, name := range []string{"root", "expected-generation", "reason", "request-id", "json"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("missing flag %s", name)
		}
	}
	for _, name := range []string{"actor", "operator", "force", "all", "release", "delete", "prune"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("unapproved flag %s", name)
		}
	}
}

func invokeDiscardHeldCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := newWorkspaceDiscardHeldCommand()
	var out, diagnostic bytes.Buffer
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostic)
	if args == nil {
		args = []string{discardHeldFingerprint, "--expected-generation", "3", "--reason", "exported checkout", "--request-id", discardHeldOperation}
	}
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), diagnostic.String(), err
}

func TestWorkspaceRecoveryDiscardHeldCLIContract(t *testing.T) {
	tr := &releaseCLITransport{}
	releaseCLIRouter(t, tr)
	for _, replay := range []bool{false, true} {
		raw := []byte(fmt.Sprintf(`{"audit":%s,"replayed":%t}`, discardHeldAuditJSON, replay))
		tr.result = raw
		out, diagnostic, err := invokeDiscardHeldCLI(t, discardHeldFingerprint, "--expected-generation", "3", "--reason", "exported checkout", "--request-id", discardHeldOperation, "--json")
		if err != nil || out != string(raw)+"\n" || diagnostic != "discard operation_id="+discardHeldOperation+"\n" {
			t.Fatalf("JSON contract: out=%s diagnostic=%s err=%v", out, diagnostic, err)
		}
		out, _, err = invokeDiscardHeldCLI(t)
		want := fmt.Sprintf("discarded held tmpdir row lease_fingerprint=%s generation=3 task=task task_effect=released allocation=/tmp/allocation audit_id=audit operation_id=%s replayed=%t\n%s\n", discardHeldFingerprint, discardHeldOperation, replay, discardHeldAuditJSON)
		if err != nil || out != want {
			t.Fatalf("text contract:\n got %q\nwant %q\nerr=%v", out, want, err)
		}
	}
	if len(tr.captured) != 4 {
		t.Fatal("implicit retry")
	}
	for _, request := range tr.captured {
		p, err := public.DecodeWorkspaceRecoveryDiscardHeldParams(request.params)
		if request.method != public.MethodWorkspaceRecoveryDiscardHeld || err != nil || p.OperationID != discardHeldOperation ||
			p.LeaseFingerprint != discardHeldFingerprint || p.ExpectedLeaseGeneration != "3" || p.Reason != "exported checkout" {
			t.Fatalf("intent changed: %s %s err=%v", request.method, request.params, err)
		}
	}
}

func TestWorkspaceRecoveryDiscardHeldCLIErrorExitContract(t *testing.T) {
	audit := func(field, value string) string {
		return `{"audit":` + strings.Replace(discardHeldAuditJSON, field, value, 1) + `,"replayed":false}`
	}
	for _, tc := range []struct {
		name     string
		protocol *plugin.ProtocolError
		failure  error
		result   string
		exit     int
		code     string
	}{
		{name: "conflict", protocol: public.ErrorWithKind("CONFLICT", "secret-canary", public.ErrorKindTmpdirRecoveryConflict), exit: 4, code: "tmpdir_recovery_conflict"},
		{name: "process held", protocol: public.ErrorWithKind("CONFLICT", "secret-canary", public.ErrorKindTmpdirRecoveryProcessHeld), exit: 4, code: "tmpdir_recovery_process_held"},
		{name: "operator", protocol: public.ErrorWithKind("UNAUTHORIZED", "secret-canary", public.ErrorKindTmpdirRecoveryOperatorRequired), exit: 5, code: "tmpdir_recovery_operator_required"},
		{name: "unsupported", protocol: public.ErrorWithKind("NOT_FOUND", "secret-canary", public.ErrorKindMethodNotFound), exit: 3, code: "tmpdir_recovery_discard_unsupported"},
		{name: "rollback", protocol: public.ErrorWithKind("INTERNAL", "secret-canary", "tmpdir_recovery_discard_failed"), exit: 1, code: "tmpdir_recovery_discard_failed"},
		{name: "transport", failure: errors.New("secret-canary"), exit: 6, code: "tmpdir_recovery_discard_outcome_unknown"},
		{name: "null", result: "null", exit: 6, code: "tmpdir_recovery_discard_outcome_unknown"},
		{name: "malformed", result: `{"secret":"secret-canary"}`, exit: 6, code: "tmpdir_recovery_discard_outcome_unknown"},
		{name: "other operation", result: audit(`"operation_id":"22222222-2222-4222-8222-222222222222"`, `"operation_id":"33333333-3333-4333-8333-333333333333"`), exit: 6, code: "tmpdir_recovery_discard_outcome_unknown"},
		{name: "other row", result: audit(`"lease_fingerprint":"bbbb`, `"lease_fingerprint":"cccc`), exit: 6, code: "tmpdir_recovery_discard_outcome_unknown"},
		{name: "other generation", result: audit(`"lease_generation":"3"`, `"lease_generation":"4"`), exit: 6, code: "tmpdir_recovery_discard_outcome_unknown"},
		{name: "other reason", result: audit(`"reason":"exported checkout"`, `"reason":"other"`), exit: 6, code: "tmpdir_recovery_discard_outcome_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &releaseCLITransport{protocol: tc.protocol, failure: tc.failure, result: json.RawMessage(tc.result)}
			releaseCLIRouter(t, tr)
			out, diagnostic, err := invokeDiscardHeldCLI(t, discardHeldFingerprint, "--expected-generation", "3", "--reason", "exported checkout", "--request-id", discardHeldOperation, "--json")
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
			if json.Unmarshal([]byte(out), &body) != nil || body.Error.Code != tc.code || body.Error.OperationID != discardHeldOperation {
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
}

func TestWorkspaceRecoveryDiscardHeldCLIRefusesBeforeRPC(t *testing.T) {
	for name, args := range map[string][]string{
		"no fingerprint":     {"--expected-generation", "3", "--reason", "r"},
		"short fingerprint":  {"abc", "--expected-generation", "3", "--reason", "r"},
		"missing generation": {discardHeldFingerprint, "--reason", "r"},
		"zero generation":    {discardHeldFingerprint, "--expected-generation", "0", "--reason", "r"},
		"padded generation":  {discardHeldFingerprint, "--expected-generation", "03", "--reason", "r"},
		"blank reason":       {discardHeldFingerprint, "--expected-generation", "3", "--reason", " "},
		"bad request id":     {discardHeldFingerprint, "--expected-generation", "3", "--reason", "r", "--request-id", "op"},
		"unknown flag":       {discardHeldFingerprint, "--expected-generation", "3", "--reason", "r", "--force"},
	} {
		t.Run(name, func(t *testing.T) {
			tr := &releaseCLITransport{}
			releaseCLIRouter(t, tr)
			_, _, err := invokeDiscardHeldCLI(t, append(args, "--json")...)
			coded, ok := err.(interface{ ExitCode() int })
			if !ok || coded.ExitCode() != 2 || len(tr.captured) != 0 {
				t.Fatalf("exit=%v captured=%d", err, len(tr.captured))
			}
		})
	}
	t.Run("worker credential", func(t *testing.T) {
		tr := &releaseCLITransport{}
		releaseCLIRouter(t, tr)
		t.Setenv("WEFT_WORKER_CREDENTIAL", "worker-token-canary")
		out, _, err := invokeDiscardHeldCLI(t, discardHeldFingerprint, "--expected-generation", "3", "--reason", "r", "--json")
		coded, ok := err.(interface{ ExitCode() int })
		if !ok || coded.ExitCode() != 5 || len(tr.captured) != 0 || strings.Contains(out, "worker-token-canary") {
			t.Fatalf("exit=%v captured=%d out=%s", err, len(tr.captured), out)
		}
	})
}
