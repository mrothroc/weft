//go:build darwin || linux

package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type fixGate struct{}

func (fixGate) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	r := &gate.RunResult{Accepted: true}
	for _, n := range names {
		r.Merge(gate.GateResult{GateName: n, Passed: true})
	}
	return r, nil
}

type singleProcessProbe struct{}

func (singleProcessProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, nil
}
func (singleProcessProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	s, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return nil, errors.New("missing leader")
	}
	err := syscall.Kill(s.Leader.PID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil, nil
	}
	return []execproc.ProcessIdentity{s.Leader}, err
}

func TestAdhocFixRoundCarriesApprovedDesign(t *testing.T) {
	const body = `process: {name: coordination-fixture}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - name: needs_design
   executor_action: design
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: design.store_review}
 - {name: in_progress, executor_action: implement}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: needs_design, to: [claimed]}
 - {from: todo, to: [claimed, needs_design]}
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed]}
 - {from: completed, to: [todo]}
universal_transitions: [escalated]
preconditions:
 - transition: {from: claimed, to: in_progress}
   check: approved_design_if_required
`
	testAdhocTaskBackedDispatchWithRelease(t, adhocDispatchControl{process: body, fix: func(f *coordFixture, deps dispatch.Deps, in dispatch.DispatchInput, eng *adhocPolicyEngine) {
		ctx := execproc.WithProcessIdentityProbe(t.Context(), singleProcessProbe{})
		svc := service.NewTaskService(service.DepsFromFullStore(f.store))
		change := func(s model.TaskStatus) {
			if _, err := svc.TransitionTask(ctx, f.task, service.TaskTransitionCommand{Status: s, Force: true}); err != nil {
				t.Fatal(err)
			}
		}
		change(model.TaskStatusNeedsDesign)
		seedBridgeDesignApproval(t, f.store, svc, f.task, "previous-author", model.DesignApprovalAttestation)
		change(model.TaskStatusTodo)
		proof := readApprovedProof(t, f)
		deps.Adhoc.FixRounds = true
		deps.Adhoc.ClaimReporting = true
		deps.Adhoc.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
		deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture", Model: "local"}}
		caps := deps.Adhoc.Capabilities.(runcomposition.Capabilities)
		caps.Gates = fixGate{}
		caps.ArtifactContract = func(context.Context) error { return nil }
		deps.Adhoc.Capabilities = caps
		var prompt string
		eng.afterDrain = func(_ context.Context, l executor.TaskLease) error { prompt = string(l.TaskSpec); return nil }
		run := dispatch.NewService(deps)
		first, err := run.Dispatch(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		in.FixBase = first.Result.RefName
		in.FixFeedback = "correct the fixture"
		// A stale read must not commit a reopen, claim or guard. The subsequent
		// dispatch proves that the refusal left the original delivery usable.
		originalCall := deps.Adhoc.TaskCall
		deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			reply, err := originalCall(ctx, method, raw)
			if err != nil || method != daemonproto.MethodTaskAdhocFixPosition {
				return reply, err
			}
			var pos daemonproto.FixPosition
			if err := json.Unmarshal(reply, &pos); err != nil {
				return nil, err
			}
			pos.Updated = pos.Updated.Add(-time.Second)
			return json.Marshal(pos)
		}
		_, err = dispatch.NewService(deps).Dispatch(ctx, in)
		var reason interface{ ReasonCode() string }
		if !errors.As(err, &reason) || reason.ReasonCode() != "FIX_POSITION_CHANGED" {
			t.Fatalf("stale reserve: %v", err)
		}
		deps.Adhoc.TaskCall = originalCall
		second, err := run.Dispatch(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if second.Result.BaseCommit != first.Result.HeadCommit || !strings.Contains(prompt, in.FixFeedback) || !strings.Contains(prompt, proof.revision) {
			t.Fatal("wrong fix delivery or prompt", prompt)
		}
		db, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		var raw []byte
		if err = db.QueryRow("SELECT state_json FROM run_states WHERE run_id=?", second.RunID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var record executor.RunState
		if json.Unmarshal(raw, &record) != nil || len(record.StageVisits) != 1 || record.StageVisits[0].Stage != "in_progress" || record.StageVisits[0].Status != "complete" {
			t.Fatal(string(raw))
		}
		input := record.StageVisits[0].Input
		if input == nil || input.StoredRef == "" || input.Receipt == "" || input.Revision != proof.revision || proof != readApprovedProof(t, f) {
			t.Fatal(string(raw))
		}
		rows, err := svc.ListTaskStatusHistory(ctx, storage.StatusLogFilter{TaskID: f.task})
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, r := range rows {
			if r.FromStatus == "completed" && r.ToStatus == "todo" && r.ChangedBy != "" && strings.Contains(r.Reason, first.RunID) {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("reopen history %+v", rows)
		}
	}}, true, false)
}
