package landqueue

import (
	"context"
	"os"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestLandOutcomeExitTable(t *testing.T) {
	for outcome, code := range map[Outcome]int{
		"all-landed": 0, "refused": 3, "stopped": 4, "landed-with-flags": 5, "empty": 6,
	} {
		t.Run(string(outcome), func(t *testing.T) {
			if got := outcome.ExitCode(); got != code {
				t.Errorf("%s exit = %d, want %d", outcome, got, code)
			}
		})
	}
}

func TestLandQueueContinuesAfterNamedFlag(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	source := wire.GitLandSource{Repository: "source", Ref: "refs/heads/first", BaseOID: strings.Repeat("1", 40), HeadOID: strings.Repeat("2", 40)}
	next := source
	next.Ref = "refs/heads/second"
	next.HeadOID = strings.Repeat("3", 40)
	j := NewJournal("test", Manifest{Version: 1, Scope: wire.GitLandScope{Project: "project", Repository: "target", TargetRef: "refs/heads/main"},
		Items: []Item{{Key: "first", Source: source}, {Key: "second", Source: next}}})
	git := &queueGit{target: strings.Repeat("4", 40)}
	c := Coordinator{Git: git, Verifier: queueGreen{}, Ports: Ports{
		Admit: func(_ context.Context, item Item) (Admission, *Failure) {
			return Admission{Source: item.Source, Subject: item.Key}, nil
		},
		Settle: func(_ context.Context, _ Item, a Admission, e Entry) (Settlement, *Failure) {
			if !e.Confirmed || e.Receipt == nil || e.Readback == nil {
				t.Fatalf("settlement saw unconfirmed evidence: %+v", e)
			}
			if a.Subject == "first" {
				return Settlement{Disposition: "flagged", Reason: "completion-refused", Task: a.Subject}, nil
			}
			return Settlement{Disposition: "applied", Reference: "receipt", Task: a.Subject}, nil
		},
	}}
	report := c.Run(t.Context(), dir, j)
	if report.Outcome != Flagged || report.Exit != 5 || len(git.applied) != 2 || len(git.released) != 2 ||
		report.Items[0].Settlement == nil || report.Items[0].Settlement.Reason != "completion-refused" ||
		report.Items[0].Settlement.Task != "first" || report.Items[1].State != "landed" {
		t.Fatalf("queue with a flagged first item: %+v", report)
	}
}

func TestLandQueueUnnamedResultReportsNoTaskNamed(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	source := wire.GitLandSource{Repository: "source", Ref: "refs/heads/only", BaseOID: strings.Repeat("1", 40), HeadOID: strings.Repeat("2", 40)}
	j := NewJournal("test", Manifest{Version: 1, Scope: wire.GitLandScope{Project: "project", Repository: "target", TargetRef: "refs/heads/main"},
		Items: []Item{{Key: "only", Source: source}}})
	git := &queueGit{target: strings.Repeat("4", 40)}
	report := Coordinator{Git: git, Verifier: queueGreen{}}.Run(t.Context(), dir, j)
	if report.Outcome != AllLanded || report.Exit != 0 || len(git.applied) != 1 ||
		report.Items[0].Settlement == nil || report.Items[0].Settlement.Reason != "no-task-named" ||
		report.Items[0].Settlement.Task != "" {
		t.Fatalf("unnamed result: %+v", report)
	}
}

type queueGit struct {
	target            string
	applied, released []string
}

func (g *queueGit) ReadTarget(_ context.Context, r wire.GitLandReadTargetRequest) (wire.GitLandReadTargetResponse, error) {
	return wire.GitLandReadTargetResponse{Scope: r.Scope, CommitOID: g.target, TreeOID: g.target}, nil
}
func (g *queueGit) Prepare(_ context.Context, r wire.GitLandPrepareRequest) (wire.GitLandPrepareResponse, error) {
	return wire.GitLandPrepareResponse{GitLandPrepareRequest: r, CandidateOID: r.Source.HeadOID, CandidateTreeOID: r.Source.HeadOID,
		VerificationRoot: "/candidate", WorkspaceHandle: "fixture"}, nil
}
func (g *queueGit) Apply(_ context.Context, r wire.GitLandApplyRequest) (wire.GitLandApplyResponse, error) {
	g.applied = append(g.applied, r.OperationID)
	g.target = r.CandidateOID
	return wire.GitLandApplyResponse{Scope: r.Scope, OperationID: r.OperationID, OldTargetOID: r.ExpectedTargetOID, AppliedCommitOID: g.target,
		ReceiptRef: r.OperationID}, nil
}
func (g *queueGit) Release(_ context.Context, r wire.GitLandReleaseRequest) (wire.GitLandReleaseResponse, error) {
	g.released = append(g.released, r.OperationID)
	return wire.GitLandReleaseResponse{Scope: r.Scope, OperationID: r.OperationID, Disposition: "removed"}, nil
}

type queueGreen struct{}

func (queueGreen) Verify(context.Context, wire.GitLandPrepareResponse) (Verification, *Failure) {
	return Verification{Passed: true, Drained: true, Digest: "green"}, nil
}
func (queueGreen) Drained(context.Context, wire.GitLandPrepareResponse) bool { return true }
