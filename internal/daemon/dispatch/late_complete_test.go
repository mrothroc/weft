//go:build unix

package dispatch_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

func TestLateCompleteReportSettlesOnNextHostRead(t *testing.T)      { lateReport(t, "landed") }
func TestUnrecordedOperationRetainsBindingAndGuidance(t *testing.T) { lateReport(t, "missing") }
func TestLateReceiptMismatchOrFailureRetainsBinding(t *testing.T) {
	for _, mode := range []string{"different_id", "refused", "transient"} {
		t.Run(mode, func(t *testing.T) { lateReport(t, mode) })
	}
}

func TestLateCompleteLostReleaseReply(t *testing.T) { lateReport(t, "lost_release") }
func TestLateCompleteCleanupReceipt(t *testing.T)   { lateReport(t, "cached") }
func TestLateCompleteStoredRefusal(t *testing.T)    { lateReport(t, "stored_refusal") }

func TestLateCompleteIndependentFailure(t *testing.T) { lateReport(t, "veto") }

func lateReport(t *testing.T, mode string) {
	deps, _, policy := rangedFixture(t, fullRangeBaselineWorkflow, &fullRangeBaselineGates{})
	a := deps.Adhoc
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return lateEngine{}, nil }
	if mode == "veto" {
		a.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
			return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
				obs, e := next(ctx, in)
				return obs, errors.Join(e, errors.New("independent cleanup failure"))
			}
		}
	}
	base := a.TaskCall
	var original, release json.RawMessage
	var releaseProbes int
	var reading bool
	var probes, releases int
	a.AuthorityCall = func(_ *adhoclease.Store, c taskcoord.Call, _ string) taskcoord.Call { return c }
	a.TaskCall = func(ctx context.Context, m string, raw json.RawMessage) (json.RawMessage, error) {
		switch m {
		case daemonproto.MethodTaskAdhocApply:
			p, e := daemonproto.DecodeAdhocEffectParams(raw)
			if e != nil {
				return nil, e
			}
			if p.Operation.Kind == "complete" {
				if original != nil {
					return nil, errors.New("second Complete")
				}
				original = bytes.Clone(raw)
				if mode == "cached" {
					if _, err := base(ctx, m, raw); err != nil {
						t.Error(err)
					}
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
		case daemonproto.MethodTaskAdhocInspect:
			if len(release) != 0 && bytes.Equal(release, raw) {
				releaseProbes++
				return base(ctx, m, raw)
			}
			if !reading && mode != "cached" && mode != "stored_refusal" {
				return nil, context.DeadlineExceeded
			}
			if !bytes.Equal(original, raw) {
				return nil, errors.New("wrong reference")
			}
			if reading {
				probes++
			}
			switch mode {
			case "transient":
				return nil, context.DeadlineExceeded
			case "different_id", "refused", "stored_refusal":
				p, e := daemonproto.DecodeAdhocEffectParams(raw)
				if e != nil {
					return nil, e
				}
				receipt, e := daemonproto.NewAdhocEffectReceipt(p, "closing", "")
				if e != nil {
					return nil, e
				}
				if mode == "different_id" {
					receipt.OperationID = "other"
				} else {
					receipt.Phase = "refused"
					receipt.Refusal = "failed"
				}
				return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Historical: true, Receipt: receipt})
			}
		case daemonproto.MethodTaskAdhocCancel:
			if reading {
				t.Error("unexpected cancellation")
			}
			return nil, context.DeadlineExceeded
		case daemonproto.MethodTaskAdhocRelease:
			releases++
			if mode == "lost_release" {
				release = bytes.Clone(raw)
				if _, e := base(ctx, m, raw); e != nil {
					t.Error(e)
				}
				return nil, context.DeadlineExceeded
			}
		case daemonproto.MethodTaskAdhocContract:
			if releases > 0 && mode != "lost_release" || releaseProbes > 0 {
				return nil, errors.New("no second run")
			}
		}
		return base(ctx, m, raw)
	}
	s := dispatch.NewService(deps)
	ctx := t.Context()
	out, err := s.Dispatch(ctx, taskInput())
	if _, code := dispatch.ClassifyOutcome(out, err); code != 8 || original == nil {
		t.Fatalf("expected deadline, got %d %v", code, err)
	}
	before := retainedTaskBindings(t, deps, policy.root)
	if len(before) != 1 || len(before[0].Command) == 0 {
		t.Fatal(before)
	}
	layout, e := a.RuntimeInputs.Layout()
	if e != nil {
		t.Fatal(e)
	}
	key := func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }
	file := filepath.Join(layout.Root, "run-outcomes", key(policy.root), key(out.RunID)+".json")
	originalOutcome, e := os.ReadFile(file)
	if e != nil {
		t.Fatal(e)
	}
	pre, e := dispatch.ReadRunOutcome(layout, policy.root, policy.root, out.RunID, nil)
	if e != nil || pre == nil || pre.Code != 8 || pre.Recovery == nil || !strings.Contains(pre.Recovery.BindingCommand, before[0].Digest) {
		t.Fatalf("before read: %+v %v", pre, e)
	}
	if mode == "landed" || mode == "lost_release" || mode == "veto" {
		if _, err = base(ctx, daemonproto.MethodTaskAdhocApply, original); err != nil {
			t.Fatal(err)
		}
	}
	policy.current = "alpha"
	reading = true
	_, err = s.Dispatch(ctx, taskInput())
	wantProbes := 1
	if mode == "stored_refusal" || mode == "veto" {
		wantProbes = 0
	}
	if probes != wantProbes {
		t.Errorf("post-deadline exact inspect count %d, want %d (%v)", probes, wantProbes, err)
	}
	v, e := dispatch.ReadRunOutcome(layout, policy.root, policy.root, out.RunID, nil)
	if e != nil || v == nil {
		t.Fatal(e)
	}
	after := retainedTaskBindings(t, deps, policy.root)
	if mode == "lost_release" {
		if len(after) != 1 || len(after[0].Unresolved) != 1 || v.Code != 8 || v.Recovery == nil || !strings.Contains(v.Recovery.BindingCommand, after[0].Digest) {
			t.Fatalf("lost reply: %+v %+v", after, v)
		}
		_, err = s.Dispatch(ctx, taskInput())
		if releaseProbes != 1 || probes != 2 {
			t.Fatalf("complete probes %d release probes %d: %v", probes, releaseProbes, err)
		}
		after = retainedTaskBindings(t, deps, policy.root)
		v, e = dispatch.ReadRunOutcome(layout, policy.root, policy.root, out.RunID, nil)
		if e != nil || v == nil {
			t.Fatal(e)
		}
	}
	terminal, e := adhoclease.InspectTerminal(ctx, filepath.Join(policy.root, ".weft", "daemon.db"), out.RunID)
	if e != nil {
		t.Fatal(e)
	}
	if mode == "landed" || mode == "cached" || mode == "lost_release" {
		if terminal.Kind != "complete" || terminal.Attempt != before[0].Attempt {
			t.Fatalf("terminal %+v", terminal)
		}
		if len(after) != 0 {
			t.Fatal("binding retained", after)
		}
		if releases != 1 || v.Code != 0 || v.Provider != "confirmed" || v.Outcome != "completed" || v.Recovery != nil && v.Recovery.BindingCommand != "" {
			t.Fatalf("releases=%d terminal=%+v", releases, v)
		}
		if mode == "landed" {
			// Simulate publication loss after durable closure. A standalone reader
			// must finish the projection with no provider or operator available.
			if e = os.WriteFile(file, originalOutcome, 0600); e != nil {
				t.Fatal(e)
			}
			if e = dispatch.ReconcileLateComplete(ctx, a.RuntimeInputs, policy.root, policy.root, out.RunID); e != nil {
				t.Fatal(e)
			}
			repaired, e := dispatch.ReadRunOutcome(layout, policy.root, policy.root, out.RunID, nil)
			if e != nil || !reflect.DeepEqual(v, repaired) {
				t.Fatalf("durable repair %+v: %v", repaired, e)
			}
		}
	} else {
		current, e := os.ReadFile(file)
		if e != nil || !bytes.Equal(current, originalOutcome) {
			t.Fatalf("outcome changed without proof: %v", e)
		}
		var retained *adhoclease.TaskBindingRetainedError
		if terminal.Kind != "" || !errors.As(err, &retained) || !reflect.DeepEqual(retained.Command, before[0].Command) || !reflect.DeepEqual(after, before) || releases != 0 || v.Code != 8 {
			t.Fatalf("unexpected settlement %v %+v %+v", err, after, v)
		}
	}
}

type lateEngine struct{}

func (lateEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Stage: "work", Data: "fixture content"}, nil
}
