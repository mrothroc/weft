package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/dispatch"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/processfixture"
)

func TestDispatchEffectOrder_RedispatchLiveness(t *testing.T) {
	for _, name := range []string{"absent", "stale", "missing-time", "read-error", "missing-method", "no-client", "no-root", "restart-required"} {
		t.Run(name, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			deps := h.deps()
			want := "no worker daemon is draining"
			effects := []string{"config", "get", "escalations", "models", "project-workflow", "start-state"}
			switch name {
			case "absent":
				h.pulse.Found = false
				want = "journal-provider: no worker pulse recorded"
			case "stale":
				old := h.now.Add(-11 * time.Minute)
				h.pulse.LastSeen = &old
				want = "journal-provider: last pulse 11m0s ago"
			case "missing-time":
				h.pulse.LastSeen = nil
				want = "journal-provider: no worker pulse recorded"
			case "read-error":
				h.fail["pulse"] = errors.New("pulse failed")
				want = "journal-provider: liveness unavailable: pulse failed"
			case "missing-method":
				h.fail["pulse"] = &transport.ProtocolError{Code: "UNKNOWN_METHOD", Message: "worker_liveness missing"}
				want = "worker_liveness missing"
			case "no-client":
				deps.ConsumerLiveness = nil
				want = "none configured: no liveness client configured"
			case "no-root":
				deps.ProjectRoot = ""
				want = "no project root configured"
				effects = []string{"config", "get", "escalations"}
			case "restart-required":
				h.fail["pulse"] = &plugin.DaemonBindingsChangedError{Surface: "daemon", OldOwner: "before", NewOwner: "after"}
				want = h.fail["pulse"].Error()
			}
			if name != "no-client" && name != "no-root" {
				effects = append(effects, "pulse")
			}
			result := h.call(context.Background(), deps, dispatchEffectArgs("redispatch"))
			h.assertResult(result, want, effects...)
			if len(h.beginParams) != 0 || h.request.TaskID != "" || h.claimant != "" {
				t.Fatal("liveness refusal attempted durable session/reopen/submit writes")
			}
		})
	}
}

func TestDispatchEffectOrder_RedispatchFailures(t *testing.T) {
	read := []string{"config", "get", "escalations", "models", "project-workflow", "start-state", "pulse"}
	for _, tc := range []struct {
		name    string
		stage   string
		want    string
		effects []string
	}{
		{"model", "models", "failed to validate model", []string{"config", "get", "escalations", "models"}},
		{"task-read", "get", "loading task ordered-task", []string{"config", "get"}},
		{"escalation-read", "escalations", "loading escalation context", []string{"config", "get", "escalations"}},
		{"project-workflow", "project-workflow", "resolving workflow for task", []string{"config", "get", "escalations", "models", "project-workflow"}},
		{"start-state", "start-state", "workflow_start_state failed", read[:6]},
		// Token-safe errors and diagnostics: reservation refusal exposes fixed context without provider text.
		{"begin", "begin", "provider lifecycle capability unavailable", appendEffectTrace(read, "begin")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"hydration", "hydrate", "failed to hydrate task",
			appendEffectTrace(read, "begin", "hydrate", "end")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"reopen", "reopen", "submission_unknown", appendEffectTrace(read, "begin", "hydrate", "get", "knowledge", "reopen")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"submit", "submit", "redispatch_rejected", appendEffectTrace(read, "begin", "hydrate", "get", "knowledge", "reopen", "submit", "restore", "end")},
		// Host-owned post-acceptance resolution: a failed transaction cannot subscribe before commit.
		{"resolution", "resolve", "resolution unavailable", appendEffectTrace(read, "begin", "hydrate", "get", "knowledge", "reopen", "submit", "resolve")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"knowledge-advisory", "knowledge", "",
			appendEffectTrace(read, "begin", "hydrate", "get", "knowledge", "reopen", "submit", "resolve", "subscribe")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			h.fail[tc.stage] = errors.New(tc.stage + " failed")
			if tc.stage == "submit" {
				h.fail[tc.stage] = &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: h.fail[tc.stage]}
			}
			result := h.call(context.Background(), h.deps(), dispatchEffectArgs("redispatch"))
			h.assertResult(result, tc.want, tc.effects...)
			if tc.stage == "submit" {
				if !reflect.DeepEqual(h.endIDs, []string{"fresh-session-1"}) {
					t.Fatalf("session abandonment = %v; want exactly the new session", h.endIDs)
				}
			}
			if tc.stage == "resolve" {
				assertDispatchEffectPayload(t, h, daemonResultText(t, result), "occurrence_needs_operator_recovery")
			}
		})
	}
}

