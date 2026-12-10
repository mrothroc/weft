package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"path/filepath"
	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/taskevents"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// All collaborators share a journal of attempted effects. Recording before an
// error matters: a later restore must not hide an earlier forbidden reopen.
type dispatchEffectJournal struct {
	guardedExternalFixture
	atomicEscalations *receiptprovider.Escalations
	t                 *testing.T
	effects           []string
	fail              map[string]error
	root              string
	wantQueue         string
	now               time.Time
	pulse             hostproto.WorkerLivenessResult
	task              mcp.DispatchTask
	processName       string
	escalations       []*escalation.Escalation
	quest             *executor.Quest
	beginParams       []mcp.WorkSessionBegin
	nilSession        bool
	sessionCount      int
	endIDs            []string
	request           mcp.EnqueueRequest
	claimant          string
	resolvedID        string
	resolvedBy        string
	startRequest      mcp.WorkflowStartStateRequest
	startAnswer       mcp.WorkflowStartStateAnswer
	cancelOnSubmit    context.CancelFunc
	cleanupValues     bool
}

type dispatchEffectContextKey struct{}

func newDispatchEffectJournal(t *testing.T) *dispatchEffectJournal {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	runtimeenv.SetRuntimeRoot(t)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	h := &dispatchEffectJournal{
		t: t, fail: map[string]error{}, root: t.TempDir(), wantQueue: "remote", now: now,
		task:        mcp.DispatchTask{ID: "ordered-task", Title: "dispatch journal", Status: "paused-status", ProjectID: "container", ReleaseID: "scope"},
		processName: "simple-pipeline",
		quest:       &executor.Quest{Task: executor.TaskIdentity{ID: "ordered-task", Title: "dispatch journal"}},
		startAnswer: mcp.WorkflowStartStateAnswer{StartState: "pending", Source: "recorded_state", ProcessName: "simple-pipeline"},
	}
	h.pulse = hostproto.WorkerLivenessResult{Found: true, LastSeen: &now, WorkerID: "journal-worker"}
	h.escalations = []*escalation.Escalation{
		nil,
		{ID: "other-escalation", TaskID: "other-task", CreatedAt: now.Add(time.Hour)},
		{ID: "older-escalation", TaskID: h.task.ID, CreatedAt: now.Add(-time.Hour)},
		{ID: "latest-escalation", TaskID: h.task.ID, CreatedAt: now, ExecutorName: "test-exec", Metadata: map[string]string{"workflow_state": "pending", "model": "previous-model", "attempt_count": "2"}},
	}
	return h
}

func (h *dispatchEffectJournal) hit(effect string) error {
	h.effects = append(h.effects, effect)
	return h.fail[effect]
}

func (h *dispatchEffectJournal) deps() mcp.DaemonToolDeps {
	h.configureSessions(h)
	h.hooks.Apply = func(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams) error {
		switch p.Command.Kind {
		case "reopen":
			return h.ReopenForRedispatch(ctx, p.Binding.TaskID, *p.Command.Reason, *p.Command.Actor)
		case "restore":
			return h.RestoreEscalated(ctx, p.Binding.TaskID, *p.Command.Reason)
		case "abandon":
			return h.EndWorkSession(ctx, p.Binding.SessionID, mcp.WorkSessionStatusAbandoned)
		}
		return nil
	}
	h.t.Helper()
	provider := process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML})
	resolver, err := process.NewProcessResolver(context.Background(), h.root, provider)
	if err != nil {
		h.t.Fatal(err)
	}
	if h.atomicEscalations == nil {
		h.atomicEscalations = &receiptprovider.Escalations{Source: h, Path: filepath.Join(h.root, ".weft", "daemon.db")}
	}
	return mcp.DaemonToolDeps{
		DispatchDeps: &mcp.DispatchDeps{Lifecycle: h, Hydrator: h, KnowledgeSearch: h.search},
		PrerequisitePolicy: func(_ context.Context, _ mcp.DispatchTask, _ bool) (mcp.PrerequisiteResult, error) {
			return mcp.PrerequisiteResult{MayBegin: true}, h.hit("prerequisite")
		},
		Enqueuer: h, LocalEnqueuer: h, TaskCreator: h, ModelValidator: h,
		ProcessResolver: resolver, WorkflowStartStateResolver: h, EscalationProvider: h.atomicEscalations,
		ConsumerLiveness: h, ProjectRoot: h.root, WorkspaceUploader: h,
		ConsumerLivenessPolicy: consumerliveness.Policy{Now: func() time.Time { return h.now }},
		WorkSessionBeginner:    h, EventSubscriber: h, MetricsQuerier: h,
		DispatchConfigSource: func() (mcp.DispatchConfigSnapshot, error) {
			return mcp.DispatchConfigSnapshot{AllowCrossDirectory: true, ExecutionTimeout: 90 * time.Second}, h.hit("config")
		},
	}
}

