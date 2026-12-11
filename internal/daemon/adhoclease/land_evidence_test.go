package adhoclease_test

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestReadLandResultRequiresSettledFinalizerReceipt(t *testing.T) {
	f := newFixture(t)
	grant := f.grant(t)
	ctx := executor.WithLeaseBinding(t.Context(), grant.Binding())
	read := func(source string, attempt int) (adhoclease.LandResultEvidence, error) {
		return adhoclease.ReadLandResult(ctx, f.config.Path, source, grant.Run.RunID, attempt)
	}
	if _, err := read(grant.SourceRoot, 1); !errors.Is(err, adhoclease.ErrNoWorkspaceTerminal) {
		t.Fatalf("run without a terminal receipt: %v", err)
	}

	observer := f.store.NewProcessObserver(grant)
	if err := observer.BeforeStart(ctx, "fixture-launch"); err != nil {
		t.Fatal(err)
	}
	if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: "fixture-launch", Joined: true, DrainKnown: true}); err != nil {
		t.Fatal(err)
	}
	ref := executor.WorkspaceResultRef{
		RepositoryCommonDir: grant.SourceRoot,
		Branch:              "refs/heads/weft/lease/fixture",
		BaseCommit:          strings.Repeat("1", 40),
		HeadCommit:          strings.Repeat("2", 40),
	}
	op, err := adhoclease.NewOperation("complete", executor.RunResult{Success: true, WorkspaceResultRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SubmitTerminal(ctx, grant, op); err != nil {
		t.Fatal(err)
	}
	if _, err := read(grant.SourceRoot, 1); err == nil {
		t.Fatal("a terminal receipt for a grant still settling was accepted")
	}
	if err := f.store.Fence(ctx, grant); err != nil {
		t.Fatal(err)
	}

	got, err := read(grant.SourceRoot, 1)
	if err != nil || got.RunID != grant.Run.RunID || got.Attempt != grant.Run.Attempt || got.OperationID != op.ID || got.Ref != ref {
		t.Fatalf("settled finalizer receipt = %+v, %v", got, err)
	}
	if _, err := read(t.TempDir(), 1); err == nil {
		t.Fatal("a receipt bound to a different source root was accepted")
	}
	if _, err := read(grant.SourceRoot, 2); err == nil {
		t.Fatal("a receipt for a different attempt was accepted")
	}
}
