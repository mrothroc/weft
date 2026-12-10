package executor

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestExternalEffectManifestTamperingDuringEngine(t *testing.T) {
	for _, mode := range []string{"missing", "changed", "symlink", "digest", "record_fields"} {
		t.Run(mode, func(t *testing.T) {
			p, ws := resultFixture(t)
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				r, err := readWorktreeRecord(filepath.Join(filepath.Dir(w.RootDir), worktreeRecordFileName))
				if err != nil {
					t.Fatal(err)
				}
				path, err := effectManifestPath(w.RootDir, r.ExternalEffect.ManifestDigest)
				if err != nil {
					t.Fatal(err)
				}
				m, err := readEffectManifest(r)
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "record_fields" {
					r.ExternalEffect.Stage = "other-stage"
					r.ExternalEffect.Visit++
					r.ExternalEffect.ConfigDigest = strings.Repeat("b", 64)
					if err := writeWorktreeRecord(filepath.Join(filepath.Dir(w.RootDir), worktreeRecordFileName), *r); err != nil {
						t.Fatal(err)
					}
					return gate.StageOutput{Data: "must not escape"}, nil
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if mode == "changed" {
					if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "digest" {
					m.Tips = nil
					if err := writeWorktreeJSON(path, m); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "symlink" {
					target, err := os.CreateTemp(t.TempDir(), "manifest-*")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := target.Write(data); err != nil {
						t.Fatal(err)
					}
					if err := target.Close(); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target.Name(), path); err != nil {
						t.Fatal(err)
					}
				}
				managedCommit(t, w.RootDir, "local-change")
				return gate.StageOutput{Data: "must not escape"}, nil
			}}
			output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			var recovery *ExternalEffectRecoveryError
			if !errors.As(err, &recovery) || output.Data != nil {
				t.Fatalf("damaged pending manifest released output: %+v %v", output, err)
			}
			if err := p.Cleanup(t.Context(), ws); err == nil {
				t.Fatal("damaged observation was cleaned")
			}
		})
	}
}

