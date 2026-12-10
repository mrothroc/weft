package executor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func newSiblingEffectFixture(t *testing.T) (ws *Workspace, remote string) {
	t.Helper()
	_, ws = resultFixture(t)
	remote = filepath.Join(t.TempDir(), "origin.git")
	worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", remote)
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
	worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/seed")
	return ws, remote
}

func addEffectSibling(t *testing.T, ws *Workspace, branch string) string {
	t.Helper()
	sibling := filepath.Join(t.TempDir(), "sibling worktree")
	worktreeCharacterizationGit(t, ws.RootDir, "worktree", "add", "-b", branch, sibling, "HEAD")
	t.Cleanup(func() {
		worktreeCharacterizationGit(t, ws.RootDir, "worktree", "remove", sibling)
	})
	return sibling
}

func TestExternalEffectSiblingPublicationIsUnattributed(t *testing.T) {
	ws, remote := newSiblingEffectFixture(t)
	assertUnattributedSiblingPush(t, ws, remote)
}

func TestExternalEffectSiblingPublicationWithPrunableWorktree(t *testing.T) {
	ws, remote := newSiblingEffectFixture(t)
	stale := filepath.Join(t.TempDir(), "stale sibling")
	worktreeCharacterizationGit(t, ws.RootDir, "worktree", "add", "-b", "stale-sibling", stale, "HEAD")
	if err := os.RemoveAll(stale); err != nil {
		t.Fatal(err)
	}
	listing := worktreeCharacterizationGit(t, ws.RootDir, "worktree", "list", "--porcelain", "-z")
	if !strings.Contains(listing, "\x00branch refs/heads/stale-sibling\x00prunable") {
		t.Fatalf("missing prunable registration for stale sibling: %q", listing)
	}
	assertUnattributedSiblingPush(t, ws, remote)
}

func assertUnattributedSiblingPush(t *testing.T, ws *Workspace, remote string) {
	t.Helper()
	const branch = "sibling-result"
	const ref = "refs/heads/" + branch
	sibling := addEffectSibling(t, ws, branch)
	lease := effectLease(ws)
	lease.Run.Placement = "adhoc"
	lease.Run.DispatchedAt = time.Now().UTC()
	binding := LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, Lease: lease.Run.Lease}
	session, err := NewRunEventSession(binding, &eventTestSink{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRunEventSession(t.Context(), session)
	var published string
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "run-only")
		managedCommit(t, sibling, "sibling-only")
		published = worktreeCharacterizationGit(t, sibling, "rev-parse", "HEAD")
		worktreeCharacterizationGit(t, sibling, "push", "-u", "origin", branch)
		return gate.StageOutput{Data: "local result"}, nil
	}}
	output, err := executeObservedFixture(ctx, t.Context(), engine, lease, ws, ExternalEffectInvocation{Required: true})
	if published == "" {
		t.Fatalf("engine did not reach the sibling publication: %v", err)
	}
	if got := worktreeCharacterizationGit(t, remote, "rev-parse", "--verify", ref); got != published {
		t.Fatalf("remote %s = %s, want sibling commit %s", ref, got, published)
	}
	if got := worktreeCharacterizationGit(t, sibling, "rev-parse", "--verify", "refs/remotes/origin/"+branch); got != published {
		t.Fatalf("origin tracking ref = %s, want sibling commit %s", got, published)
	}
	if err != nil || output.Data != "local result" {
		t.Fatalf("sibling publication rejected a local-only result: output=%+v err=%v", output, err)
	}
	if err := CheckExternalEffectsSettled(ctx, ws, ws.ManagedIdentity.Lease); err != nil {
		t.Fatal(err)
	}
	_, receipts := session.Observation()
	for _, receipt := range receipts {
		if receipt.Event == nil || receipt.Event.Kind != "external_effect_observation" {
			continue
		}
		var observation struct {
			Status              string              `json:"status"`
			IgnoredChanges      int                 `json:"ignored_changes"`
			UnknownChanges      int                 `json:"unknown_changes"`
			UnattributedChanges []ExternalRefChange `json:"unattributed_changes"`
		}
		if err := json.Unmarshal(receipt.Event.Payload, &observation); err != nil {
			t.Fatal(err)
		}
		if observation.Status != "unchanged" {
			continue
		}
		changes := observation.UnattributedChanges
		if observation.IgnoredChanges != 1 || observation.UnknownChanges != 0 || len(changes) != 1 ||
			changes[0].Ref != ref || changes[0].Before != "" || changes[0].After != published {
			t.Fatalf("expected one unattributed creation of %s at %s: %+v", ref, published, observation)
		}
		return
	}
	t.Fatal("missing settled external_effect_observation event")
}

func TestExternalEffectSiblingLeasePublicationIsAttributed(t *testing.T) {
	ws, remote := newSiblingEffectFixture(t)
	addEffectSibling(t, ws, "idle-sibling")
	const ref = "refs/heads/lease-result"
	var published string
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "lease-result")
		published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
		worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:"+ref)
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	assertSiblingEffectViolation(t, err, remote, ref, published)
}

