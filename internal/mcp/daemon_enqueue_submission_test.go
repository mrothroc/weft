package mcp_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func TestEnqueueSubmissionErrorRetainsRetryIdentity(t *testing.T) {
	for _, disposition := range []dispatch.SubmissionDisposition{dispatch.SubmissionUnknown, dispatch.SubmissionRejected} {
		t.Run(string(disposition), func(t *testing.T) {
			registry := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
			queue := &enqueueTestEnqueuer{err: &dispatch.SubmissionError{Disposition: disposition, Cause: context.DeadlineExceeded}}
			sessions := &sessionFakeBeginner{}
			tool := newAdhocDaemonTool(registry, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(), Enqueuer: queue, WorkSessionBeginner: sessions})
			args := map[string]any{"action": "enqueue", "task_id": "task", "workflow": "simple-pipeline", "prompt": "payload", "executor": "test"}
			result := callDaemonTool(t, tool, args)
			if !result.IsError {
				t.Fatal("submission error rendered as success")
			}
			var out map[string]any
			if err := json.Unmarshal([]byte(daemonResultText(t, result)), &out); err != nil {
				t.Fatalf("submission error lost structured result: %v: %s", err, daemonResultText(t, result))
			}
			for _, field := range []string{"admission_key", "run_id", "session_id", "submission_outcome", "submission_error"} {
				if value, ok := out[field].(string); !ok || value == "" {
					t.Fatalf("missing %s in %v", field, out)
				}
			}
			if out["submission_outcome"] != string(disposition) {
				t.Fatalf("classification=%v", out)
			}
			if disposition == dispatch.SubmissionRejected {
				if sessions.endCalls.Load() != 1 || out["status"] != "enqueue_rejected" {
					t.Fatalf("rejection=%v ends=%d", out, sessions.endCalls.Load())
				}
				return
			}
			if out["status"] != "submission_unknown" || !strings.Contains(out["hint"].(string), "same admission_key") || sessions.endCalls.Load() != 0 {
				t.Fatalf("unknown=%v ends=%d", out, sessions.endCalls.Load())
			}
			first := queue.lastReq
			args["admission_key"] = out["admission_key"]
			queue.err = nil
			result = callDaemonTool(t, tool, args)
			var replay map[string]any
			if err := json.Unmarshal([]byte(daemonResultText(t, result)), &replay); err != nil {
				t.Fatal(err)
			}
			// Exact reconciliation state machine: before-effect uncertainty resends only the frozen candidate under the current fence.
			if result.IsError || replay["submission_outcome"] != "accepted" || replay["run_id"] != out["run_id"] || replay["admission_key"] != out["admission_key"] || replay["session_id"] != out["session_id"] || !reflect.DeepEqual(first, queue.lastReq) || queue.enqueues != 2 || sessions.beginCalls.Load() != 1 || sessions.endCalls.Load() != 0 {
				t.Fatalf("retry=%s begin=%d end=%d", daemonResultText(t, result), sessions.beginCalls.Load(), sessions.endCalls.Load())
			}
		})
	}
}