// Appending must copy the prefix: sharing its backing array could make expected
// traces overwrite each other and conceal an ordering regression.
func appendEffectTrace(prefix []string, tail ...string) []string {
	return append(append([]string(nil), prefix...), tail...)
}

func TestDispatchEffectOrder_RedispatchPreflightAndSerialization(t *testing.T) {
	for _, name := range []string{"not-escalated", "no-escalation", "no-workflow", "missing-executor", "serialization", "missing-hydrator", "process-agreement"} {
		t.Run(name, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			deps := h.deps()
			args := dispatchEffectArgs("redispatch")
			want := ""
			effects := []string{"config", "get", "escalations", "models", "project-workflow"}
			switch name {
			case "not-escalated":
				h.task.Status = "other-status"
				want, effects = "is not escalated", effects[:4]
			case "no-escalation":
				h.escalations = nil
				want, effects = "no pending escalation context", effects[:3]
			case "no-workflow":
				h.processName = ""
				want = "no configured workflow process"
			case "missing-executor":
				delete(args, "executor")
				h.escalations[len(h.escalations)-1].ExecutorName = ""
				want = "redispatch requires executor"
				effects = append(effects, "start-state", "pulse")
			case "serialization":
				h.quest.Context.Extra = map[string]any{"unserializable": make(chan int)}
				want = "failed to serialize task spec"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				effects = append(effects, "start-state", "pulse", "begin", "hydrate", "get", "knowledge", "end")
			case "missing-hydrator":
				deps.DispatchDeps.Hydrator = nil
				want, effects = "task lifecycle and hydrator are required", effects[:1]
			case "process-agreement":
				h.startAnswer.ProcessName = "other-process"
				want = "answered about process"
				effects = append(effects, "start-state")
			}
			h.assertResult(h.call(context.Background(), deps, args), want, effects...)
		})
	}
}

func TestDispatchEffectOrder_CancelledSubmitHoldsUnknownSession(t *testing.T) {
	for _, action := range []string{"enqueue", "redispatch"} {
		for _, cleanupFails := range []bool{false, true} {
			t.Run(action+map[bool]string{false: "/cleanup-success", true: "/cleanup-failure"}[cleanupFails], func(t *testing.T) {
				h := newDispatchEffectJournal(t)
				ctx, cancel := context.WithCancel(context.WithValue(context.Background(), dispatchEffectContextKey{}, "request-value"))
				defer cancel()
				h.cancelOnSubmit, h.cleanupValues = cancel, true
				if cleanupFails {
					h.fail["restore"], h.fail["end"] = errors.New("restore failed"), errors.New("end failed")
				}
				result := h.call(ctx, h.deps(), dispatchEffectArgs(action))
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace :=
					[]string{"config", "models", "get", "project-workflow", "prerequisite", "start-state", "begin", "hydrate", "get", "knowledge", "submit"}
				if action == "redispatch" {
					// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
					trace = []string{"config", "get", "escalations", "models", "project-workflow", "start-state", "pulse",
						"begin", "hydrate", "get", "knowledge", "reopen", "submit"}
				}
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				h.assertResult(result, "submission_unknown", trace...)
				if len(h.endIDs) != 0 {
					t.Fatalf("unknown submission abandoned sessions: %v", h.endIDs)
				}
				if strings.Contains(daemonResultText(t, result), "end failed") || strings.Contains(daemonResultText(t, result), "restore failed") {
					t.Fatal("cleanup failure masked primary submission error")
				}
			})
		}
	}
}

