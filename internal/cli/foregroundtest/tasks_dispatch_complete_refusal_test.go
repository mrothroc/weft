//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

func TestDispatchCompleteRefusalOutcome(t *testing.T) {
	const reason = "provider rejected completion: acceptance evidence missing"
	for _, tc := range []struct {
		name, mode, format, outcome string
		code                        int
	}{
		{"text refusal", "refused", "text", "refused", 2},
		{"json refusal", "refused", "json", "refused", 2},
		{"lost response", "lost", "json", "delivery_unconfirmed", 8},
		{"malformed response", "malformed", "json", "delivery_unconfirmed", 8},
		{"timed out response", "timed-out", "json", "delivery_unconfirmed", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, engine, _, a, deps := cliWorkflowFixture(t)
			scope := daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "ns", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}
			provider := adhocpolicy.New(scope, func(_ context.Context, p daemonproto.AdhocEffectParams) (string, error) {
				switch p.Operation.Kind {
				case "reserve":
					return "reserved", nil
				case "complete":
					if tc.mode == "refused" {
						return "", errors.New(reason)
					}
					return "closing", nil
				case "fail", "escalate":
					return "closing", nil
				case "release":
					return "closed", nil
				default:
					return "active", nil
				}
			})
			a.TaskOwner = "fixture"
			a.ReferenceBootstrap = func(ctx context.Context, s *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
				return s.ReferenceBootstrap(ctx, a.TaskOwner)
			}
			a.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodTaskAdhocApply {
					p, err := daemonproto.DecodeAdhocEffectParams(raw)
					if err != nil {
						return nil, err
					}
					if p.Operation.Kind == "complete" {
						switch tc.mode {
						case "lost":
							return nil, errors.New("connection lost after Complete submission")
						case "malformed":
							return json.RawMessage(`{}`), nil
						case "timed-out":
							return nil, context.DeadlineExceeded
						}
					}
				}
				return provider.Call(ctx, method, raw)
			}
			policy := clifixture.DiagnosticPolicy{}
			deps.DispatchDeps = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}
			deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
				return dispatch.PrerequisiteResult{MayBegin: true}, nil
			}
			deps.WorkflowStartStateResolver = policy
			tool := mcp.NewDaemonToolWithDeps(nil, deps)
			setDispatchParityCLI(t, tool)
			var out bytes.Buffer
			tasksDispatchCmd.SetOut(&out)
			args := []string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "cli-fixture", "--root", root}
			if tc.format == "json" {
				args = append(args, "--output-format", "json")
			}
			tasksDispatchCmd.SetArgs(args)
			err := tasksDispatchCmd.Execute()
			var exit *cli.DispatchExitError
			if !errors.As(err, &exit) {
				t.Fatalf("error=%v output=%s", err, out.String())
			}
			if exit.Outcome != tc.outcome || exit.Code != tc.code {
				t.Fatalf("exit=%s/%d want %s/%d output=%s error=%v", exit.Outcome, exit.Code, tc.outcome, tc.code, out.String(), err)
			}
			if engine.Calls != 2 {
				t.Fatalf("engine calls=%d want 2 (the engine work completed before Complete was refused)", engine.Calls)
			}
			var recovery *dispatch.AdhocRecovery
			if tc.format == "json" {
				if !json.Valid(out.Bytes()) {
					t.Fatalf("expected one JSON object: %s", out.String())
				}
				var v struct {
					dispatch.AdhocDiagnostic
					Outcome          string                      `json:"outcome"`
					ExitCode         int                         `json:"exit_code"`
					ProviderTerminal string                      `json:"provider_terminal"`
					ReportKind       executor.TerminalReportKind `json:"report_kind"`
					Recovery         *dispatch.AdhocRecovery     `json:"recovery"`
				}
				if err := json.Unmarshal(out.Bytes(), &v); err != nil {
					t.Fatalf("invalid JSON: %v: %s", err, out.String())
				}
				if v.Outcome != tc.outcome || v.ExitCode != tc.code || v.ProviderTerminal != "unconfirmed" || v.ReportKind != executor.TerminalReportComplete {
					t.Fatalf("wrong JSON outcome: %s", out.String())
				}
				if tc.mode == "refused" && v.ErrorKind != "adhoc_dispatch_run_failed" {
					t.Fatalf("wrong JSON error kind: %s", out.String())
				}
				if tc.mode == "refused" && !strings.Contains(v.Message, reason) {
					t.Fatalf("JSON lost provider reason %q: %s", reason, out.String())
				}
				recovery = v.Recovery
			} else {
				shown := out.String()
				if strings.Count(shown, "outcome=refused exit_code=2") != 1 || !strings.Contains(shown, `error_kind="adhoc_dispatch_run_failed"`) ||
					!strings.Contains(shown, reason) || !strings.Contains(shown, "binding_id=") || !strings.Contains(shown, "retained_workspaces=") {
					t.Fatalf("wrong text refusal:\n%s", shown)
				}
				recovery = textRecovery(t, shown)
			}
			if recovery == nil || recovery.BindingID == "" || recovery.BindingCommand == "" || len(recovery.Workspaces) == 0 ||
				!strings.Contains(recovery.BindingCommand, "recover-binding") ||
				!strings.Contains(recovery.NextStep, "weft workspace recovery-list") {
				t.Fatalf("lost retained binding/workspace recovery: %+v output=%s", recovery, out.String())
			}
			if info, err := os.Stat(recovery.Workspaces[0]); err != nil || !info.IsDir() {
				t.Fatalf("retained workspace missing: %v", err)
			}
			db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var phase string
			if err := db.QueryRow(`SELECT phase FROM adhoc_task_bindings WHERE binding_id=?`, recovery.BindingID).Scan(&phase); err != nil {
				t.Fatal(err)
			}
			if phase == "closed" {
				t.Fatalf("retained binding reported closed: %s", recovery.BindingID)
			}
		})
	}
}

func textRecovery(t *testing.T, shown string) *dispatch.AdhocRecovery {
	t.Helper()
	quoted := func(field string) string {
		match := regexp.MustCompile(`(?:^| )` + regexp.QuoteMeta(field) + `=("(?:\\.|[^"])*")`).FindStringSubmatch(shown)
		if len(match) != 2 {
			t.Fatalf("text output missing %s: %s", field, shown)
		}
		value, err := strconv.Unquote(match[1])
		if err != nil {
			t.Fatalf("%s is not a quoted value: %v", field, err)
		}
		return value
	}
	var workspaces []string
	if err := json.Unmarshal([]byte(quoted("retained_workspaces")), &workspaces); err != nil {
		t.Fatalf("retained_workspaces is not a JSON array: %v", err)
	}
	return &dispatch.AdhocRecovery{
		BindingID:      quoted("binding_id"),
		BindingCommand: quoted("binding_recovery_command"),
		Workspaces:     workspaces,
		NextStep:       quoted("next_step"),
	}
}
