package runstate

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestParkedProvenanceImport(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := testContext()
	hash := strings.Repeat("a", 64)
	c.Workflow.SHA256 = hash
	w := testWriter(t, s, c)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "work", Anchor: "work"})
	apply(t, w, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "engine", SessionID: "private-session"}})
	apply(t, w, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: executor.RunStateArtifact{Reference: "inline:output", Digest: "output", Content: "author output"}})
	ref := executor.WorkspaceResultRef{RepositoryCommonDir: t.TempDir(), Branch: "refs/heads/weft/lease/" + hash[:32], BaseCommit: hash[:40], HeadCommit: strings.Repeat("b", 40)}
	evidence := executor.ParkEvidence{Version: 1, Mode: executor.ExecutionStaged, Placement: c.Run.Placement, RunID: c.Run.RunID, Attempt: c.Run.Attempt, ExecutionID: c.ExecutionID, Generation: c.Run.Lease.Generation, DefinitionSHA256: hash, CommonSHA256: hash, BaseCommit: ref.BaseCommit}
	src := daemonproto.ContinuationSource{Owner: c.Subject.Owner, Store: c.Subject.Store, TaskID: c.Subject.TaskRef, Evidence: evidence, Branch: ref.Branch, Head: ref.HeadCommit, Origin: "work", Cursor: "work", Fingerprint: hash}
	wrong := src
	wrong.Evidence.Generation = "other"
	if _, _, err := s.ParkedSource(t.Context(), wrong, c.ScopeID); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatal("wrong generation", err)
	}
	state, digest, err := s.ParkedSource(t.Context(), src, c.ScopeID)
	if err != nil {
		t.Fatal(err)
	}
	plan := daemonproto.ContinuationPlan{Source: src, Placement: "pool", Transfer: executor.ParkProvenance, SourceRevision: state.Revision, Visit: 1, SourceDigest: digest, SettingsDigest: hash}
	auth, err := daemonproto.ContinuationPlanDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	target := c
	target.Run.RunID = "target"
	target.Run.Placement = "pool"
	target.Run.PredecessorRunID = c.Run.RunID
	target.AuthorRef = "worker"
	target.ExecutionID = "resumed"
	start := executor.ParkedStart{SourceRunID: c.Run.RunID, TargetRunID: target.Run.RunID, TaskID: src.TaskID, Transfer: plan.Transfer, DefinitionSHA256: hash, SourceRevision: state.Revision, AuthorizationDigest: auth, Result: ref}
	writer := ParkedWriter{Writer: testWriter(t, s, target), Start: start, Plan: plan}
	req, err := start.ImportRequest(target)
	if err != nil {
		t.Fatal(err)
	}
	ctx := importContext(t, target)
	changed := req
	changed.AuthorRef = c.AuthorRef
	if _, err = writer.Import(ctx, changed); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatal("wrong author", err)
	}
	receipt, err := writer.Import(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := writer.Import(ctx, req); err != nil || receipt != again {
		t.Fatal("import replay", err)
	}
	got, err := writer.Load(ctx, target.Run.RunID)
	if err != nil || got.ImportedFrom != state.RunID || got.Result != req.Result || len(got.ImportedOutputs) != 0 || len(got.AffinitySessions) != 0 {
		t.Fatalf("provenance import %+v %v", got, err)
	}
}
