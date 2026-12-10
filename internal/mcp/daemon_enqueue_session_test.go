package mcp_test

// Tests for the work-session attach + dispatch-blocking behavior
// added to handleEnqueue. The infrastructure
// shared with daemon_enqueue_test.go (enqueueTestEnqueuer, mockHydrator,
// newTestRegistry, setAdhocDefaults, callDaemonTool, daemonResultText) is
// reused; new fakes live below.

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// sessionFakeBeginner records BeginWorkSession + EndWorkSession calls.
// Returned IDs are sequential ("sess-1", "sess-2", ...) so tests can
// assert exact session-id propagation into the quest spec and the
// enqueue result.
type sessionFakeBeginner struct {
	beginCalls atomic.Int32
	endCalls   atomic.Int32
	lastBegin  atomic.Pointer[mcp.WorkSessionBegin]
	lastEnd    atomic.Value
	lastEndID  atomic.Value
	beginErr   error
	endErr     error
	counter    atomic.Int64
}

func (f *sessionFakeBeginner) BeginWorkSession(_ context.Context, p mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	f.beginCalls.Add(1)
	pCopy := p
	f.lastBegin.Store(&pCopy)
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	id := "sess-" + itoa(f.counter.Add(1))
	return &mcp.WorkSessionRecord{ID: id}, nil
}

func (f *sessionFakeBeginner) EndWorkSession(_ context.Context, id string, status string) error {
	f.endCalls.Add(1)
	f.lastEnd.Store(status)
	f.lastEndID.Store(id)
	if f.endErr != nil {
		return f.endErr
	}
	return nil
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestEnqueueAdhoc_AttachesSession_WhenBeginnerWired(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	beginner := &sessionFakeBeginner{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		LocalEnqueuer:       eq,
		WorkSessionBeginner: beginner,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"prompt":     "do the thing",
		"project_id": "test-project",
	})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	if beginner.beginCalls.Load() != 1 {
		t.Fatalf("BeginCalls = %d, want 1", beginner.beginCalls.Load())
	}
	beg := beginner.lastBegin.Load()
	if beg == nil {
		t.Fatal("BeginWorkSession was not invoked")
	}
	if beg.AgentID != mcp.WorkSessionAgentEnqueue {
		t.Errorf("AgentID = %q, want %q", beg.AgentID, mcp.WorkSessionAgentEnqueue)
	}
	if beg.ExecutionSource != mcp.WorkSessionSourceEnqueue {
		t.Errorf("ExecutionSource = %q, want %q", beg.ExecutionSource, mcp.WorkSessionSourceEnqueue)
	}

	// Result should surface the session id.
	var parsed struct {
		TaskID    string `json:"task_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if parsed.SessionID != "sess-1" {
		t.Errorf("result.SessionID = %q, want %q", parsed.SessionID, "sess-1")
	}

	// Quest spec submitted to the enqueuer should carry the session id in
	// Context.Extra so workers can quote it in evidence.
	var quest map[string]any
	if err := json.Unmarshal(eq.lastReq.TaskSpec, &quest); err != nil {
		t.Fatalf("parse quest spec: %v", err)
	}
	rawCtx, ok := quest["context"].(map[string]any)
	if !ok {
		t.Fatalf("quest.context missing: %v", quest)
	}
	extra, ok := rawCtx["extra"].(map[string]any)
	if !ok {
		t.Fatalf("quest.context.extra missing: %v", rawCtx)
	}
	if extra[mcp.WorkSessionExtraKey] != "sess-1" {
		t.Errorf("extra[%s] = %v, want %q", mcp.WorkSessionExtraKey, extra[mcp.WorkSessionExtraKey], "sess-1")
	}

	// Successful enqueue must NOT abandon the session.
	if beginner.endCalls.Load() != 0 {
		t.Errorf("EndCalls = %d, want 0 (session stays active on success)", beginner.endCalls.Load())
	}
}

func TestEnqueueAdhoc_NoBeginner_BackCompat(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:      eq,
		LocalEnqueuer: eq,
	})
	// Beginner intentionally NOT wired — backward-compatible behavior must work.

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"executor":   "test",
		"prompt":     "do the thing",
		"project_id": "test-project",
	})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}

	var parsed struct {
		TaskID    string `json:"task_id"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse result: %v", err)
	}
	// Exclusive preliminary ownership (AC8): receipt support supplies an owned session without a legacy beginner.
	if parsed.SessionID == "" {
		t.Errorf("receipt provider must supply SessionID without a legacy beginner, got %q", parsed.SessionID)
	}

	// Provider reservation ownership replaces the optional legacy beginner.
	var quest executor.Quest
	if err := json.Unmarshal(eq.lastReq.TaskSpec, &quest); err != nil {
		t.Fatalf("parse quest spec: %v", err)
	}
	// Exclusive preliminary ownership (AC8): the serialized marker must name the exact provider-owned session.
	if quest.Context.Extra[mcp.WorkSessionExtraKey] != parsed.SessionID {
		t.Errorf("owned session marker=%v want %s", quest.Context.Extra, parsed.SessionID)
	}
}