func TestDispatchEffectOrder_EnqueueFailures(t *testing.T) {
	pre := []string{"config", "models", "get", "project-workflow", "prerequisite"}
	for _, tc := range []struct {
		name    string
		stage   string
		want    string
		effects []string
	}{
		{"config", "config", "cannot evaluate daemon.yaml", []string{"config"}},
		{"prerequisite", "prerequisite", "prerequisite policy error", pre},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"hydration", "hydrate", "failed to hydrate task",
			appendEffectTrace(pre, "start-state", "begin", "hydrate", "end")},
		// Token-safe errors and diagnostics: reservation refusal exposes fixed context without provider text.
		{"begin", "begin", "provider lifecycle capability unavailable", appendEffectTrace(pre, "start-state", "begin")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"start-state", "start-state", "workflow_start_state failed",
			appendEffectTrace(pre, "start-state")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"upload", "upload", "workspace upload failed",
			appendEffectTrace(pre, "start-state", "begin", "hydrate", "get", "knowledge", "upload", "end")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"submit", "submit", "enqueue_rejected", appendEffectTrace(pre, "start-state", "begin", "hydrate", "get", "knowledge", "submit", "end")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"submit-unknown", "submit", "submission_unknown", appendEffectTrace(pre, "start-state", "begin", "hydrate", "get", "knowledge", "submit")},
		// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
		{"knowledge-advisory", "knowledge", "",
			appendEffectTrace(pre, "start-state", "begin", "hydrate", "get", "knowledge", "submit", "subscribe", "recommendation")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			h.fail[tc.stage] = errors.New(tc.stage + " failed")
			if tc.name == "submit" {
				h.fail[tc.stage] = &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: h.fail[tc.stage]}
			}
			args := dispatchEffectArgs("enqueue")
			if tc.stage == "config" {
				args["provider_options"] = "invalid json"
			}
			if tc.stage == "upload" {
				args["target"] = "cloud"
			}
			h.assertResult(h.call(context.Background(), h.deps(), args), tc.want, tc.effects...)
		})
	}
}

func TestDispatchEffectOrder_EnqueueWorkflowAndHydrationBoundaries(t *testing.T) {
	for _, name := range []string{"explicit-bad-workflow", "invalid-active-file", "project-lookup-refusal", "nil-quest", "serialization", "no-uploader", "oversize", "missing-policy", "missing-lifecycle", "blocked-prerequisite"} {
		t.Run(name, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			deps, args := h.deps(), dispatchEffectArgs("enqueue")
			want := ""
			trace := []string{"config", "models", "get", "project-workflow", "prerequisite"}
			switch name {
			case "explicit-bad-workflow":
				args["workflow"], args["target"] = "missing-workflow", "cloud"
				want = "failed to resolve workflow"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace = append(trace[:3], "prerequisite", "begin", "hydrate", "get", "knowledge", "end")
			case "invalid-active-file":
				writeDispatchEffectWorkflow(t, h.root, "process: [malformed]")
				want, trace = "dispatch_project_workflow_invalid", trace[:3]
			case "project-lookup-refusal":
				h.fail["project-workflow"] = errors.New("lookup failed")
				want, trace = "Could not read the task project's process_name.", trace[:4]
			case "nil-quest":
				h.quest = nil
				want = "hydrator returned no quest"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					append(trace, "start-state", "begin", "hydrate", "end")
			case "serialization":
				h.quest.Context.Extra = map[string]any{"unserializable": make(chan int)}
				want = "failed to serialize task spec"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					append(trace, "start-state", "begin", "hydrate", "get", "knowledge", "end")
			case "no-uploader":
				deps.WorkspaceUploader, args["target"] = nil, "cloud"
				want = "no workspace uploader configured"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					append(trace, "start-state", "begin", "hydrate", "get", "knowledge", "end")
			case "oversize":
				h.fail["upload"], args["target"] = mcp.ErrWorkspaceTooLarge, "cloud"
				want = "workspace too large (limit: 1 GB)"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					append(trace, "start-state", "begin", "hydrate", "get", "knowledge", "upload", "end")
			case "missing-policy", "missing-lifecycle":
				if name == "missing-policy" {
					deps.PrerequisitePolicy = nil
				} else {
					deps.DispatchDeps.Lifecycle = nil
				}
				want, trace = "prerequisite enforcement is expected", trace[:2]
			case "blocked-prerequisite":
				deps.PrerequisitePolicy = func(context.Context, mcp.DispatchTask, bool) (mcp.PrerequisiteResult, error) {
					return mcp.PrerequisiteResult{Reason: "policy refuses", RequiredPrimers: []mcp.PrimerRef{{Type: "opaque", State: "ready"}}}, h.hit("prerequisite")
				}
				want = "dispatch blocked: policy refuses"
			}
			result := h.call(context.Background(), deps, args)
			h.assertResult(result, want, trace...)
		})
	}
}

