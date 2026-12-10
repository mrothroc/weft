package weftlocal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestImportFailureError_INTERNAL_PreservesProcessedCountAndCause is the
// regression guard for the import-failure reporting contract: a failed import
// must surface the processed count AND the underlying error message, not
// collapse to a generic "internal error" that hides where the import failed.
func TestImportFailureError_INTERNAL_PreservesProcessedCountAndCause(t *testing.T) {
	// A plain error (not a typed model sentinel) is exactly what mapError
	// collapses to the INTERNAL fall-through — the case the prior code hid.
	cause := errors.New("disk exploded mid-write")

	err := importFailureError(7, "task", cause)

	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != interchangeInternalCode {
		t.Fatalf("Code = %q, want %q", pe.Code, interchangeInternalCode)
	}
	// Processed count and rollback must be visible in the human-readable message.
	if !strings.Contains(pe.Message, "processed 7 records before failure (rolled back)") {
		t.Fatalf("message does not surface processed count: %q", pe.Message)
	}
	// Underlying cause must be visible (not swallowed by "internal error").
	if !strings.Contains(pe.Message, "disk exploded mid-write") {
		t.Fatalf("message does not surface underlying cause: %q", pe.Message)
	}
	// Processed count and rollback must also be machine-readable in Details.
	if got, ok := pe.Details["imported"]; !ok || got != 7 {
		t.Fatalf("Details[imported] = %v (ok=%v), want 7", got, ok)
	}
	if got, ok := pe.Details["rolled_back"]; !ok || got != true {
		t.Fatalf("Details[rolled_back] = %v (ok=%v), want true", got, ok)
	}
}

// TestImportFailureError_TypedSentinel_KeepsClassification verifies that a
// typed cause keeps its protocol classification (here INVALID_PARAMS) while
// still gaining the partial-count decoration. The fix must not flatten every
// failure to INTERNAL.
func TestImportFailureError_TypedSentinel_KeepsClassification(t *testing.T) {
	cause := fmt.Errorf("bad reference: %w", model.ErrInvalid)

	err := importFailureError(3, "knowledge", cause)

	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "INVALID_PARAMS" {
		t.Fatalf("Code = %q, want INVALID_PARAMS", pe.Code)
	}
	if !strings.Contains(pe.Message, "processed 3 records before failure (rolled back)") {
		t.Fatalf("message does not surface processed count: %q", pe.Message)
	}
	// The typed message body must survive too.
	if !strings.Contains(pe.Message, "bad reference") {
		t.Fatalf("message does not surface typed cause: %q", pe.Message)
	}
	if got, ok := pe.Details["imported"]; !ok || got != 3 {
		t.Fatalf("Details[imported] = %v (ok=%v), want 3", got, ok)
	}
	if got, ok := pe.Details["rolled_back"]; !ok || got != true {
		t.Fatalf("Details[rolled_back] = %v (ok=%v), want true", got, ok)
	}
}

// TestImportInterchange_ProcessedCountVisibleOnMidImportFailure exercises the
// full wire path: an envelope whose project imports cleanly but whose knowledge
// edge fails (knowledge->knowledge invariant) must report the processed count
// through HandleRequest. The rows are rolled back.
func TestImportInterchange_ProcessedCountVisibleOnMidImportFailure(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	env := syncinterchange.NewEnvelope()
	env.Projects = append(env.Projects, syncinterchange.Project{
		SourceID: "proj-1",
		Name:     "Importable Project",
	})
	// A knowledge edge whose endpoints reference another knowledge edge is
	// rejected by the hardened import. It fails AFTER the project is imported,
	// giving a deterministic partial count of 1.
	env.Knowledge = append(env.Knowledge, syncinterchange.KnowledgeRelationship{
		SourceID:     "kn-1",
		FromSourceID: "kn-x",
		FromType:     syncinterchange.EntityKnowledge,
		ToSourceID:   "kn-y",
		ToType:       syncinterchange.EntityKnowledge,
		RelationType: "related",
	})

	err := p.importEnvelopeForTest(ctx, t, env)
	if err == nil {
		t.Fatal("expected import failure, got nil")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *ProtocolError, got %T: %v", err, err)
	}
	if !strings.Contains(pe.Message, "processed 1 records before failure (rolled back)") {
		t.Fatalf("processed count not visible in message: %q", pe.Message)
	}
	if got, ok := pe.Details["imported"]; !ok || got != 1 {
		t.Fatalf("Details[imported] = %v (ok=%v), want 1", got, ok)
	}
	if got, ok := pe.Details["rolled_back"]; !ok || got != true {
		t.Fatalf("Details[rolled_back] = %v (ok=%v), want true", got, ok)
	}
}

// TestImportInterchange_RejectsKnowledgeToKnowledgeEdge is the regression guard
// for the knowledge-import ordering invariant: the single-pass knowledge import
// is robust to non-topological / self-referential knowledge edges because such
// edges are rejected outright with a clear, documented invariant error rather
// than silently failing on a dangling reference.
func TestImportInterchange_RejectsKnowledgeToKnowledgeEdge(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	cases := []struct {
		name string
		rel  syncinterchange.KnowledgeRelationship
	}{
		{
			name: "from_type knowledge (forward/non-topological reference)",
			rel: syncinterchange.KnowledgeRelationship{
				SourceID: "kn-1", FromSourceID: "kn-2", FromType: syncinterchange.EntityKnowledge,
				ToSourceID: "p-1", ToType: syncinterchange.EntityProject, RelationType: "related",
			},
		},
		{
			name: "to_type knowledge",
			rel: syncinterchange.KnowledgeRelationship{
				SourceID: "kn-1", FromSourceID: "p-1", FromType: syncinterchange.EntityProject,
				ToSourceID: "kn-2", ToType: syncinterchange.EntityKnowledge, RelationType: "related",
			},
		},
		{
			name: "self-referential knowledge edge",
			rel: syncinterchange.KnowledgeRelationship{
				SourceID: "kn-1", FromSourceID: "kn-1", FromType: syncinterchange.EntityKnowledge,
				ToSourceID: "kn-1", ToType: syncinterchange.EntityKnowledge, RelationType: "related",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := syncinterchange.NewEnvelope()
			env.Knowledge = append(env.Knowledge, tc.rel)

			_, _, entity, err := p.importInterchangeEnvelope(ctx, p.store, p.services, nil, env)
			if err == nil {
				t.Fatal("expected rejection of knowledge->knowledge edge, got nil")
			}
			if entity != "knowledge" {
				t.Fatalf("entity = %q, want knowledge", entity)
			}
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("expected errors.Is(err, model.ErrInvalid), got %v", err)
			}
			if !strings.Contains(err.Error(), "knowledge edge") {
				t.Fatalf("error does not name the invariant: %v", err)
			}
		})
	}
}

// importEnvelopeForTest marshals an envelope to the wire format and drives it
// through the public import handler, returning the raw protocol error so tests
// can assert on the wire-boundary classification + details.
func (p *Plugin) importEnvelopeForTest(ctx context.Context, t *testing.T, env syncinterchange.Envelope) error {
	t.Helper()
	data, err := syncinterchange.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	path := filepath.Join(t.TempDir(), "in.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write envelope: %v", err)
	}
	_, err = p.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   path,
	}))
	return err
}
