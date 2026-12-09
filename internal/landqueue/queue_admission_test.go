package landqueue

import (
	"errors"
	"os"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

func admissionQueue(t *testing.T, resolver admissionResolver) (Report, *queueGit) {
	t.Helper()
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	run := &RunReference{ID: "run-1", Attempt: 1}
	j := NewJournal("admission-test", Manifest{
		Version: 1,
		Scope:   wire.GitLandScope{Project: "project", Repository: "target", TargetRef: "refs/heads/main"},
		Items:   []Item{{Key: "item-1", Run: run, ReviewRef: "review-1"}},
	})
	git := &queueGit{target: strings.Repeat("4", 40)}
	policy := resolver.policy()
	c := Coordinator{Git: git, Verifier: queueGreen{}, Ports: Ports{Admit: policy.Admit}}
	return c.Run(t.Context(), dir, j), git
}

func TestLandQueueRefusesMissingEngineEvidenceThroughAdmissionPort(t *testing.T) {
	resolver := admissionResolver{engineErr: errors.New("no finalizer record"), review: approvedReview()}
	report, git := admissionQueue(t, resolver)
	if report.Outcome != Refused || report.Reason != MissingEngineEvidence || len(git.applied) != 0 {
		t.Fatalf("report = %+v applied=%v", report, git.applied)
	}
}

func TestLandQueueRefusesManualResultWithoutAdmissionPolicy(t *testing.T) {
	dir, j := holdQueue(t)
	git := &queueGit{target: strings.Repeat("1", 40)}
	report := Coordinator{Git: git, Verifier: queueGreen{}}.Run(t.Context(), dir, j)
	if report.Outcome != Refused || report.Reason != ProviderUnavailable || report.BlockingItem != "fixture-item" ||
		report.Failure == nil || !strings.Contains(report.Failure.Detail, "fixture-item") ||
		!strings.Contains(report.Failure.NextStep, "configure the admission owner") || len(git.applied) != 0 {
		t.Fatalf("manual result without admission policy: report=%+v writes=%v", report, git.applied)
	}
}
