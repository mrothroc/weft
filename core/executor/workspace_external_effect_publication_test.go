package executor

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func effectCommitTree(t *testing.T, root, tree, message string, parents ...string) string {
	t.Helper()
	args := []string{"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit-tree", tree, "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return worktreeCharacterizationGit(t, root, args...)
}

func effectPublicationFixture(t *testing.T) (*Workspace, string, string) {
	t.Helper()
	_, ws := resultFixture(t)
	_, remote, _ := worktreeCharacterizationRepo(t)
	managedCommit(t, remote, "foreign-seed")
	seed := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")
	worktreeCharacterizationGit(t, remote, "update-ref", "refs/heads/target", seed)
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
	worktreeCharacterizationGit(t, ws.RootDir, "fetch", "origin", seed)
	return ws, remote, seed
}

func TestExternalEffectOwnPublication(t *testing.T) {
	for _, mode := range []string{"branch", "tag", "annotated", "nested_tag", "tag_old_commit", "arbitrary", "tree", "blob", "discarded", "orphan", "force_rewind"} {
		t.Run(mode, func(t *testing.T) {
			ws, remote, seed := effectPublicationFixture(t)
			ref, published := "refs/heads/target", ""
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				base := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
				managedCommit(t, w.RootDir, "own-result")
				published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
				switch mode {
				case "tag":
					ref = "refs/tags/own"
				case "annotated", "nested_tag", "tag_old_commit":
					if mode == "tag_old_commit" {
						worktreeCharacterizationGit(t, w.RootDir, "fetch", "origin", seed)
						published = seed
					}
					worktreeCharacterizationGit(t, w.RootDir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "tag", "-a", "own", published, "-m", "own tag")
					if mode == "nested_tag" {
						worktreeCharacterizationGit(t, w.RootDir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "tag", "-a", "outer", "own", "-m", "outer tag")
						published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "refs/tags/outer")
					} else {
						published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "refs/tags/own")
					}
					ref = "refs/tags/published"
				case "arbitrary":
					ref = "refs/notes/own"
				case "tree":
					ref = "refs/objects/own"
					published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD^{tree}")
				case "blob":
					ref = "refs/objects/own"
					published = worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD:own-result")
				case "discarded", "force_rewind":
					worktreeCharacterizationGit(t, w.RootDir, "reset", "--hard", base)
					managedCommit(t, w.RootDir, "different-result")
				case "orphan":
					published = effectCommitTree(t, w.RootDir, worktreeCharacterizationGit(t, w.RootDir, "rev-parse", base+"^{tree}"), "orphan-own", base)
				}
				if mode == "force_rewind" {
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "+HEAD:"+ref)
				}
				worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "+"+published+":"+ref)
				return gate.StageOutput{}, nil
			}}
			_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			if actual := worktreeCharacterizationGit(t, remote, "rev-parse", ref); actual != published || actual == seed {
				t.Fatalf("publication positive control: got %s want %s", actual, published)
			}
			var violation *ExternalEffectViolationError
			if !errors.As(err, &violation) {
				t.Fatalf("own publication escaped: %v", err)
			}
			if len(violation.Evidence.Changes) != 1 || violation.Evidence.Changes[0].Ref != ref {
				t.Fatalf("wrong publication evidence: %+v", violation.Evidence)
			}
		})
	}
}

func TestExternalEffectRemoteContainment(t *testing.T) {
	for _, mode := range []string{"merge", "republished", "delete", "rewind"} {
		t.Run(mode, func(t *testing.T) {
			ws, remote, seed := effectPublicationFixture(t)
			own, wrapper := "", ""
			create := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				base := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
				own = effectCommitTree(t, w.RootDir, worktreeCharacterizationGit(t, w.RootDir, "rev-parse", base+"^{tree}"), "contained-own", base)
				managedCommit(t, w.RootDir, "local-final")
				return gate.StageOutput{}, nil
			}}
			if mode == "delete" || mode == "rewind" {
				if _, err := executeObservedFixture(t.Context(), t.Context(), create, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
					t.Fatal(err)
				}
			}
			publish := func() {
				worktreeCharacterizationGit(t, remote, "fetch", ws.RootDir, own)
				wrapper = effectCommitTree(t, remote, worktreeCharacterizationGit(t, remote, "rev-parse", seed+"^{tree}"), "external-wrapper", seed, own)
				worktreeCharacterizationGit(t, remote, "push", remote, "+"+wrapper+":refs/heads/target")
			}
			if mode == "delete" || mode == "rewind" {
				publish()
			}
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				switch mode {
				case "merge", "republished":
					_, _ = create.Execute(t.Context(), effectLease(ws), w)
					publish()
				case "delete":
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", ":refs/heads/target")
				default:
					worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "+"+seed+":refs/heads/target")
				}
				return gate.StageOutput{}, nil
			}}
			_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			var violation *ExternalEffectViolationError
			if !errors.As(err, &violation) {
				t.Fatalf("contained own commit escaped: %v", err)
			}
			if wrapper == "" {
				t.Fatal("publication positive control missing")
			}
		})
	}
}