func TestExternalEffectSiblingOrphanPublicationIsAttributed(t *testing.T) {
	ws, remote := newSiblingEffectFixture(t)
	addEffectSibling(t, ws, "idle-sibling")
	const ref = "refs/heads/orphan-result"
	var published string
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		worktreeCharacterizationGit(t, w.RootDir, "checkout", "--orphan", "orphan-result")
		managedCommit(t, w.RootDir, "orphan-result")
		published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
		if got := worktreeCharacterizationGit(t, w.RootDir, "rev-list", "--parents", "-1", "HEAD"); got != published {
			t.Fatalf("orphan commit has parents: %s", got)
		}
		worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:"+ref)
		branch := strings.TrimPrefix(w.ManagedIdentity.Branch, "refs/heads/")
		worktreeCharacterizationGit(t, w.RootDir, "checkout", branch)
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	assertSiblingEffectViolation(t, err, remote, ref, published)
}

func TestExternalEffectSiblingSharedReflogPublicationIsAttributed(t *testing.T) {
	ws, remote := newSiblingEffectFixture(t)
	const branch = "shared-result"
	const ref = "refs/heads/" + branch
	sibling := addEffectSibling(t, ws, branch)
	var published string
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		base := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
		managedCommit(t, w.RootDir, "shared-result")
		published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
		worktreeCharacterizationGit(t, w.RootDir, "reset", "--hard", base)
		if got := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "--verify", w.ManagedIdentity.Branch+"@{1}"); got != published {
			t.Fatalf("lease branch's previous reflog entry = %s, want %s", got, published)
		}
		worktreeCharacterizationGit(t, sibling, "reset", "--hard", published)
		worktreeCharacterizationGit(t, sibling, "push", "origin", branch)
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	assertSiblingEffectViolation(t, err, remote, ref, published)
}

// A sibling commit built on the run's own commit carries run content. The
// run commit is reachable from the sibling's reflog too, so only own
// reachability keeps it attributed; the published tip itself is not a lease tip.
func TestExternalEffectSiblingDescendantOfRunCommitIsAttributed(t *testing.T) {
	ws, remote := newSiblingEffectFixture(t)
	const branch = "descendant-result"
	const ref = "refs/heads/" + branch
	sibling := addEffectSibling(t, ws, branch)
	var published string
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "run-content")
		own := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
		worktreeCharacterizationGit(t, sibling, "reset", "--hard", own)
		managedCommit(t, sibling, "sibling-on-run-content")
		published = worktreeCharacterizationGit(t, sibling, "rev-parse", "HEAD")
		worktreeCharacterizationGit(t, sibling, "push", "origin", branch)
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	assertSiblingEffectViolation(t, err, remote, ref, published)
}

func assertSiblingEffectViolation(t *testing.T, err error, remote, ref, published string) {
	t.Helper()
	var violation *ExternalEffectViolationError
	if !errors.As(err, &violation) {
		t.Fatalf("expected EXTERNAL_EFFECT_VIOLATION for %s, got %v", ref, err)
	}
	if got := worktreeCharacterizationGit(t, remote, "rev-parse", "--verify", ref); got != published {
		t.Fatalf("remote %s = %s, want %s", ref, got, published)
	}
	evidence := violation.Evidence
	if evidence.Reason != "remote_ref_created" || len(evidence.Changes) != 1 ||
		evidence.Changes[0].Ref != ref || evidence.Changes[0].Before != "" || evidence.Changes[0].After != published {
		t.Fatalf("wrong violation evidence for %s: %+v", ref, evidence)
	}
	if message := violation.Error(); !strings.Contains(message, "EXTERNAL_EFFECT_VIOLATION") || !strings.Contains(message, "ref="+ref) {
		t.Fatalf("violation error does not name %s: %s", ref, message)
	}
}

func TestExternalEffectRefMetadataNamesEveryDeltaClass(t *testing.T) {
	metadata := map[string]string{}
	addEffectRefMetadata(metadata, ExternalEffectEvidence{
		IgnoredChanges: 1, UnknownChanges: 1,
		Changes:             []ExternalRefChange{{Ref: "refs/heads/run"}},
		UnattributedChanges: []ExternalRefChange{{Ref: "refs/heads/sibling"}},
		UnknownRefChanges:   []ExternalRefChange{{Ref: "refs/heads/main"}},
	})
	for key, want := range map[string]string{"ref": "refs/heads/run", "unattributed_changes": `"Ref":"refs/heads/sibling"`, "unknown_ref_changes": `"Ref":"refs/heads/main"`, "unknown_changes": "1"} {
		if !strings.Contains(metadata[key], want) {
			t.Errorf("metadata %s = %q, want %q", key, metadata[key], want)
		}
	}
}
