package landqueue

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestLandResumeRequiresRecordedStorageOwner(t *testing.T) {
	original := Identity{Git: "git", Verification: "gates", Storage: "original-storage"}
	for _, tc := range []struct {
		name              string
		recorded, current Identity
		phase             string
		outcome           Outcome
	}{
		{"different storage", original, Identity{Git: "git", Verification: "gates", Storage: "replacement"}, "unsettled", Refused},
		{"same storage", original, original, "unsettled", AllLanded},
		{"legacy landed", Identity{Git: "git", Verification: "gates"}, original, "unsettled", Refused},
		{"legacy admitted", Identity{Git: "git", Verification: "gates"}, original, "admitted", Refused},
		{"legacy finished", Identity{Git: "git", Verification: "gates"}, Identity{Git: "git", Verification: "gates"}, "finished", Flagged},
		{"legacy unstarted", Identity{Git: "git", Verification: "gates"}, original, "unstarted", AllLanded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, j := holdQueue(t)
			j.Providers = tc.recorded
			item := j.Manifest.Items[0]
			entry := &j.Items[0]
			if tc.phase != "unstarted" {
				entry.Admission = Admission{Source: item.Source}
			}
			if tc.phase == "unsettled" || tc.phase == "finished" {
				entry.Operation = "original-operation"
				entry.Write = &wire.GitLandApplyRequest{}
				entry.Receipt = &wire.GitLandApplyResponse{AppliedCommitOID: item.Source.HeadOID}
				entry.Confirmed, entry.Released = true, true
			}
			if tc.phase == "finished" {
				entry.Settlement = &Settlement{Disposition: "flagged", Reason: "completion-refused"}
			}
			if err := j.Save(dir); err != nil {
				t.Fatal(err)
			}
			j, err := readJournal(dir, j.ID)
			if err != nil {
				t.Fatal(err)
			}
			git := &queueGit{target: strings.Repeat("4", 40)}
			admissions, settlements := 0, 0
			c := Coordinator{Identity: tc.current, Git: git, Verifier: queueGreen{}, Ports: Ports{
				Admit: func(ctx context.Context, item Item) (Admission, *Failure) {
					admissions++
					return admitFixture(ctx, item)
				},
				Settle: func(_ context.Context, _ Item, _ Admission, e Entry) (Settlement, *Failure) {
					settlements++
					if tc.phase == "unsettled" && (e.Operation != "original-operation" || e.Receipt == nil || e.Receipt.AppliedCommitOID != item.Source.HeadOID) {
						t.Fatalf("settlement lost original evidence: %+v", e)
					}
					return Settlement{Disposition: "applied"}, nil
				},
			}}
			report := c.Run(t.Context(), dir, j)
			if report.Outcome != tc.outcome {
				t.Fatalf("report = %+v, want %s", report, tc.outcome)
			}
			saved, err := readJournal(dir, j.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.outcome == Refused:
				if report.Reason != ProviderUnavailable || admissions != 0 || settlements != 0 ||
					len(git.applied) != 0 || len(git.released) != 0 || saved.Providers != tc.recorded ||
					saved.Items[0].Operation != entry.Operation || (saved.Items[0].Receipt == nil) != (entry.Receipt == nil) {
					t.Fatalf("refusal changed journal or called a provider: report=%+v journal=%+v", report, saved)
				}
			case tc.phase == "unsettled":
				if admissions != 0 || settlements != 1 || len(git.applied) != 0 || saved.Items[0].Settlement == nil {
					t.Fatalf("resume repeated admission or apply, or missed settlement: %+v", saved)
				}
			case tc.phase == "finished":
				if admissions != 0 || settlements != 0 || len(git.applied) != 0 || saved.Providers != tc.recorded {
					t.Fatalf("legacy replay called a provider or changed its identity: %+v", saved)
				}
			case tc.phase == "unstarted":
				if admissions != 1 || settlements != 1 || len(git.applied) != 1 || saved.Providers != tc.current {
					t.Fatalf("unstarted journal did not take the current pin: %+v", saved)
				}
			}
		})
	}
}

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
