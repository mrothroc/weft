package landqueue

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestLandJournalResume(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	base, head := strings.Repeat("1", 40), strings.Repeat("2", 40)
	item := Item{Key: "one", Source: wire.GitLandSource{
		Repository: "source", Ref: "refs/heads/result", BaseOID: base, HeadOID: head,
	}, Manual: &ManualReference{Engine: "fixture", SessionRef: "ref"}, ReviewRef: "review"}
	j := NewJournal(id, Manifest{Version: 1, Scope: wire.GitLandScope{
		Project: "/project", Repository: "target", TargetRef: "refs/heads/main",
	}, GitProvider: "git", VerificationProvider: "verify", Items: []Item{item}})
	git := &lostReceiptGit{queueGit: queueGit{target: base}}
	c := Coordinator{Git: git, Verifier: queueGreen{}, Ports: Ports{Admit: admitFixture}}
	first := c.Run(t.Context(), dir, j)
	if first.Outcome != Stopped || first.Reason != Reason(wire.GitLandWriteUnconfirmed) || len(git.applied) != 1 || len(git.released) != 1 {
		t.Fatalf("lost acknowledgement: %+v, writes %d, releases %d", first, len(git.applied), len(git.released))
	}
	j, err = Load(dir, id, "/project")
	if err != nil {
		t.Fatal(err)
	}
	resumed := c.Run(t.Context(), dir, j)
	if resumed.Outcome != AllLanded || len(git.applied) != 1 || len(git.released) != 1 ||
		resumed.Items[0].ObservedTree != head {
		t.Fatalf("resume should reconcile rather than repeat: %+v, writes %d, releases %d", resumed, len(git.applied), len(git.released))
	}
}

type lostReceiptGit struct {
	queueGit
	receipt *wire.GitLandApplyResponse
}

func (g *lostReceiptGit) Apply(ctx context.Context, r wire.GitLandApplyRequest) (wire.GitLandApplyResponse, error) {
	ack, err := g.queueGit.Apply(ctx, r)
	if err != nil {
		return ack, err
	}
	g.receipt = &ack
	return wire.GitLandApplyResponse{}, errors.New("lost response")
}

func (g *lostReceiptGit) ReadTarget(ctx context.Context, r wire.GitLandReadTargetRequest) (wire.GitLandReadTargetResponse, error) {
	response, err := g.queueGit.ReadTarget(ctx, r)
	if r.OperationID != "" {
		response.OperationReceipt = g.receipt
	}
	return response, err
}