func writeDispatchEffectWorkflow(t *testing.T, root, contents string) {
	t.Helper()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchEffectOrder_EnqueueSuccessAndPromptPolicy(t *testing.T) {
	for _, name := range []string{"automatic", "local-default", "explicit-cloud", "force", "prompt", "prompt-hydration-fallback", "id-plus-prompt", "id-plus-prompt-policy-refusal"} {
		t.Run(name, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			deps, args := h.deps(), dispatchEffectArgs("enqueue")
			trace := []string{"config", "models", "get", "project-workflow", "prerequisite"}
			want := ""
			switch name {
			case "automatic", "local-default", "force":
				if name == "force" {
					args["force"] = true
				}
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					append(trace, "start-state", "begin", "hydrate", "get", "knowledge")
				if name == "local-default" {
					delete(args, "executor")
					deps.Enqueuer, h.wantQueue = nil, "local"
				}
			case "explicit-cloud":
				args["workflow"], args["target"] = "simple-pipeline", "cloud"
				h.wantQueue = "cloud"
				args["provider_options"] = map[string]any{"opaque-option": true}
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					append(trace[:3], "prerequisite", "start-state", "begin", "hydrate", "get", "knowledge", "upload")
			case "prompt", "prompt-hydration-fallback":
				delete(args, "task_id")
				args["prompt"], args["project_id"] = "prompt journal", "container"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					[]string{"config", "models", "create", "begin", "hydrate"}
				if name == "prompt-hydration-fallback" {
					h.fail["hydrate"] = errors.New("hydrate failed")
				}
			case "id-plus-prompt", "id-plus-prompt-policy-refusal":
				args["prompt"] = "prompt journal"
				// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
				trace =
					append(trace, "start-state", "begin", "hydrate")
				if name == "id-plus-prompt-policy-refusal" {
					h.fail["prerequisite"] = errors.New("policy refuses")
					want, trace = "policy refuses", trace[:5]
				}
			}
			args["root"] = "/executor-override"
			if want == "" {
				trace = append(trace, "submit", "subscribe", "recommendation")
			}
			result := h.call(context.Background(), deps, args)
			h.assertResult(result, want, trace...)
			if want == "" {
				assertDispatchEffectPayload(t, h, daemonResultText(t, result), "enqueued")
				wantWorkflow := name != "prompt" && name != "prompt-hydration-fallback"
				if (h.request.Workflow != nil) != wantWorkflow {
					t.Fatalf("workflow attached=%v; want %v for %s", h.request.Workflow != nil, wantWorkflow, name)
				}
			}
			if name == "explicit-cloud" && (h.request.Contract.WorkspaceURI != "artifact://journal" || h.request.Contract.WorkspaceSHA256 != "journal-sha" || h.request.Contract.ProviderOptions["opaque-option"] != "true") {
				t.Fatalf("cloud payload lost upload/provider fields: %+v", h.request)
			}
			if name == "prompt-hydration-fallback" {
				var quest executor.Quest
				if err := json.Unmarshal(h.request.TaskSpec, &quest); err != nil || quest.Task.Description != "prompt journal" {
					t.Fatalf("minimal prompt fallback = %+v, error=%v", quest, err)
				}
			}
		})
	}
}

