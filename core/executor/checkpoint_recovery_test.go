package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
)

// inspectCheckpoints is the operator recipe from checkpoint_recovery.md, with
// only the same-package qualifier removed. It exercises both SDK read methods.
func inspectCheckpoints(ctx context.Context, store CheckpointStore, out io.Writer) error {
	rows, err := store.ListCheckpoints(ctx)
	if err != nil {
		return fmt.Errorf("list recovery checkpoints: %w", err)
	}
	encoder := json.NewEncoder(out)
	for _, row := range rows {
		cp, err := store.LoadCheckpoint(ctx, row.TaskID)
		if err != nil {
			return fmt.Errorf("load checkpoint %q: %w", row.TaskID, err)
		}
		if cp == nil {
			return fmt.Errorf("load checkpoint %q returned no record", row.TaskID)
		}
		if !time.Now().Before(cp.ExpiresAt) {
			continue // outside the retained recovery window
		}
		// Explicit selection prevents accidental disclosure of the lease token.
		view := struct {
			TaskID        string            `json:"task_id"`
			WorkspacePath string            `json:"workspace_path"`
			WorkspaceURI  string            `json:"workspace_uri,omitempty"`
			PassedGates   []gate.GateResult `json:"passed_gates"`
			StageOutput   json.RawMessage   `json:"stage_output"`
			ExpiresAt     time.Time         `json:"expires_at"`
		}{cp.TaskID, cp.WorkspacePath, cp.WorkspaceURI, cp.PassedGates, cp.StageOutput, cp.ExpiresAt}
		if err := encoder.Encode(view); err != nil {
			return fmt.Errorf("write recovery evidence: %w", err)
		}
	}
	return nil
}

type recipeReadStore struct {
	CheckpointStore
	listErr, loadErr error
	lists, loads     int
	nilRecord        bool
}

func (s *recipeReadStore) ListCheckpoints(ctx context.Context) ([]GateCheckpoint, error) {
	s.lists++
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.CheckpointStore.ListCheckpoints(ctx)
}
func (s *recipeReadStore) LoadCheckpoint(ctx context.Context, id string) (*GateCheckpoint, error) {
	s.loads++
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	if s.nilRecord {
		return nil, nil
	}
	return s.CheckpointStore.LoadCheckpoint(ctx, id)
}

func TestOperatorRecipeReadsRetainedEvidence(t *testing.T) {
	ctx := context.Background()
	store := newMockCheckpointStore()
	lease := newTestLease()
	lease.LeaseToken = "private-lease-token"
	reportCause := errors.New("Complete not confirmed")
	rt := NewRunnerRuntime(lease, &reportTestProvisioner{root: t.TempDir()}, &stubEngine{output: gate.StageOutput{Data: "retained-evidence"}}, &stubGateRunner{}, &optionRecordingTaskSource{stubTaskSource: stubTaskSource{completeErr: reportCause}})
	rt.SetCheckpointStore(store)
	assertReportOutcome(t, rt.Run(ctx), "complete", reportCause)
	for _, mode := range []string{"read", "list_failed", "load_failed", "nil_record", "expired"} {
		t.Run(mode, func(t *testing.T) {
			readErr := errors.New("reader unavailable")
			reader := &recipeReadStore{CheckpointStore: store}
			var out bytes.Buffer
			switch mode {
			case "list_failed":
				reader.listErr = readErr
			case "load_failed":
				reader.loadErr = readErr
			case "nil_record":
				reader.nilRecord = true
			case "expired":
				cp, err := store.LoadCheckpoint(ctx, lease.TaskID)
				if err != nil {
					t.Fatal(err)
				}
				cp.ExpiresAt = time.Now().Add(-time.Second)
			}
			err := inspectCheckpoints(ctx, reader, &out)
			if reader.lists != 1 {
				t.Error("recipe did not enumerate")
			}
			if mode == "list_failed" || mode == "load_failed" {
				if !errors.Is(err, readErr) {
					t.Errorf("reader failure presented as successful inspection: %v", err)
				}
				return
			}
			if mode == "nil_record" {
				if err == nil {
					t.Error("nil record presented as successful inspection")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if reader.loads != 1 {
				t.Error("recipe did not load enumerated record")
			}
			if mode == "expired" {
				if out.Len() != 0 {
					t.Error("recipe exposed expired recovery as available")
				}
				return
			}
			if !strings.Contains(out.String(), "retained-evidence") || !strings.Contains(out.String(), lease.TaskID) {
				t.Errorf("recipe lost retained evidence: %s", out.String())
			}
			if strings.Contains(out.String(), lease.LeaseToken) {
				t.Error("recipe exposed the lease token")
			}
		})
	}
}
