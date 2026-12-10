package sqlite

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

// TestCheckpointResume_EscalationCarriesEngineModel is the end-to-end proof for
// the checkpoint engine carriage: a checkpoint is persisted through the REAL
// SQLite store, a core WorkerLoop enumerates it on startup and cannot resume it
// (its workspace is gone), and the escalation the resume path reports names the
// engine and model the checkpoint was written with.
//
// What it covers: the store round-trip (Save -> ListCheckpoints), the worker's
// resume decision for an unrecoverable checkpoint, and the escalation metadata
// the worker emits from what the store gave back.
// What it does not cover: the plugin's stdio bridge (core reaches the
// checkpoint store by interface, not over the wire, so there is no bridge to
// exercise), and the redispatch that consumes the escalation metadata.
func TestCheckpointResume_EscalationCarriesEngineModel(t *testing.T) {
	store := newTestStore(t)
	leaser := NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "resume-engine-worker", "/root", []string{"codex", "engine"})
	if err := leaser.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task-resume-engine", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cpStore := NewLeaseCheckpointStore(leaser)
	ctx := context.Background()

	now := time.Now().Truncate(time.Second)
	// A workspace path that does not exist: resume cannot evaluate gates and
	// escalates without any engine or gate-runner involvement.
	if err := cpStore.SaveCheckpoint(ctx, executor.GateCheckpoint{
		TaskID:          "task-resume-engine",
		LeaseToken:      grant.LeaseToken,
		LeaseGeneration: grant.LeaseGeneration,
		ExecutionID:     "resume-engine-execution",
		WorkspacePath:   filepath.Join(t.TempDir(), "absent-workspace"),
		StageOutput:     []byte(`{}`),
		GateNames:       []string{"verification"},
		CreatedAt:       now,
		ExpiresAt:       now.Add(time.Hour),
		RequiredEngine:  "codex",
		Model:           "gpt-5",
	}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	reporter := &recordingResumeReporter{}
	loop := worker.NewWorkerLoop(
		resumeLeaseAdapter{leaser},
		reporter,
		resumeLeaseLifecycle{}, // Explicit finite authority before resume effects
		nil,                    // engineFactory
		nil,                    // provisioner
		nil,                    // gateRunner: WORKSPACE_MISSING escalates before any gate runs
		worker.WorkerIdentity{WorkerID: "resume-engine-worker", Engines: []string{"codex"}},
		1,
		0,
		0,
	)
	loop.SetCheckpointStore(cpStore)

	// Run the resume pass, then cancel the poll loop it would otherwise enter.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(runCtx) }()
	deadline := time.After(10 * time.Second)
	for reporter.escalationCount() == 0 {
		select {
		case err := <-done:
			t.Fatalf("worker exited before escalating: %v (escalations=%d)", err, reporter.escalationCount())
		case <-deadline:
			t.Fatal("worker never escalated the unusable checkpoint")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-deadline:
		t.Fatal("worker did not stop after checkpoint escalation")
	}

	esc := reporter.escalationAt(0)
	if esc.Reason != "WORKSPACE_MISSING" {
		t.Fatalf("escalation reason = %q, want WORKSPACE_MISSING", esc.Reason)
	}
	if got := esc.Metadata["engine"]; got != "codex" {
		t.Fatalf("escalation metadata engine = %q, want %q (the store dropped the persisted engine)", got, "codex")
	}
	if got := esc.Metadata["model"]; got != "gpt-5" {
		t.Fatalf("escalation metadata model = %q, want %q (the store dropped the persisted model)", got, "gpt-5")
	}
}

// recordingResumeReporter satisfies executor.TaskSource and records escalations.
// The other reports are inert: this proof is about escalation metadata.
type recordingResumeReporter struct {
	mu          sync.Mutex
	escalations []executor.EscalationEvent
}

// escalationCount reports how many escalations have been recorded. It is
// mutex-guarded because Escalate runs on the worker goroutine.
func (r *recordingResumeReporter) escalationCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.escalations)
}

// escalationAt returns the i-th recorded escalation. It is mutex-guarded for
// the same reason as escalationCount.
func (r *recordingResumeReporter) escalationAt(i int) executor.EscalationEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.escalations[i]
}

func (r *recordingResumeReporter) AckTask(context.Context, string) error { return nil }
func (r *recordingResumeReporter) Progress(context.Context, string, int, string) error {
	return nil
}
func (r *recordingResumeReporter) Complete(context.Context, string, executor.RunResult) error {
	return nil
}
func (r *recordingResumeReporter) Fail(context.Context, string, string) error { return nil }
func (r *recordingResumeReporter) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.escalations = append(r.escalations, event)
	return nil
}

// Resume metadata characterization now supplies a real owned grant and renewal.
type resumeLeaseAdapter struct{ *SQLiteTaskLeaser }

func (resumeLeaseAdapter) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}

type resumeLeaseLifecycle struct{}

func (resumeLeaseLifecycle) Register(context.Context, worker.WorkerIdentity) (worker.RegisterResponse, error) {
	return worker.RegisterResponse{Accepted: true, HeartbeatInterval: 30 * time.Second}, nil
}
func (resumeLeaseLifecycle) Heartbeat(context.Context) (worker.HeartbeatResponse, error) {
	return worker.HeartbeatResponse{OK: true}, nil
}
func (resumeLeaseLifecycle) Close() error { return nil }