func TestDispatchEffectOrder_RedispatchWorkspaceRoutes(t *testing.T) {
	for _, route := range []string{"local", "reused-tarball"} {
		t.Run(route, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			deps := h.deps()
			if route == "local" {
				deps.Enqueuer = nil
			} else {
				meta := h.escalations[len(h.escalations)-1].Metadata
				meta["workspace_uri"], meta["workspace_sha256"] = "artifact://previous", "previous-sha"
			}
			result := h.call(context.Background(), deps, dispatchEffectArgs("redispatch"))
			// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
			h.assertResult(result, "", "config", "get", "escalations", "models", "project-workflow", "start-state", "pulse",
				"begin", "hydrate", "get", "knowledge", "reopen", "submit", "resolve", "subscribe")
			if route == "local" {
				if h.request.Labels["project_root"] != h.root || h.request.Contract.WorkspaceMode != "worktree" || !strings.Contains(daemonResultText(t, result), `"queue":"local"`) {
					t.Fatalf("local redispatch routing changed: %+v result=%s", h.request, daemonResultText(t, result))
				}
				// Guarded enqueue acceptance: the reused tarball retains its exact frozen routing root.
			} else if h.request.Contract.WorkspaceURI != "artifact://previous" || h.request.Contract.WorkspaceSHA256 != "previous-sha" || h.request.Contract.WorkspaceMode != "tarball" || !reflect.DeepEqual(h.request.Labels, map[string]string{"dispatch_mode": "push", "project_root": h.root}) {
				t.Fatalf("redispatch must reuse prior tarball without upload: %+v", h.request)
			}
		})
	}
}

func TestDispatchEffectOrder_SessionOptionalityAndFreshRedispatch(t *testing.T) {
	for _, action := range []string{"enqueue", "redispatch"} {
		for _, noSession := range []string{"no-beginner", "nil-record"} {
			t.Run(action+"/"+noSession, func(t *testing.T) {
				h := newDispatchEffectJournal(t)
				deps := h.deps()
				if noSession == "no-beginner" {
					deps.WorkSessionBeginner = nil
				} else {
					h.nilSession = true
				}
				h.fail["submit"] = errors.New("submit failed")
				trace := []string{"config", "models", "get", "project-workflow", "prerequisite", "start-state", "begin"}
				if action == "redispatch" {
					trace = []string{"config", "get", "escalations", "models", "project-workflow", "start-state", "pulse", "begin"}
				}
				want := "provider lifecycle capability unavailable"
				if noSession == "no-beginner" {
					trace = append(trace, "hydrate", "get", "knowledge")
					if action == "redispatch" {
						trace = append(trace, "reopen")
					}
					trace = append(trace, "submit")
					want = "submission_unknown"
				}
				// Exclusive preliminary ownership (AC8): owned reserve is mandatory; a nil provider grant refuses before hydration or enqueue.
				h.assertResult(h.call(context.Background(), deps, dispatchEffectArgs(action)), want, trace...)
				// Exclusive preliminary ownership (AC8): absent legacy wiring cannot remove ownership, and a nil grant cannot create work.
				if noSession == "no-beginner" && (h.request.TaskID == "" || len(h.beginParams) != 1) || noSession == "nil-record" && h.enqueues != 0 {
					t.Fatalf("reservation boundary: calls=%d begins=%d", h.enqueues, len(h.beginParams))
				}
				if len(h.endIDs) != 0 {
					t.Fatal("no attached session must mean no session end")
				}
			})
		}
	}
	t.Run("fresh-redispatch", func(t *testing.T) {
		h := newDispatchEffectJournal(t)
		deps := h.deps()
		for i := 0; i < 2; i++ {
			h.effects = nil
			if i > 0 {
				h.provider.TerminalizeTransferred(h.task.ID)
			}
			h.escalations[len(h.escalations)-1].ID = fmt.Sprintf("latest-escalation-%d", i)
			result := h.call(context.Background(), deps, dispatchEffectArgs("redispatch"))
			// Exclusive preliminary ownership (AC8): reserve before hydration; guarded effects and cleanup retain exact cardinality.
			h.assertResult(result, "", "config", "get", "escalations", "models", "project-workflow", "start-state", "pulse",
				"begin", "hydrate", "get", "knowledge", "reopen", "submit", "resolve", "subscribe")
			assertDispatchEffectPayload(t, h, daemonResultText(t, result), "redispatched")
		}
		if h.sessionCount != 2 || len(h.endIDs) != 0 {
			t.Fatalf("redispatch attempts must begin distinct active sessions: count=%d ended=%v", h.sessionCount, h.endIDs)
		}
	})
}