func TestExternalEffectAttributionBeyondDiagnosticCap(t *testing.T) {
	ws, remote, _ := effectPublicationFixture(t)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "own-final")
		managedCommit(t, remote, "foreign-final")
		for i := 0; i < 65; i++ {
			worktreeCharacterizationGit(t, remote, "update-ref", fmt.Sprintf("refs/heads/a%02d", i), "HEAD")
		}
		worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:refs/heads/zz-own")
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var violation *ExternalEffectViolationError
	if !errors.As(err, &violation) || len(violation.Evidence.Changes) != 1 || !strings.HasSuffix(violation.Evidence.Changes[0].Ref, "zz-own") {
		t.Fatalf("own ref hidden beyond diagnostic cap: %v", err)
	}
}

func TestExternalEffectRestoredAdvertisementOutsideScope(t *testing.T) {
	ws, remote, seed := effectPublicationFixture(t)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "local-result")
		own := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
		worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "+HEAD:refs/heads/target")
		if worktreeCharacterizationGit(t, remote, "rev-parse", "refs/heads/target") != own {
			t.Fatal("intermediate publication positive control missing")
		}
		worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "+"+seed+":refs/heads/target")
		return gate.StageOutput{Data: "snapshot has no net delta"}, nil
	}}
	output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	if err != nil || output.Data != "snapshot has no net delta" {
		t.Fatalf("snapshot observer invented transient evidence: %+v %v", output, err)
	}
	if worktreeCharacterizationGit(t, remote, "rev-parse", "refs/heads/target") != seed {
		t.Fatal("advertisement was not restored")
	}
}

func TestExternalEffectPublicationDespiteEngineError(t *testing.T) {
	ws, remote, _ := effectPublicationFixture(t)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "own-result")
		worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "+HEAD:refs/heads/target")
		return gate.StageOutput{}, errors.New("engine failed after publication")
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var violation *ExternalEffectViolationError
	if !errors.As(err, &violation) {
		t.Fatalf("engine error hid publication: %v", err)
	}
	if worktreeCharacterizationGit(t, remote, "rev-parse", "refs/heads/target") != worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD") {
		t.Fatal("publication positive control missing")
	}
}

// This measures an information limit, not a certificate that no push occurred.
// Both actors leave identical advertisements and observable footprint evidence.
func TestExternalEffectErasedOrphanIndistinguishable(t *testing.T) {
	ws, remote, seed := effectPublicationFixture(t)
	var own, firstBefore, firstAfter string
	var firstFootprint *effectManifest
	for _, actor := range []string{"erased_engine_orphan", "foreign_actor"} {
		worktreeCharacterizationGit(t, remote, "update-ref", "refs/heads/target", seed)
		before := worktreeCharacterizationGit(t, remote, "ls-remote", "--refs", remote)
		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			if actor == "erased_engine_orphan" {
				base := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
				own = effectCommitTree(t, w.RootDir, worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD^{tree}"), "unobserved orphan", base)
				worktreeCharacterizationGit(t, w.RootDir, "push", remote, "+"+own+":refs/heads/target")
				// A literal destination normally has no tracking ref, but remove
				// any Git-created reference before measuring complete local erasure.
				refs := worktreeCharacterizationGit(t, w.RootDir, "for-each-ref", "--points-at", own, "--format=%(refname)")
				for _, ref := range strings.Fields(refs) {
					worktreeCharacterizationGit(t, w.RootDir, "update-ref", "-d", ref)
				}
				worktreeCharacterizationGit(t, w.RootDir, "gc", "--prune=now")
				if _, err := managedGitRead(t.Context(), w.RootDir, "cat-file", "-e", own); err == nil {
					t.Fatal("orphan provenance was not fully erased")
				}
			} else {
				worktreeCharacterizationGit(t, remote, "push", remote, "+"+own+":refs/heads/target")
			}
			if worktreeCharacterizationGit(t, remote, "rev-parse", "refs/heads/target") != own {
				t.Fatal("successful publication control missing")
			}
			return gate.StageOutput{}, nil
		}}
		if _, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
			t.Fatalf("snapshot observer distinguished identical provenance-free inputs: actor=%s err=%v", actor, err)
		}
		after := worktreeCharacterizationGit(t, remote, "ls-remote", "--refs", remote)
		r, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
		if err != nil {
			t.Fatal(err)
		}
		footprint, err := readEffectManifest(r)
		if err != nil {
			t.Fatal(err)
		}
		if actor == "erased_engine_orphan" {
			firstBefore, firstAfter, firstFootprint = before, after, footprint
		} else if firstBefore != before || firstAfter != after || !reflect.DeepEqual(firstFootprint, footprint) {
			t.Fatal("measurement inputs differ; indistinguishability was not established")
		}
		if len(footprint.Novel) != 0 {
			t.Fatal("erased provenance unexpectedly remains observable")
		}
	}
}
