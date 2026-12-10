package executor

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestExternalEffectAcquisitionFootprint(t *testing.T) {
	for _, mode := range []string{"reload", "collected"} {
		t.Run(mode, func(t *testing.T) {
			ws, remote, seed := effectPublicationFixture(t)
			own := ""
			first := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				base := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
				own = effectCommitTree(t, w.RootDir, worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD^{tree}"), "first invocation orphan", base)
				return gate.StageOutput{}, nil
			}}
			if _, err := executeObservedFixture(t.Context(), t.Context(), first, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
				t.Fatal(err)
			}
			worktreeCharacterizationGit(t, remote, "fetch", ws.RootDir, own)
			wrapper := effectCommitTree(t, remote, worktreeCharacterizationGit(t, remote, "rev-parse", seed+"^{tree}"), "earlier own wrapper", seed, own)
			worktreeCharacterizationGit(t, remote, "update-ref", "refs/heads/keep", wrapper)
			if mode == "reload" {
				worktreeCharacterizationGit(t, ws.RootDir, "fetch", "origin", wrapper)
			} else {
				worktreeCharacterizationGit(t, ws.RootDir, "gc", "--prune=now")
				if _, err := managedGitRead(t.Context(), ws.RootDir, "cat-file", "-e", own); err == nil {
					t.Fatal("orphan collection positive control missing")
				}
			}
			second := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
				worktreeCharacterizationGit(t, remote, "push", remote, "+"+wrapper+":refs/heads/target")
				return gate.StageOutput{}, nil
			}}
			_, err := executeObservedFixture(t.Context(), t.Context(), second, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			var violation *ExternalEffectViolationError
			if !errors.As(err, &violation) {
				t.Fatalf("earlier invocation object escaped attribution: %v", err)
			}
			if worktreeCharacterizationGit(t, remote, "rev-parse", "refs/heads/target") != wrapper {
				t.Fatal("publication positive control missing")
			}
		})
	}
}

func TestExternalEffectDisjointRefForms(t *testing.T) {
	for _, mode := range []string{"delete", "tag"} {
		t.Run(mode, func(t *testing.T) {
			ws, remote, seed := effectPublicationFixture(t)
			worktreeCharacterizationGit(t, remote, "update-ref", "refs/tags/foreign", seed)
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				managedCommit(t, w.RootDir, "local-only")
				if mode == "delete" {
					worktreeCharacterizationGit(t, remote, "update-ref", "-d", "refs/heads/target")
				} else {
					worktreeCharacterizationGit(t, remote, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "tag", "-a", "-f", "foreign", seed, "-m", "foreign tag")
				}
				return gate.StageOutput{Data: "local-only"}, nil
			}}
			output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			if err != nil || output.Data != "local-only" {
				t.Fatalf("disjoint ref form rejected: %+v %v", output, err)
			}
		})
	}
}

func TestExternalEffectSharedObjectStoreWithoutWorktreeEvidenceIsConservative(t *testing.T) {
	ws, remote, _ := effectPublicationFixture(t)
	var published string
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		// Publish from the shared store without advancing a worktree HEAD or
		// branch. The resulting remote-tracking ref alone is no foreign proof.
		tree := worktreeCharacterizationGit(t, ws.RepoURL, "rev-parse", "HEAD^{tree}")
		published = effectCommitTree(t, ws.RepoURL, tree, "unanchored local writer", "HEAD")
		worktreeCharacterizationGit(t, ws.RepoURL, "push", "origin", "+"+published+":refs/heads/target")
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var violation *ExternalEffectViolationError
	if !errors.As(err, &violation) || violation.Evidence.AttributionVersion != effectAttributionVersion {
		t.Fatalf("shared-store association missing: %v", err)
	}
	if worktreeCharacterizationGit(t, remote, "rev-parse", "refs/heads/target") != published {
		t.Fatal("publication positive control missing")
	}
}

func TestExternalEffectSiblingEvidenceIsRecheckedAcrossInvocations(t *testing.T) {
	ws, remote := newSiblingEffectFixture(t)
	sibling := addEffectSibling(t, ws, "sibling-visit")
	lease := effectLease(ws)
	ctx := t.Context()
	var siblingCommit string
	for _, ref := range []string{"refs/heads/first-sibling-push", "refs/heads/second-sibling-push"} {
		engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
			if siblingCommit == "" {
				worktreeCharacterizationGit(t, sibling, "checkout", "--detach")
				managedCommit(t, sibling, "sibling-result")
				siblingCommit = worktreeCharacterizationGit(t, sibling, "rev-parse", "HEAD")
				// The sibling's HEAD reflog is now its only worktree evidence.
				worktreeCharacterizationGit(t, sibling, "checkout", "sibling-visit")
			}
			worktreeCharacterizationGit(t, sibling, "push", "origin", siblingCommit+":"+ref)
			return gate.StageOutput{}, nil
		}}
		if _, err := executeObservedFixture(ctx, ctx, engine, lease, ws, ExternalEffectInvocation{Required: true}); err != nil {
			t.Fatalf("sibling publication of %s: %v", ref, err)
		}
		if err := CheckExternalEffectsSettled(ctx, ws, ws.ManagedIdentity.Lease); err != nil {
			t.Fatal(err)
		}
	}
	const ref = "refs/heads/now-owned-by-run"
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		worktreeCharacterizationGit(t, w.RootDir, "reset", "--hard", siblingCommit)
		worktreeCharacterizationGit(t, sibling, "push", "origin", siblingCommit+":"+ref)
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(ctx, ctx, engine, lease, ws, ExternalEffectInvocation{Required: true})
	assertSiblingEffectViolation(t, err, remote, ref, siblingCommit)
}