func assertDispatchEffectPayload(t *testing.T, h *dispatchEffectJournal, text, status string) {
	t.Helper()
	var result struct {
		TaskID       string `json:"task_id"`
		Status       string `json:"status"`
		SessionID    string `json:"session_id"`
		Executor     string `json:"executor"`
		Queue        string `json:"queue"`
		EscalationID string `json:"escalation_id"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	wantSession := "fresh-session-1"
	if h.sessionCount == 2 {
		wantSession = "fresh-session-2"
	}
	if result.TaskID != h.task.ID || result.Status != status || result.SessionID != wantSession || result.Executor != "test-exec" {
		t.Fatalf("public dispatch result = %+v; want task=%s status=%s session=%s executor=test-exec", result, h.task.ID, status, wantSession)
	}
	if h.request.TaskID != h.task.ID || h.request.RequiredEngine != "test-exec" || h.request.Contract.Model != "vendor/model" || h.request.Contract.ExecutionTimeout != "1m30s" || h.request.Contract.RevisionBudget != 10 {
		t.Fatalf("submitted request changed: %+v", h.request)
	}
	if wf := h.request.Workflow; wf != nil && (wf.ProcessName != "simple-pipeline" || wf.ProcessYAML != string(processfixture.SimplePipelineProcessYAML) || wf.StartState != "pending" || wf.TargetState != "done") {
		t.Fatalf("workflow names/cursors/raw YAML changed: %+v", wf)
	}
	if h.request.Contract.WorkspaceMode == "tarball" {
		if result.Queue != h.wantQueue || h.request.Labels["dispatch_mode"] != "push" {
			t.Fatalf("cloud routing changed: result=%+v labels=%v", result, h.request.Labels)
		}
	} else if result.Queue != h.wantQueue || h.request.Labels["project_root"] != h.root {
		t.Fatalf("polling routing changed: result=%+v labels=%v", result, h.request.Labels)
	}
	var quest executor.Quest
	if err := json.Unmarshal(h.request.TaskSpec, &quest); err != nil {
		t.Fatal(err)
	}
	if quest.Context.Extra[mcp.WorkSessionExtraKey] != wantSession {
		t.Fatalf("serialized quest lost new session: %+v", quest.Context.Extra)
	}
	begin := h.beginParams[len(h.beginParams)-1]
	if begin.TaskID != h.task.ID || begin.RepoRoot != h.root {
		t.Fatalf("session routing changed: %+v", begin)
	}
	if begin.ExecutionSource == mcp.WorkSessionSourceRedispatch {
		if h.claimant != daemonproto.RedispatchClaimant || h.resolvedID != h.escalations[len(h.escalations)-1].ID || h.resolvedBy != "daemon:redispatch" || result.EscalationID != h.resolvedID {
			t.Fatalf("redispatch claimant/escalation attribution changed: %q/%q/%q result=%+v", h.claimant, h.resolvedID, h.resolvedBy, result)
		}
		if begin.Metadata["escalation_id"] != h.resolvedID || begin.ReleaseID != "scope" || begin.ExecutionSource != mcp.WorkSessionSourceRedispatch || begin.AgentID != mcp.WorkSessionAgentRedispatch {
			t.Fatalf("redispatch session lineage changed: %+v", begin)
		}
		if h.request.Workflow == nil || h.request.Workflow.StartState != "pending" || h.startRequest.RecordedState == nil || *h.startRequest.RecordedState != "pending" {
			t.Fatal("redispatch lost recorded cursor or plugin start-state answer")
		}
	} else if quest.Context.Extra["root"] != "/executor-override" || begin.ExecutionSource != mcp.WorkSessionSourceEnqueue || begin.AgentID != mcp.WorkSessionAgentEnqueue {
		t.Fatalf("enqueue working root/session identity changed: extra=%v begin=%+v", quest.Context.Extra, begin)
	}
}
