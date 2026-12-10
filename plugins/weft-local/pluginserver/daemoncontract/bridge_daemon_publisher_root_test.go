package daemoncontract_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/taskevents"
)

// TestDaemonWorker_PublisherUsesRegisteredProjectRoot is the regression test
// for the bind-time root defect: bindOwnerLocked rebinds the leaser against the
// registered project_root but builds the event publisher from b.root, which is
// only ever assigned at construction from the plugin's own root.
//
// The fixture makes the two roots observably DIFFERENT (a plugin booted on one
// temp dir, a worker registering against another), then asserts the publisher
// reaches the REGISTERED root's subscribers. Task events are advertised through
// per-root discovery files under os.TempDir() and dialed by root-derived key, so
// a real SocketSubscriber on the registered root is the observation — no
// production seam is added for the test.
func TestDaemonWorker_PublisherUsesRegisteredProjectRoot(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	// rootB is the registered project root; h.root is the plugin's own boot
	// root. They MUST differ or the assertion is vacuous.
	rootB := t.TempDir()
	if rootB == h.Root {
		t.Fatal("fixture error: registered root and plugin root are the same directory")
	}
	const workerB = "worker-b"

	// Subscribe on rootB BEFORE anything publishes, so the discovery file is in
	// place when the escalation publishes.
	subscriber, err := taskevents.NewSocketSubscriber(rootB)
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("listener creation blocked in sandbox: %v", err)
		}
		t.Fatalf("NewSocketSubscriber(%q): %v", rootB, err)
	}
	t.Cleanup(func() { _ = subscriber.Close() })

	// A repo-B-scoped task, leased and claimed by the repo-B worker.
	otherRepoTask := seedTaskWithProjectRoot(h, rootB)
	if err := os.MkdirAll(filepath.Join(rootB, ".weft"), 0o755); err != nil {
		t.Fatalf("create rootB/.weft: %v", err)
	}

	// The boot root's subscriber is created and subscribed HERE, before the
	// escalation publishes. A subscriber that joins after a publish never
	// receives it, so creating it later would make assertion 1b vacuous.
	bootSub, err := taskevents.NewSocketSubscriber(h.Root)
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("listener creation blocked in sandbox: %v", err)
		}
		t.Fatalf("NewSocketSubscriber(%q): %v", h.Root, err)
	}
	t.Cleanup(func() { _ = bootSub.Close() })

	h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{
		WorkerID:    workerB,
		Engines:     []string{"claude", "codex", "engine"},
		MaxParallel: 1,
		Version:     "1.0",
		Labels:      map[string]string{coreworker.ProjectRootLabel: rootB},
	}})

	leaseResp := h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})
	var lease hostPluginWorkerLease
	if err := json.Unmarshal(servertest.MustResultBytes(t, leaseResp), &lease); err != nil {
		t.Fatalf("decode lease: %v", err)
	}
	if lease.TaskID != otherRepoTask {
		t.Fatalf("leased task = %q, want the repo-B task %q", lease.TaskID, otherRepoTask)
	}
	servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))

	subscriber.Subscribe(lease.TaskID)
	bootSub.Subscribe(lease.TaskID)

	// worker_escalate publishes task.escalated via the reporter's publisher
	// (LocalTaskSource.Escalate -> publish). The publish happens AFTER the
	// escalation row write and claim release.
	escResp := h.Call("worker_escalate", hostEscalateParams{
		LeaseToken: lease.LeaseToken,
		Event: executor.EscalationEvent{
			TaskID:   lease.TaskID,
			Reason:   executor.EscalationReasonHumanReviewRequest,
			Question: "which way?",
			Options:  []string{"a", "b"},
		},
	})

	// ASSERTION 1 (the finding): the event must arrive on the REGISTERED root's
	// subscriber. Pre-fix the publisher is keyed to h.root, so rootB sees
	// nothing. Non-fatal (t.Errorf): assertion 2 below must still execute, so
	// the escalation-store half of the fix stays independently observable —
	// and independently mutation-provable.
	select {
	case evt := <-subscriber.Events():
		if evt.TaskID != lease.TaskID {
			t.Errorf("event TaskID = %q, want %q", evt.TaskID, lease.TaskID)
		}
		if evt.Type != taskevents.TaskEventEscalated {
			t.Errorf("event Type = %q, want %q", evt.Type, taskevents.TaskEventEscalated)
		}
	case <-time.After(3 * time.Second):
		t.Errorf("no %s event on the registered project root %q: the event publisher is still keyed to the plugin's boot root %q",
			taskevents.TaskEventEscalated, rootB, h.Root)
	}

	// ASSERTION 1b: the SAME event must NOT have been published for the boot
	// root's subscribers — the complement of assertion 1, so a publisher that
	// broadcasts to both roots cannot pass. The subscriber above was created
	// BEFORE the publish, so pre-fix this assertion genuinely fires.
	select {
	case evt := <-bootSub.Events():
		t.Errorf("boot-root subscriber received %s for %q: the publisher is still publishing on the plugin boot root",
			evt.Type, evt.TaskID)
	case <-time.After(300 * time.Millisecond):
	}

	// ASSERTION 2 (related work, coordinator-ruled in scope): the escalation
	// store must open under the REGISTERED root, not the boot root.
	if escResp.Error != nil {
		t.Fatalf("worker_escalate failed, so the escalation-store root cannot be asserted: %+v", escResp.Error)
	}
	registeredDB := filepath.Join(rootB, ".weft", "daemon.db")
	if _, statErr := os.Stat(registeredDB); statErr != nil {
		t.Fatalf("escalation store missing under the registered root: stat %s: %v", registeredDB, statErr)
	}
	bootDB := filepath.Join(h.Root, ".weft", "daemon.db")
	if _, statErr := os.Stat(bootDB); statErr == nil {
		t.Fatalf("escalation store was created under the plugin boot root %s instead of the registered root %s",
			bootDB, registeredDB)
	}

	// The escalation row itself must be readable from the registered root's DB.
	store, err := daemonesc.NewStore(registeredDB)
	if err != nil {
		t.Fatalf("open escalation store at the registered root: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	count, err := store.CountPendingEscalations(context.Background())
	if err != nil {
		t.Fatalf("count pending escalations at the registered root: %v", err)
	}
	if count == 0 {
		t.Fatalf("no pending escalation recorded in %s: the escalation row landed elsewhere", registeredDB)
	}
}
