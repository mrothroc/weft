package mcp

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/storepaths"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
)

func TestDispatchServiceCarriesPinnedAdmissionScopeAndLatch(t *testing.T) {
	root := t.TempDir()
	var latch error
	tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: root, AdmissionScope: "pinned-owner", Enqueuer: new(captureEnqueuer), ValidateBindings: func(string) error { return latch }, ProcessResolver: fixtureresolver.New(t)})
	input := dispatch.EnqueueInput{TaskID: "task", Prompt: "opaque payload", Executor: "test-exec", AdmissionKey: "producer-operation", Workflow: "simple-pipeline"}
	p, err := tool.dispatchService().PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	db, err := sql.Open("sqlite", filepath.Join(root, storepaths.DirName, storepaths.DaemonDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var scope string
	if err := db.QueryRow(`SELECT authority_scope FROM dispatch_admissions`).Scan(&scope); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(scope, "pinned-owner") {
		t.Fatalf("composition dropped pinned owner: %s", scope)
	}
	latch = errors.New("binding changed: restart required")
	if _, err := tool.dispatchService().PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{}); !errors.Is(err, latch) {
		t.Fatalf("composition masked admission latch: %v", err)
	}
}

func TestDispatchAdmissionKeySurfaceReturnsPublicIdentity(t *testing.T) {
	queue := new(captureEnqueuer)
	tool := newDispatchTestTool(t, queue)
	output, err := tool.DispatchTask(t.Context(), DispatchParams{AdmissionKey: "producer-key", TaskID: "task", Workflow: "simple-pipeline"})
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err = json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	if result["admission_key"] != "producer-key" || result["run_id"] != queue.got.Run.RunID || result["dispatched_at"] == nil {
		t.Fatalf("public identity not returned: %s", output)
	}
	if strings.Contains(output, "lease_token") || strings.Contains(output, "lease_generation") || strings.Contains(output, "run_binding") {
		t.Fatalf("public outcome exposes grant references: %s", output)
	}
}
