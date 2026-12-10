package weftlocal_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// The historical scope refusal now admits scope and validates the pair before evaluation.
func TestCodeReviewCharacterization_ReleaseScopeAccepted(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(t.TempDir(), "sdlc.db")
	p, err := weftlocal.New(db, weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Errorf("close p: %v", err)
		}
	}()
	args, _ := json.Marshal(map[string]any{"action": "review", "release_id": "release-characterization", "code_files": filepath.Join(root, "missing.txt"), "guidance": "scope control", "root": root})
	response, err := p.HandleRequest(context.Background(), "code", args)
	var pe *weftlocal.ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.Message != "project_id and release_id must be supplied together" || response != nil {
		t.Fatalf("scope pair refusal: %s/%v", response, err)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("half scope accessed storage: %v", err)
	}
}

func TestScopedCodeReviewPathDiagnostics(t *testing.T) {
	p, _, root, project, release := scopedFixture(t)
	for _, tc := range []struct{ files, reason string }{{`["review.txt"," "]`, "blank"}, {`[" review.txt"]`, "untrimmed"}} {
		if _, err := scopedReview(t, p, root, project, release, tc.files); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("roster %s diagnostic: %v", tc.files, err)
		}
	}
}