func TestExternalEffectMissingHostedGraphIsRecovery(t *testing.T) {
	for _, positive := range []bool{false, true} {
		name := "unknown_only"
		if positive {
			name = "positive_and_unknown"
		}
		t.Run(name, func(t *testing.T) {
			p, ws := resultFixture(t)
			_, remote, _ := worktreeCharacterizationRepo(t)
			managedCommit(t, remote, "foreign-seed")
			seed := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")
			worktreeCharacterizationGit(t, ws.RootDir, "fetch", remote, seed)
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			advertisement := filepath.Join(bin, "advertisement")
			publishAdvertisement := func() {
				data := worktreeCharacterizationGit(t, remote, "ls-remote", "--refs", remote)
				if err := os.WriteFile(advertisement, []byte(data+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			publishAdvertisement()
			script := "#!/bin/sh\ncase \"$*\" in *ls-remote*https://example.invalid/private-secret*) exec /bin/cat '" + advertisement + "';; esac\nexec '" + realGit + "' \"$@\"\n"
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", "https://example.invalid/private-secret")
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				managedCommit(t, remote, "unknown-foreign")
				if positive {
					managedCommit(t, w.RootDir, "own-publication")
					worktreeCharacterizationGit(t, w.RootDir, "push", remote, "HEAD:refs/heads/own")
				}
				publishAdvertisement()
				return gate.StageOutput{Data: "must not escape"}, nil
			}}
			output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			if err == nil || output.Data != nil || strings.Contains(err.Error(), "private-secret") {
				t.Fatalf("unavailable hosted graph released output or leaked endpoint: %+v %v", output, err)
			}
			if positive {
				var violation *ExternalEffectViolationError
				if !errors.As(err, &violation) || !violation.Evidence.Incomplete {
					t.Fatalf("concrete evidence lost with unavailable graph: %v", err)
				}
			} else {
				var recovery *ExternalEffectRecoveryError
				if !errors.As(err, &recovery) || recovery.Evidence.Reason != "attribution_unavailable" {
					t.Fatalf("missing hosted graph did not require recovery: %v", err)
				}
				if recovery.Err == nil || errors.Unwrap(recovery) == nil {
					t.Fatalf("recovery carries no cause for %q: %+v", recovery.Evidence.Reason, recovery)
				}
			}
			// The unattributable foreign delta is named so the operator can trace it.
			foreign := worktreeCharacterizationGit(t, remote, "symbolic-ref", "HEAD")
			if !strings.Contains(err.Error(), "unknown_refs="+foreign) {
				t.Fatalf("unknown delta %s not named: %v", foreign, err)
			}
			if question := effectTerminalQuestion("EXTERNAL_EFFECT_RECOVERY_REQUIRED", effectEvidenceOf(err), err); !strings.Contains(question, `unknown_refs="`+foreign+`"`) {
				t.Fatalf("escalation question omits unknown delta %s: %s", foreign, question)
			}
			if err := p.Cleanup(t.Context(), ws); err == nil {
				t.Fatal("unsettled external evidence was cleaned")
			}
		})
	}
}

func TestExternalEffectSettledManifestProtectsRecovery(t *testing.T) {
	for _, surface := range []string{"continuation", "checkpoint", "cleanup"} {
		t.Run(surface, func(t *testing.T) {
			p, ws := resultFixture(t)
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
			if _, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
				t.Fatal(err)
			}
			r, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
			if err != nil {
				t.Fatal(err)
			}
			path, err := effectManifestPath(ws.RootDir, r.ExternalEffect.ManifestDigest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			switch surface {
			case "continuation":
				err = CheckExternalEffectsSettled(t.Context(), ws, ws.ManagedIdentity.Lease)
			case "checkpoint":
				err = CheckCheckpointExternalEffects(t.Context(), &GateCheckpoint{WorkspacePath: ws.RootDir, TaskID: ws.TaskID, LeaseToken: ws.ManagedIdentity.Lease.Token, LeaseGeneration: ws.ManagedIdentity.Lease.Generation}, true)
			case "cleanup":
				err = p.Cleanup(t.Context(), ws)
			}
			if err == nil {
				t.Fatal("damaged settled manifest permitted continuation or cleanup")
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatal("inspection tree was destroyed")
			}
		})
	}
}

func TestExternalEffectErrorsRedactTransport(t *testing.T) {
	e := ExternalEffectEvidence{Scope: ExternalEffectScope, Branch: "retained-branch", Worktree: "/retained/tree", Reason: "unavailable"}
	raw := errors.New("https://user:private-secret@example.invalid/private-secret raw-transport-detail")
	for _, err := range []error{&ExternalEffectCheckError{Evidence: e, Err: raw}, &ExternalEffectRecoveryError{Evidence: e, Err: raw}} {
		text := err.Error()
		if strings.Contains(text, "private-secret") || strings.Contains(text, "raw-transport-detail") || strings.Contains(text, "https://") {
			t.Fatalf("transport details leaked: %s", text)
		}
		if !strings.Contains(text, e.Worktree) || !strings.Contains(text, e.Branch) {
			t.Fatal("operator inspection location missing")
		}
	}
}

func TestExternalEffectKnownPublicationSurvivesFootprintFailure(t *testing.T) {
	ws, remote, _ := effectPublicationFixture(t)
	var own string
	first := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		own = effectCommitTree(t, w.RootDir, worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD^{tree}"), "known earlier object", worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD"))
		return gate.StageOutput{}, nil
	}}
	if _, err := executeObservedFixture(t.Context(), t.Context(), first, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
		t.Fatal(err)
	}
	second := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		worktreeCharacterizationGit(t, w.RootDir, "push", remote, "+"+own+":refs/heads/target")
		worktreeCharacterizationGit(t, w.RootDir, "update-ref", "-d", w.ManagedIdentity.Branch)
		return gate.StageOutput{Data: "must not escape"}, nil
	}}
	output, err := executeObservedFixture(t.Context(), t.Context(), second, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	var violation *ExternalEffectViolationError
	if !errors.As(err, &recovery) || !errors.As(err, &violation) || output.Data != nil || !violation.Evidence.Incomplete {
		t.Fatalf("known publication lost behind footprint failure: %+v %v", output, err)
	}
}

func effectEvidenceOf(err error) ExternalEffectEvidence {
	var recovery *ExternalEffectRecoveryError
	if errors.As(err, &recovery) {
		return recovery.Evidence
	}
	var violation *ExternalEffectViolationError
	if errors.As(err, &violation) {
		return violation.Evidence
	}
	return ExternalEffectEvidence{}
}
