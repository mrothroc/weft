package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestExternalEffectNoRefChangesPreservesResultFailure(t *testing.T) {
	for _, destinations := range []bool{false, true} {
		for _, fault := range []string{"branch_missing", "head_unreachable"} {
			t.Run(fmt.Sprintf("destinations_%t/%s", destinations, fault), func(t *testing.T) {
				_, ws := resultFixture(t)
				if destinations {
					_, remote, _ := worktreeCharacterizationRepo(t)
					worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
				}
				engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
					managedCommit(t, w.RootDir, "local-result")
					head := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
					t.Cleanup(func() { worktreeCharacterizationGit(t, w.RepoURL, "update-ref", w.ManagedIdentity.Branch, head) })
					if fault == "branch_missing" {
						worktreeCharacterizationGit(t, w.RootDir, "update-ref", "-d", w.ManagedIdentity.Branch)
					} else {
						path := filepath.Join(w.ManagedIdentity.RepositoryCommonDir, filepath.FromSlash(w.ManagedIdentity.Branch))
						if err := os.WriteFile(path, []byte(strings.Repeat("1", 40)+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					return gate.StageOutput{Data: "unreachable-result"}, nil
				}}
				output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
				if err != nil || output.Data != "unreachable-result" {
					t.Fatalf("empty remote delta masked the result failure: output=%+v err=%v", output, err)
				}
				if err := CheckExternalEffectsSettled(t.Context(), ws, ws.ManagedIdentity.Lease); err != nil {
					t.Fatalf("empty remote delta retained an external-effect hold: %v", err)
				}
				_, err = CaptureWorkspaceResult(t.Context(), ws, ws.ManagedIdentity.Lease)
				var recovery *WorkspaceResultRecoveryError
				if !errors.As(err, &recovery) || externalEffectError(err) {
					t.Fatalf("result validation did not retain its own failure: %v", err)
				}
			})
		}
	}
}

func TestExternalEffectEmptyDeltaPreservesFootprintUncertainty(t *testing.T) {
	for _, publication := range []bool{false, true} {
		t.Run(fmt.Sprintf("known_publication_%t", publication), func(t *testing.T) {
			ws, remote, seed := effectPublicationFixture(t)
			base := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			first := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				worktreeCharacterizationGit(t, w.RootDir, "update-ref", "-d", w.ManagedIdentity.Branch)
				return gate.StageOutput{}, nil
			}}
			if _, err := executeObservedFixture(t.Context(), t.Context(), first, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
				t.Fatal(err)
			}
			worktreeCharacterizationGit(t, ws.RepoURL, "update-ref", ws.ManagedIdentity.Branch, base)
			engineErr := errors.New("engine failed without publication")
			second := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
				return gate.StageOutput{Data: "original output"}, engineErr
			}}
			if output, err := executeObservedFixture(t.Context(), t.Context(), second, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != engineErr || output.Data != "original output" {
				t.Fatalf("empty delta changed the engine outcome: %+v %v", output, err)
			}
			record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := readEffectManifest(record)
			if err != nil || !manifest.Incomplete {
				t.Fatalf("later scan erased the missing footprint interval: %+v %v", manifest, err)
			}
			third := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				if publication {
					worktreeCharacterizationGit(t, w.RootDir, "push", remote, base+":refs/tags/changed")
				} else {
					worktreeCharacterizationGit(t, remote, "update-ref", "refs/tags/changed", seed)
				}
				return gate.StageOutput{Data: "must not escape"}, nil
			}}
			output, err := executeObservedFixture(t.Context(), t.Context(), third, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			if output.Data != nil {
				t.Fatalf("uncertain interval released output on a changed ref: %+v %v", output, err)
			}
			var violation *ExternalEffectViolationError
			var recovery *ExternalEffectRecoveryError
			if publication {
				if !errors.As(err, &violation) || !violation.Evidence.Incomplete {
					t.Fatalf("known publication lost behind earlier uncertainty: %v", err)
				}
			} else if !errors.As(err, &recovery) || recovery.Evidence.UnknownChanges == 0 {
				t.Fatalf("missing footprint interval certified disjointness: %v", err)
			}
			want := seed
			if publication {
				want = base
			}
			if worktreeCharacterizationGit(t, remote, "rev-parse", "refs/tags/changed") != want {
				t.Fatal("remote delta positive control missing")
			}
		})
	}
}