func (h *dispatchEffectJournal) call(ctx context.Context, deps mcp.DaemonToolDeps, args map[string]any) *gomcp.CallToolResult {
	h.t.Helper()
	registry := newTestRegistry(h.t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test"}})
	tool := newReceiptDaemonTool(registry, deps)
	return callDaemonToolWithCtx(h.t, tool, ctx, args)
}

func (h *dispatchEffectJournal) assertResult(result *gomcp.CallToolResult, wantError string, wantEffects ...string) {
	h.t.Helper()
	text := daemonResultText(h.t, result)
	if result.IsError != (wantError != "") || (wantError != "" && !strings.Contains(text, wantError)) {
		h.t.Fatalf("result error=%v text=%q; want error containing %q", result.IsError, text, wantError)
	}
	if !reflect.DeepEqual(h.effects, wantEffects) {
		h.t.Fatalf("attempted effect order = %v; want %v", h.effects, wantEffects)
	}
}

func (h *dispatchEffectJournal) Get(_ context.Context, _ string) (*mcp.DispatchTask, error) {
	return &h.task, h.hit("get")
}
func (h *dispatchEffectJournal) ProjectProcessNameForTask(_ context.Context, _ string) (string, error) {
	return h.processName, h.hit("project-workflow")
}
func (h *dispatchEffectJournal) EscalatedState() string { return "paused-status" }
func (h *dispatchEffectJournal) ReopenForRedispatch(_ context.Context, _, _ string, claimant string) error {
	h.claimant = claimant
	return h.hit("reopen")
}
func (h *dispatchEffectJournal) RestoreEscalated(ctx context.Context, _, _ string) error {
	err := h.hit("restore")
	h.assertCleanupContext(ctx)
	return err
}
func (h *dispatchEffectJournal) Hydrate(_ context.Context, _ map[string]any) (*executor.Quest, error) {
	return h.quest, h.hit("hydrate")
}
func (h *dispatchEffectJournal) search(_ context.Context, _, subject string, limit int) (*knowledge.SearchResult, error) {
	if subject != h.task.ProjectID || limit != 5 {
		h.t.Errorf("knowledge subject/limit = %q/%d; want %q/5", subject, limit, h.task.ProjectID)
	}
	return nil, h.hit("knowledge")
}
func (h *dispatchEffectJournal) BeginWorkSession(_ context.Context, p mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	h.beginParams = append(h.beginParams, p)
	if err := h.hit("begin"); err != nil {
		return nil, err
	}
	if h.nilSession {
		return nil, nil
	}
	h.sessionCount++
	return &mcp.WorkSessionRecord{ID: fmt.Sprintf("fresh-session-%d", h.sessionCount)}, nil
}
func (h *dispatchEffectJournal) EndWorkSession(ctx context.Context, id, status string) error {
	h.endIDs = append(h.endIDs, id)
	if status != mcp.WorkSessionStatusAbandoned {
		h.t.Errorf("session end status = %q; want abandoned", status)
	}
	err := h.hit("end")
	h.assertCleanupContext(ctx)
	return err
}
func (h *dispatchEffectJournal) assertCleanupContext(ctx context.Context) {
	h.t.Helper()
	if ctx.Err() != nil {
		h.t.Errorf("cleanup used cancelled request context: %v", ctx.Err())
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
		h.t.Errorf("cleanup must carry the existing positive five-second bound; deadline=%v present=%v", deadline, ok)
	}
	if h.cleanupValues && ctx.Value(dispatchEffectContextKey{}) != "request-value" {
		h.t.Error("detached cleanup dropped request context values")
	}
}
func (h *dispatchEffectJournal) SubmitTask(_ context.Context, req mcp.EnqueueRequest) error {
	h.request = req
	err := h.hit("submit")
	if h.cancelOnSubmit != nil {
		h.cancelOnSubmit()
		return context.Canceled
	}
	return err
}
func (h *dispatchEffectJournal) CreateTask(_ context.Context, projectID, title, description, priority string) (string, error) {
	if projectID != "container" || title != "prompt journal" || description != title || priority != "medium" {
		h.t.Errorf("unexpected prompt creation: %q/%q/%q/%q", projectID, title, description, priority)
	}
	return h.task.ID, h.hit("create")
}
func (h *dispatchEffectJournal) ListAvailableModels(_ context.Context) ([]string, error) {
	return []string{"vendor/model"}, h.hit("models")
}
func (h *dispatchEffectJournal) ResolveWorkflowStartState(_ context.Context, req mcp.WorkflowStartStateRequest) (mcp.WorkflowStartStateAnswer, error) {
	h.startRequest = req
	return h.startAnswer, h.hit("start-state")
}
func (h *dispatchEffectJournal) ListPendingEscalations(_ context.Context) ([]*escalation.Escalation, error) {
	return h.escalations, h.hit("escalations")
}
func (h *dispatchEffectJournal) ResolveEscalation(_ context.Context, id, _, by string) (*escalation.Escalation, error) {
	h.resolvedID, h.resolvedBy = id, by
	return h.escalations[len(h.escalations)-1], h.hit("resolve")
}
func (h *dispatchEffectJournal) LastConsumerPulse(_ context.Context, root string) (hostproto.WorkerLivenessResult, error) {
	if root != h.root {
		h.t.Errorf("liveness root = %q; want routing root %q", root, h.root)
	}
	return h.pulse, h.hit("pulse")
}
func (h *dispatchEffectJournal) ProviderName() string { return "journal-provider" }
func (h *dispatchEffectJournal) Upload(_ context.Context, taskID, root string) (*daemonproto.WorkspaceUploadResult, error) {
	if taskID != h.task.ID || root != h.root {
		h.t.Errorf("upload task/root = %q/%q; want %q/%q", taskID, root, h.task.ID, h.root)
	}
	return &daemonproto.WorkspaceUploadResult{ArtifactURI: "artifact://journal", SHA256: "journal-sha"}, h.hit("upload")
}
func (h *dispatchEffectJournal) Subscribe(taskID string) {
	if taskID != h.task.ID {
		h.t.Errorf("subscribed task = %q; want %q", taskID, h.task.ID)
	}
	_ = h.hit("subscribe")
}
func (h *dispatchEffectJournal) Events() <-chan taskevents.Event { return nil }
func (h *dispatchEffectJournal) GetOmegaMetrics(_ context.Context, _ time.Time) (json.RawMessage, error) {
	return json.RawMessage(`{}`), h.hit("recommendation")
}

func dispatchEffectArgs(action string) map[string]any {
	return map[string]any{"action": action, "task_id": "ordered-task", "model": "model", "executor": "test-exec"}
}
