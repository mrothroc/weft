package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"

	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/plugin"
)

func insertDaemonCallerNextOwner(pm *plugin.PluginManager) *fakeDaemonTransport {
	next := &fakeDaemonTransport{responses: map[string]json.RawMessage{}}
	pm.InsertTestPlugin("next-owner", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "next-owner", Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:worker-fleet", Trust: "cloud"}}}})}}, Transport: next, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	return next
}

// Establish the capture through the actual backend negotiation/grant path;
// binding-refresh tests must not lend authority to an unleased token.
func leaseDaemonCallerScheduler(t *testing.T, scheduler *pluginSchedulerBackend, wire *fakeDaemonTransport) daemon.WorkLease {
	t.Helper()
	a := daemonproto.SchedulerAcquisition{AcquisitionID: "attempt", TaskID: "task", RepoRoot: "/project", ProviderNamespace: "provider", Lease: daemonproto.SchedulerLeaseRef{Token: "lease", Generation: "1"}}
	for method, result := range map[string]any{
		daemonproto.MethodSchedulerLifecycleContract: daemonproto.SchedulerLifecycleContractResult{Version: 1, Contract: daemonproto.SchedulerLifecycleContract, ProviderNamespace: a.ProviderNamespace, LeaseIdentity: "token-generation-v1", Receipts: "atomic-effect-v1", Progress: "acquisition-bound-v1", Retention: "authority-lifetime"},
		daemonproto.MethodSchedulerLease:             daemonproto.SchedulerWorkLease{Version: 1, Acquisition: a, LeaseToken: a.Lease.Token, Item: daemonproto.WorkItem{Key: a.TaskID, Payload: json.RawMessage(`{}`)}, ExpiresAt: time.Now().UTC().Add(time.Minute), Attempt: 1},
		daemonproto.MethodSchedulerAck:               daemonproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: a, Operation: daemonproto.MethodSchedulerAck, Result: "acknowledged"},
	} {
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		wire.responses[method] = raw
	}
	lease, err := scheduler.Lease(t.Context(), daemon.FrontierWindow{})
	if err != nil {
		t.Fatal("fixture scheduler grant", err)
	}
	return lease
}

func TestSchedulerBindingLatchPrecedesLocalValidation(t *testing.T) {
	root := characterizationCLIIsolation(t)
	pm, _, old := characterizationCLIPlugin(t, root, "cloud")
	router := workerDaemonRouter(pm)
	scheduler := newPluginSchedulerBackend(router)
	lease := leaseDaemonCallerScheduler(t, scheduler, old)
	life := newPluginLifecycleBackend(router)
	ctx := t.Context()
	captured := queuecontract.WithAcquisition(ctx, lease)
	next := insertDaemonCallerNextOwner(pm)
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	latch := router.ValidateBindings("precedence test")
	if !plugin.IsDaemonRestartRequired(latch) {
		t.Fatalf("fixture must latch the actual owner change: %v", latch)
	}
	before := len(old.captured)
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"ack_missing_capture", func() error { return scheduler.Ack(ctx, "never-leased") }},
		{"ack_mismatched_capture", func() error { return scheduler.Ack(captured, "wrong-token") }},
		{"fail_missing_capture", func() error { return scheduler.Fail(ctx, "never-leased", "failed") }},
		{"nack_missing_capture", func() error { return scheduler.Nack(ctx, "never-leased", "retry") }},
		{"extend_missing_capture", func() error { _, err := scheduler.Extend(ctx, "never-leased", time.Second); return err }},
		{"lease_loss_invalid_capture", func() error { return scheduler.NotifyAcquisitionLoss(ctx, daemon.WorkLease{}) }},
		{"workflow_missing_capture", func() error { return life.EnterWorkflowState(ctx, "task", "", "working") }},
		{"progress_missing_capture", func() error { return life.LogProgress(ctx, "task", 1, "working") }},
		{"complete_missing_capture", func() error { return life.CompleteTask(ctx, "task", "done") }},
		{"fail_task_missing_capture", func() error { return life.FailTask(ctx, "task", "failed") }},
		{"escalate_missing_capture", func() error { return life.EscalateTask(ctx, "task", executor.EscalationEvent{}) }},
		{"gate_missing_capture", func() error {
			return scheduler.RecordGateEvaluation(ctx, executor.GateEvaluationRecord{TaskID: "task"})
		}},
		{"release_mismatched_capture", func() error { return life.Release(captured, "other-task") }},
		{"session_begin_mismatched_capture", func() error {
			_, err := daemonLifecycleBeginWorkSession(router)(captured, "other-task", "engine", "/project")
			return err
		}},
		{"command_invalid_digest", func() error {
			return life.applySchedulerCommand(ctx, daemonproto.SchedulerAcquisition{}, daemonproto.SchedulerLifecycleCommand{}, nil)
		}},
		{"route_invalid_params", func() error { return scheduler.route(ctx, daemonproto.MethodSchedulerAck, struct{}{}, nil) }},
		{"route_unencodable_params", func() error { return scheduler.route(ctx, daemonproto.MethodSchedulerAck, make(chan int), nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if !plugin.IsDaemonRestartRequired(err) || !errors.Is(err, latch) {
				t.Fatalf("owner-change latch must precede local capture/encoding validation: got %v; want %v", err, latch)
			}
		})
	}
	t.Run("session_end_reports_latch", func(t *testing.T) {
		var output bytes.Buffer
		prior := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
		t.Cleanup(func() { slog.SetDefault(prior) })
		daemonLifecycleEndWorkSession(router)(captured, "session", "completed")
		if !strings.Contains(output.String(), latch.Error()) {
			t.Fatalf("void session-end callback must report owner-change latch: %s", output.String())
		}
	})
	if len(old.captured) != before || len(next.captured) != 0 {
		t.Fatal("latched caller contacted a stale or replacement provider")
	}
}

func TestSchedulerMissingCaptureStillRefusesWithoutBindingChange(t *testing.T) {
	root := characterizationCLIIsolation(t)
	pm, _, wire := characterizationCLIPlugin(t, root, "cloud")
	router := workerDaemonRouter(pm)
	for _, call := range []func() error{
		func() error { return newPluginSchedulerBackend(router).Ack(context.Background(), "never-leased") },
		func() error {
			return newPluginLifecycleBackend(router).CompleteTask(context.Background(), "task", "done")
		},
	} {
		err := call()
		var pe *plugin.ProtocolError
		if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleRequired || plugin.IsDaemonRestartRequired(err) {
			t.Fatalf("missing capture must retain its typed fail-closed refusal without a latch: %v", err)
		}
	}
	if len(wire.captured) != 0 {
		t.Fatal("missing capture reached provider")
	}
}
