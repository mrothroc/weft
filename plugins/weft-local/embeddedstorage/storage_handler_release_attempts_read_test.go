package embeddedstorage

import (
	"context"
	"errors"
	"strings"
	"testing"

	releasegate "wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// storeWithFailingAttemptsRead embeds the full store interface but overrides
// the required release-review attempt read with a failure. There is no
// "store lacks the read" branch any more; a failing read must refuse rather
// than fall back to version 1.
type storeWithFailingAttemptsRead struct {
	storage.Store
}

var errAttemptsReadProbe = errors.New("attempts read unavailable")

func (s storeWithFailingAttemptsRead) LatestReleaseReviewAttempts(context.Context, string) ([]model.ReleaseReviewAttempt, error) {
	return nil, errAttemptsReadProbe
}

func (s storeWithFailingAttemptsRead) GetTaskDesignCompletion(ctx context.Context, taskID string) (*taskaudit.DesignApproval, error) {
	reader, ok := s.Store.(storage.TaskDesignCompletionReader)
	if !ok {
		return nil, nil
	}
	return reader.GetTaskDesignCompletion(ctx, taskID)
}

var _ storage.TaskDesignCompletionReader = storeWithFailingAttemptsRead{}

// TestReleaseShippedRefusesWhenAttemptsReadFails proves the no-downgrade rule
// for a failing attempts read. The fixture is an otherwise-valid approved
// version 1 deploy: every other gate check passes, so removing the read-error
// refusal would let the version 1 path succeed and turn this test red.
func TestReleaseShippedRefusesWhenAttemptsReadFails(t *testing.T) {
	transport, store, projectID := newTestTransport(t)
	withCleanPushedGitCwd(t)
	releaseID := createReleaseWithCompletedTasksForGate(t, transport, store, projectID, "failed-attempts-read")
	recordApprovedFixture(t, store, releaseID, "")

	wrapped := storeWithFailingAttemptsRead{Store: store}
	evidence, err := buildReleaseDeployEvidence(fixtureReviewContext(t, "fixture-provider"), wrapped, releaseID, service.ReleaseTransitionIntent{})
	if err != nil {
		t.Fatalf("build evidence: %v", err)
	}
	input, ok := evidence.Data.(releasegate.ReleaseDeployInput)
	if !ok {
		t.Fatalf("evidence data = %T, want ReleaseDeployInput", evidence.Data)
	}
	if !strings.Contains(input.CodeReview.AttemptsReadError, errAttemptsReadProbe.Error()) {
		t.Fatalf("a failing attempts read did not record the read error: %q", input.CodeReview.AttemptsReadError)
	}

	result, err := runReleaseShippedGate(context.Background(), evidence)
	if err != nil {
		t.Fatalf("release_shipped gate: %v", err)
	}
	if result.Passed {
		t.Fatal("a failing attempts read passed the deploy gate")
	}
	found := false
	for _, v := range result.Violations {
		if v.Type == "code_review" && strings.Contains(v.Description, "could not read per-reviewer release review attempts") {
			found = true
		}
	}
	if !found {
		t.Fatalf("gate did not refuse on the failing attempts read: %+v", result.Violations)
	}
}