func TestEnqueueAdhoc_BeginnerError_FailsEnqueue(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	eq := &enqueueTestEnqueuer{}
	beginner := &sessionFakeBeginner{beginErr: errors.New("storage offline")}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:            eq,
		LocalEnqueuer:       eq,
		WorkSessionBeginner: beginner,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"executor":   "test",
		"prompt":     "do the thing",
		"project_id": "test-project",
	})
	if !result.IsError {
		t.Fatal("expected error when Begin fails")
	}
	// Token-safe errors and diagnostics: public reservation refusal excludes arbitrary provider cause text.
	if strings.Contains(daemonResultText(t, result), "storage offline") || !strings.Contains(daemonResultText(t, result), "provider lifecycle capability unavailable") {
		t.Errorf("error must retain safe reservation context without provider text, got %q", daemonResultText(t, result))
	}
	// SubmitTask must NOT have been called.
	if eq.lastReq.TaskID != "" {
		t.Errorf("SubmitTask should not be called when Begin fails, got TaskID=%q", eq.lastReq.TaskID)
	}
}

func TestEnqueueAdhoc_SubmitRejection_AbandonsSession(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	submitErr := &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: errors.New("invalid admission")}
	eq := &enqueueTestEnqueuer{err: submitErr}
	beginner := &sessionFakeBeginner{}
	root := t.TempDir()
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: root,
		Enqueuer:            eq,
		LocalEnqueuer:       eq,
		WorkSessionBeginner: beginner,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":     "enqueue",
		"executor":   "test",
		"prompt":     "do the thing",
		"project_id": "test-project",
	})
	if !result.IsError {
		t.Fatal("expected error from SubmitTask")
	}
	if beginner.endCalls.Load() != 1 {
		t.Fatalf("EndCalls = %d, want 1 (session must be abandoned on submit failure)", beginner.endCalls.Load())
	}
	if last, _ := beginner.lastEnd.Load().(string); last != mcp.WorkSessionStatusAbandoned {
		t.Errorf("abandoned status missing, got %+v", last)
	}

	var out struct {
		AdmissionKey string `json:"admission_key"`
		RunID        string `json:"run_id"`
		SessionID    string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &out); err != nil {
		t.Fatal(err)
	}
	view, err := admissionstore.New(filepath.Join(root, ".weft", "daemon.db")).InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: out.AdmissionKey, RunID: out.RunID}, "test")
	// Exact reconciliation state machine: definite rejection closes through provider receipt authority, not a tokenless End callback.
	if err != nil || view.Submission.Effects["abandon"].State != "ack" || view.Submission.Effects["abandon"].Origin != "provider_receipt_v1" {
		t.Fatalf("guarded abandonment acknowledgment missing: %v", err)
	}
	closures := 0
	for _, evidence := range view.ProviderEvidence {
		if evidence.Kind == "abandon" {
			var receipt daemonproto.DispatchLifecycleReceipt
			if err := json.Unmarshal(evidence.Evidence, &receipt); err != nil {
				t.Fatal(err)
			}
			// Exclusive preliminary ownership (AC8): the immutable closure names only this run's reserved session.
			if receipt.SessionClosure == nil || receipt.SessionClosure.SessionID != out.SessionID || receipt.SessionClosure.RunID != out.RunID || receipt.SessionClosure.PreparationID != receipt.Binding.PreparationID {
				t.Fatal("conditional closure lost its exact owner")
			}
			closures++
		}
	}
	// Exact reconciliation state machine: retain exactly one closure receipt for the one abandonment effect.
	if closures != 1 {
		t.Fatalf("closure receipts=%d", closures)
	}
}
