package sharedtasks_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

// TestLocalProcess_Resolve_ErrorPropagation pins the contract of
// localProcess.resolve: "no process configured" is a legitimate default (a
// caller that never wired a resolver keeps the legacy fallback), while a
// project-lookup failure or an unknown process_name is an error that must reach
// the caller rather than silently selecting the default. Inability to evaluate
// is not a pass.
//
// The 4 cases are the exact AC2 matrix. The "no resolver wired" row asserts the
// legitimate default rather than an error: propagating it would break the
// production TaskService wiring (see the report accompanying this change).
func TestLocalProcess_Resolve_ErrorPropagation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// The resolver carries the same process name completionTargetSuccessYAML
	// declares, so a project that selects it resolves to its "working"->"shipped"
	// success terminal.
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"completion-target-test": []byte(completionTargetSuccessYAML),
	})
	resolver, err := process.NewProcessResolver(ctx, dir, provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}

	configuredProject, err := store.CreateProject(ctx, model.CreateProject{
		Name:        "configured",
		ProcessName: "completion-target-test",
	})
	if err != nil {
		t.Fatalf("CreateProject configured: %v", err)
	}
	unknownProject, err := store.CreateProject(ctx, model.CreateProject{
		Name:        "unknown process",
		ProcessName: "no-such-process",
	})
	if err != nil {
		t.Fatalf("CreateProject unknown: %v", err)
	}

	wired := sharedtasks.LocalDeps{ProjectStore: store, ProcessResolver: resolver}

	tests := []struct {
		name       string
		deps       sharedtasks.LocalDeps
		projectID  string
		wantErrSub string
		wantTarget shared.Status
	}{
		{
			name:       "unknown process name is an error",
			deps:       wired,
			projectID:  unknownProject.ID,
			wantErrSub: "no-such-process",
		},
		{
			name:       "project lookup failure is an error",
			deps:       wired,
			projectID:  "missing-project",
			wantErrSub: "missing-project",
		},
		{
			name:       "no resolver wired keeps the legitimate default",
			deps:       sharedtasks.LocalDeps{},
			projectID:  "missing-project",
			wantTarget: shared.StatusCompleted,
		},
		{
			name:       "configured process is unchanged",
			deps:       wired,
			projectID:  configuredProject.ID,
			wantTarget: shared.Status("shipped"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := sharedtasks.New(tc.deps)
			target, err := h.Process.CompletionTarget(ctx, &shared.Task{
				ID:        "t1",
				ProjectID: tc.projectID,
				Status:    shared.Status("working"),
			})
			if tc.wantErrSub != "" {
				if err == nil {
					t.Fatalf("CompletionTarget = %q, want an error naming %q", target, tc.wantErrSub)
				}
				if !strings.Contains(err.Error(), tc.wantErrSub) {
					t.Errorf("CompletionTarget error = %v, want it to name %q", err, tc.wantErrSub)
				}
				// A lookup failure is not a process-shape refusal, and it must
				// leave the target empty rather than defaulting to completed.
				if errors.Is(err, shared.ErrInvalid) {
					t.Errorf("CompletionTarget error = %v, want the resolution cause, not shared.ErrInvalid", err)
				}
				if target != "" {
					t.Errorf("CompletionTarget target = %q, want empty on a resolution failure", target)
				}
				return
			}
			if err != nil {
				t.Fatalf("CompletionTarget: %v", err)
			}
			if target != tc.wantTarget {
				t.Errorf("CompletionTarget = %q, want %q", target, tc.wantTarget)
			}
		})
	}
}
