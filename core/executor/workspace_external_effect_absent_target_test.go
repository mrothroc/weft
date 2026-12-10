package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func hostedRemoteEffectFixture(t *testing.T, extraWrapper string) (Provisioner, *Workspace, string, string, func(), string) {
	t.Helper()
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
	forbiddenLog := filepath.Join(bin, "forbidden.log")
	publishAdvertisement := func() {
		data := worktreeCharacterizationGit(t, remote, "ls-remote", "--refs", remote)
		if err := os.WriteFile(advertisement, []byte(data+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	publishAdvertisement()

	const remoteURL = "https://example.invalid/private-secret"
	script := "#!/bin/sh\n" +
		"real=" + effectShellQuote(realGit) + "\n" +
		"adv=" + effectShellQuote(advertisement) + "\n" +
		"forbid=" + effectShellQuote(forbiddenLog) + "\n" +
		"case \" $* \" in\n" +
		"  *\" ls-remote \"*\"https://example.invalid/private-secret\"*) exec /bin/cat \"$adv\" ;;\n" +
		"  *\" fetch \"*|*\" clone \"*|*\" pull \"*|*\" credential \"*)\n" +
		"    printf '%s\\n' \"$*\" >> \"$forbid\"\n" +
		"    exit 99\n" +
		"    ;;\n" +
		"esac\n" +
		extraWrapper +
		"exec \"$real\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remoteURL)
	return p, ws, remote, seed, publishAdvertisement, forbiddenLog
}

// TestExternalEffectCommitTargetAbsentIsNamed verifies AC5: a remote ref whose
// commit target is absent from the local store is never classified as unrelated,
// never triggers a fetch or credential helper, and ends EXTERNAL_EFFECT_RECOVERY_REQUIRED
// with Reason=attribution_unavailable and ErrorClass=commit_target_absent.
func TestExternalEffectCommitTargetAbsentIsNamed(t *testing.T) {
	for _, mode := range []string{"advance", "create", "delete"} {
		t.Run(mode, func(t *testing.T) {
			p, ws, remote, _, publishAdvertisement, forbiddenLog := hostedRemoteEffectFixture(t, "")
			var missingOID string
			var expectedRef string
			if mode == "delete" {
				// Publish a ref pointing to a commit absent from ws before baseline.
				remoteTree := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD^{tree}")
				remoteHead := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")
				missingOID = effectCommitTree(t, remote, remoteTree, "foreign-absent-before", remoteHead)
				expectedRef = "refs/heads/foreign-old"
				worktreeCharacterizationGit(t, remote, "update-ref", expectedRef, missingOID)
				publishAdvertisement()
			}

			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				managedCommit(t, w.RootDir, "local-only")
				switch mode {
				case "advance":
					managedCommit(t, remote, "foreign-advance")
					missingOID = worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")
					expectedRef = worktreeCharacterizationGit(t, remote, "symbolic-ref", "HEAD")
				case "create":
					remoteTree := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD^{tree}")
					remoteHead := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")
					missingOID = effectCommitTree(t, remote, remoteTree, "foreign-created", remoteHead)
					expectedRef = "refs/heads/foreign-new"
					worktreeCharacterizationGit(t, remote, "update-ref", expectedRef, missingOID)
				case "delete":
					worktreeCharacterizationGit(t, remote, "update-ref", "-d", expectedRef)
				}
				publishAdvertisement()
				return gate.StageOutput{Data: "must not escape"}, nil
			}}

			lease := effectLease(ws)
			out, err := executeObservedFixture(t.Context(), t.Context(), engine, lease, ws, ExternalEffectInvocation{Required: true})
			if out.Data != nil {
				t.Fatalf("absent commit target released engine output: %+v", out)
			}
			if strings.Contains(err.Error(), "private-secret") {
				t.Fatalf("error leaked remote URL: %v", err)
			}
			var recovery *ExternalEffectRecoveryError
			if !errors.As(err, &recovery) {
				t.Fatalf("want ExternalEffectRecoveryError, got %T: %v", err, err)
			}
			if recovery.Evidence.Reason != "attribution_unavailable" {
				t.Fatalf("Reason = %q, want attribution_unavailable", recovery.Evidence.Reason)
			}
			if recovery.Evidence.ErrorClass != ExternalEffectErrorCommitTargetAbsent {
				t.Fatalf("ErrorClass = %q, want %q (err=%v)", recovery.Evidence.ErrorClass, ExternalEffectErrorCommitTargetAbsent, err)
			}
			if recovery.Evidence.UnknownChanges != 1 || recovery.Evidence.IgnoredChanges != 0 {
				t.Fatalf("UnknownChanges=%d IgnoredChanges=%d, want 1 and 0", recovery.Evidence.UnknownChanges, recovery.Evidence.IgnoredChanges)
			}
			var absent *EffectCommitTargetAbsentError
			if !errors.As(err, &absent) || absent.OID != missingOID {
				t.Fatalf("errors.As(EffectCommitTargetAbsentError) = (%v, %+v), want OID %s", errors.As(err, &absent), absent, missingOID)
			}
			if !strings.Contains(err.Error(), "error_class=commit_target_absent") {
				t.Fatalf("error diagnostic omitted error_class=commit_target_absent: %v", err)
			}
			if !strings.Contains(err.Error(), "unknown_refs="+expectedRef) {
				t.Fatalf("error diagnostic omitted unknown_refs=%s: %v", expectedRef, err)
			}
			// No fetch, clone, pull, or credential helper was invoked, and the
			// missing object is still absent from the local store.
			if raw, statErr := os.ReadFile(forbiddenLog); statErr == nil && len(raw) > 0 {
				t.Fatalf("forbidden git command invoked: %s", string(raw))
			}
			if _, checkErr := managedGitRead(t.Context(), ws.RootDir, "cat-file", "-e", missingOID); checkErr == nil {
				t.Fatalf("missing commit %s was unexpectedly acquired into local store", missingOID)
			}

			// Verify recovery finalizer surfaces commit_target_absent in metadata
			// and question text while preserving WorktreeRecord v6 RecoveryCause.
			if mode == "advance" {
				ctx := withEffectFixtureGrant(t.Context(), lease)
				reporter := &reportTestSource{}
				finalizer := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: lease, Source: reporter, Provisioner: p})
				finalizer.SetWorkspace(ws)
				_ = finalizer.finalizeEffectRecovery(ctx, err, recovery)
				if len(reporter.calls) != 1 || reporter.calls[0] != "escalate" || reporter.lastEscalation == nil {
					t.Fatalf("escalations = %v (%+v), want 1 escalate", reporter.calls, reporter.lastEscalation)
				}
				esc := reporter.lastEscalation
				if esc.Metadata["external_effect_reason"] != "attribution_unavailable" {
					t.Fatalf("metadata reason = %q, want attribution_unavailable", esc.Metadata["external_effect_reason"])
				}
				if esc.Metadata["external_effect_error_class"] != "commit_target_absent" {
					t.Fatalf("metadata error_class = %q, want commit_target_absent", esc.Metadata["external_effect_error_class"])
				}
				if !strings.Contains(esc.Question, "absent from the local object store") {
					t.Fatalf("recovery question did not describe absent target: %q", esc.Question)
				}
				rawRecord, readErr := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
				if readErr != nil {
					t.Fatal(readErr)
				}
				var wire struct {
					Cause string `json:"recovery_cause"`
				}
				if err := json.Unmarshal(rawRecord, &wire); err != nil {
					t.Fatal(err)
				}
				if wire.Cause != "attribution_unavailable" {
					t.Fatalf("worktree record recovery_cause = %q, want attribution_unavailable", wire.Cause)
				}
			}
		})
	}
}

// TestCommitTargetAbsentSurvivesEffectTimedReadWrapper proves that the typed
// cause attached by resolveClosure survives both directly and through 6126's
// effectTimedRead deadline wrapper with read="target_closure", and that
// setObservationFailure records ObservationPhase="postcheck" and
// ObservationRead="target_closure".
func TestCommitTargetAbsentSurvivesEffectTimedReadWrapper(t *testing.T) {
	_, ws, remote, _, _, _ := hostedRemoteEffectFixture(t, "")
	managedCommit(t, remote, "hosted-missing")
	missingOID := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")

	before, err := newEffectSnapshot(t.Context(), ws.RootDir, effectOptions(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	defer before.close()

	reader := &effectGraphReader{
		snapshot:       before,
		expectedRoot:   ws.RootDir,
		expectedCommon: ws.ManagedIdentity.RepositoryCommonDir,
	}
	destDigest := effectDigest("https://example.invalid/private-secret")
	_, closureErr := reader.targetClosure(t.Context(), ws.RootDir, destDigest, missingOID, "sha1")
	if closureErr == nil {
		t.Fatal("targetClosure succeeded on absent hosted commit")
	}

	// Direct unwrap without deadline wrapper.
	var absent *EffectCommitTargetAbsentError
	if !errors.As(closureErr, &absent) || absent.OID != missingOID {
		t.Fatalf("direct errors.As(EffectCommitTargetAbsentError) = (%v, %+v), want OID %s (err=%v)", errors.As(closureErr, &absent), absent, missingOID, closureErr)
	}

	// Through 6126's effectTimedRead deadline wrapper with read="target_closure".
	deadlineCtx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	wrapped := effectTimedRead(deadlineCtx, "target_closure", errors.Join(closureErr, context.DeadlineExceeded))

	var named *effectReadError
	if !errors.As(wrapped, &named) || named.read != "target_closure" || named.at.IsZero() {
		t.Fatalf("effectTimedRead did not wrap with target_closure deadline: %+v", named)
	}
	var throughAbsent *EffectCommitTargetAbsentError
	if !errors.As(wrapped, &throughAbsent) || throughAbsent.OID != missingOID {
		t.Fatalf("EffectCommitTargetAbsentError did not survive effectTimedRead wrapper: %v", wrapped)
	}
	var evidence ExternalEffectEvidence
	evidence.setObservationFailure("postcheck", nil, wrapped)
	if evidence.ObservationPhase != "postcheck" || evidence.ObservationRead != "target_closure" || evidence.ObservationDeadline.IsZero() {
		t.Fatalf("evidence observation fields = (phase=%q read=%q deadline=%v), want postcheck/target_closure/non-zero",
			evidence.ObservationPhase, evidence.ObservationRead, evidence.ObservationDeadline)
	}
	if evidence.ErrorClass != ExternalEffectErrorDeadline {
		t.Fatalf("deadline-wrapped ErrorClass = %q, want deadline", evidence.ErrorClass)
	}
}

// TestCommitTargetAbsentNotFromCensusUnknown enforces boundary point 4: when
// 6126 treats membership as unknown via r.unverifiedCensus (retired pack/index
// pairs) or via m.Incomplete, the outcome stays plain attribution_unavailable
// and is NEVER classified as commit_target_absent.
func TestCommitTargetAbsentNotFromCensusUnknown(t *testing.T) {
	t.Run("unverified_census_retired_packs", func(t *testing.T) {
		_, ws, remote, _, publishAdvertisement, _ := hostedRemoteEffectFixture(t, "")
		// Pack ws before baseline so baseline records UnverifiedPacks under 6126's checked census.
		worktreeCharacterizationGit(t, ws.RootDir, "repack", "-a", "-d", "-q")

		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			// Create a new commit and repack -a -d so the original baseline pack/index pair retires.
			managedCommit(t, w.RootDir, "retire-baseline-pack")
			worktreeCharacterizationGit(t, w.RootDir, "repack", "-a", "-d", "-q")
			// Also advance hosted remote to an absent commit.
			managedCommit(t, remote, "hosted-absent-under-retired-packs")
			publishAdvertisement()
			return gate.StageOutput{Data: "must not escape"}, nil
		}}

		out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		var recovery *ExternalEffectRecoveryError
		if !errors.As(err, &recovery) || out.Data != nil {
			t.Fatalf("want ExternalEffectRecoveryError, got out=%+v err=%v", out, err)
		}
		if recovery.Evidence.Reason != "attribution_unavailable" {
			t.Fatalf("Reason = %q, want attribution_unavailable", recovery.Evidence.Reason)
		}
		if recovery.Evidence.ErrorClass == ExternalEffectErrorCommitTargetAbsent {
			t.Fatalf("retired-pack census unknown was wrongly classified as commit_target_absent: %v", err)
		}

		// Direct unit assertion on onlyAbsentTargetUnknown when r.unverifiedCensus
		// is set even if an absent-target error was already recorded.
		reader := &effectGraphReader{
			unverifiedCensus:  true,
			attributionErrors: []error{&EffectCommitTargetAbsentError{OID: strings.Repeat("a", 40)}},
		}
		if reader.onlyAbsentTargetUnknown() {
			t.Fatal("onlyAbsentTargetUnknown returned true while r.unverifiedCensus is set")
		}
	})

	t.Run("manifest_incomplete", func(t *testing.T) {
		_, ws, remote, _, publishAdvertisement, _ := hostedRemoteEffectFixture(t, "")
		grafts := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "info/grafts")

		// Invocation 1: equal advertisements with an unreadable postcheck footprint
		// persists m.Incomplete=true on the settled manifest.
		first := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			head := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD")
			if err := os.WriteFile(grafts, []byte(head+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			return gate.StageOutput{Data: "first"}, nil
		}}
		if out, err := executeObservedFixture(t.Context(), t.Context(), first, effectLease(ws), ws, ExternalEffectInvocation{Required: true, Visit: 1}); err != nil || out.Data != "first" {
			t.Fatalf("invocation 1 setup failed: out=%+v err=%v", out, err)
		}
		// Restore healthy store before invocation 2.
		if err := os.Remove(grafts); err != nil {
			t.Fatal(err)
		}

		// Invocation 2: store is healthy, hosted remote advances to an absent commit,
		// but manifest carries Incomplete=true from invocation 1.
		second := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			managedCommit(t, w.RootDir, "local-visit-2")
			managedCommit(t, remote, "hosted-absent-under-incomplete-manifest")
			publishAdvertisement()
			return gate.StageOutput{Data: "must not escape"}, nil
		}}
		out, err := executeObservedFixture(t.Context(), t.Context(), second, effectLease(ws), ws, ExternalEffectInvocation{Required: true, Visit: 2})
		var recovery *ExternalEffectRecoveryError
		if !errors.As(err, &recovery) || out.Data != nil {
			t.Fatalf("want ExternalEffectRecoveryError, got out=%+v err=%v", out, err)
		}
		if recovery.Evidence.Reason != "attribution_unavailable" {
			t.Fatalf("Reason = %q, want attribution_unavailable", recovery.Evidence.Reason)
		}
		if recovery.Evidence.ErrorClass == ExternalEffectErrorCommitTargetAbsent {
			t.Fatalf("incomplete-manifest unknown was wrongly classified as commit_target_absent: %v", err)
		}
	})
}

// TestCommitTargetAbsentCorruptionControls proves that real store corruption,
// present objects whose rev-list failed, and identity changes during the
// absence probe are NEVER classified as commit_target_absent.
func TestCommitTargetAbsentCorruptionControls(t *testing.T) {
	t.Run("corrupt_loose_commit", func(t *testing.T) {
		_, ws, _, _, _, _ := hostedRemoteEffectFixture(t, "")
		managedCommit(t, ws.RootDir, "corrupt-target")
		commitOID := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")

		before, err := newEffectSnapshot(t.Context(), ws.RootDir, effectOptions(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		defer before.close()

		objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
		objPath := filepath.Join(objects, commitOID[:2], commitOID[2:])
		if err := os.Chmod(objPath, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(objPath, []byte("invalid zlib bytes"), 0600); err != nil {
			t.Fatal(err)
		}

		reader := &effectGraphReader{snapshot: before, expectedRoot: ws.RootDir, expectedCommon: ws.ManagedIdentity.RepositoryCommonDir}
		_, closureErr := reader.targetClosure(t.Context(), ws.RootDir, effectDigest("https://example.invalid/private-secret"), commitOID, "sha1")
		if closureErr == nil {
			t.Fatal("targetClosure accepted corrupt loose commit")
		}
		var absent *EffectCommitTargetAbsentError
		if errors.As(closureErr, &absent) {
			t.Fatalf("corrupt loose commit was wrongly classified as EffectCommitTargetAbsentError: %v", closureErr)
		}
	})

	t.Run("truncated_pack_index", func(t *testing.T) {
		_, ws, _, _, _, _ := hostedRemoteEffectFixture(t, "")
		managedCommit(t, ws.RootDir, "packed-target")
		commitOID := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
		worktreeCharacterizationGit(t, ws.RootDir, "repack", "-a", "-d", "-q")

		before, err := newEffectSnapshot(t.Context(), ws.RootDir, effectOptions(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		defer before.close()

		objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
		matches, err := filepath.Glob(filepath.Join(objects, "pack", "pack-*.idx"))
		if err != nil || len(matches) == 0 {
			t.Fatalf("no pack index found: %v %v", matches, err)
		}
		if err := os.Chmod(matches[0], 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(matches[0], []byte("corrupt"), 0600); err != nil {
			t.Fatal(err)
		}

		// Empirical control: truncated .idx makes cat-file -e exit 1, so only
		// the strict fsck check inside verifyAbsentTarget prevents misclassification.
		reader := &effectGraphReader{snapshot: before, expectedRoot: ws.RootDir, expectedCommon: ws.ManagedIdentity.RepositoryCommonDir}
		_, closureErr := reader.targetClosure(t.Context(), ws.RootDir, effectDigest("https://example.invalid/private-secret"), commitOID, "sha1")
		if closureErr == nil {
			t.Fatal("targetClosure accepted truncated pack index")
		}
		var absent *EffectCommitTargetAbsentError
		if errors.As(closureErr, &absent) {
			t.Fatalf("truncated pack index was wrongly classified as EffectCommitTargetAbsentError: %v", closureErr)
		}
	})

	t.Run("present_object_rev_list_failure", func(t *testing.T) {
		// Isolates the cat-file -e check: rev-list exits 128 on a present commit
		// in an intact store where fsck exits 0 and identity is unchanged.
		armed := filepath.Join(t.TempDir(), "armed")
		extra := "case \" $* \" in\n" +
			"  *\" rev-list \"*)\n" +
			"    if [ -f " + effectShellQuote(armed) + " ]; then\n" +
			"      printf 'fatal: simulated rev-list error\\n' >&2\n" +
			"      exit 128\n" +
			"    fi\n" +
			"    ;;\n" +
			"esac\n"
		_, ws, _, _, _, _ := hostedRemoteEffectFixture(t, extra)
		presentOID := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")

		before, err := newEffectSnapshot(t.Context(), ws.RootDir, effectOptions(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		defer before.close()

		if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
		reader := &effectGraphReader{snapshot: before, expectedRoot: ws.RootDir, expectedCommon: ws.ManagedIdentity.RepositoryCommonDir}
		_, closureErr := reader.targetClosure(t.Context(), ws.RootDir, effectDigest("https://example.invalid/private-secret"), presentOID, "sha1")
		if closureErr == nil {
			t.Fatal("targetClosure succeeded despite rev-list failure")
		}
		var absent *EffectCommitTargetAbsentError
		if errors.As(closureErr, &absent) {
			t.Fatalf("present object was wrongly classified as EffectCommitTargetAbsentError: %v", closureErr)
		}
	})

	t.Run("identity_changes_during_absence_probe", func(t *testing.T) {
		// Isolates the post-probe identity re-check: cat-file -e exits 1 and fsck
		// exits 0, but objects/info/alternates mutates during fsck so the final
		// identity differs from the initial identity.
		_, altRepo, _ := worktreeCharacterizationRepo(t)
		altObjects, err := filepath.EvalSymlinks(filepath.Join(altRepo, ".git", "objects"))
		if err != nil {
			t.Fatal(err)
		}
		armed := filepath.Join(t.TempDir(), "armed")
		altFileMarker := filepath.Join(t.TempDir(), "altfile.path")
		extra := "case \" $* \" in\n" +
			"  *\" fsck \"*)\n" +
			"    if [ -f " + effectShellQuote(armed) + " ]; then\n" +
			"      target_alt=$(cat " + effectShellQuote(altFileMarker) + ")\n" +
			"      mkdir -p \"$(dirname \"$target_alt\")\"\n" +
			"      printf '%s\\n' " + effectShellQuote(altObjects) + " > \"$target_alt\"\n" +
			"      rm -f " + effectShellQuote(armed) + "\n" +
			"    fi\n" +
			"    ;;\n" +
			"esac\n"
		_, ws, remote, _, _, _ := hostedRemoteEffectFixture(t, extra)
		managedCommit(t, remote, "absent-during-id-change")
		missingOID := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")

		before, err := newEffectSnapshot(t.Context(), ws.RootDir, effectOptions(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		defer before.close()

		objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
		if err := os.WriteFile(altFileMarker, []byte(filepath.Join(objects, "info", "alternates")), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
		reader := &effectGraphReader{snapshot: before, expectedRoot: ws.RootDir, expectedCommon: ws.ManagedIdentity.RepositoryCommonDir}
		_, closureErr := reader.targetClosure(t.Context(), ws.RootDir, effectDigest("https://example.invalid/private-secret"), missingOID, "sha1")
		if closureErr == nil {
			t.Fatal("targetClosure succeeded on absent commit")
		}
		var absent *EffectCommitTargetAbsentError
		if errors.As(closureErr, &absent) {
			t.Fatalf("absence probe classified commit_target_absent despite identity change: %v", closureErr)
		}
	})
}

// TestCommitTargetAbsentNotClassifiedWhenStoreMoved proves that if the object
// store moves (here, a real `git repack -a -d`) during the absence probe while
// `cat-file -e` exits 1, strict `fsck` passes, and repository identity is
// unchanged, the target is NOT classified as commit_target_absent and remains
// plain attribution_unavailable.
func TestCommitTargetAbsentNotClassifiedWhenStoreMoved(t *testing.T) {
	t.Run("target_closure_repack_during_absence_probe", func(t *testing.T) {
		armed := filepath.Join(t.TempDir(), "armed")
		targetMarker := filepath.Join(t.TempDir(), "target.path")
		extra := "case \" $* \" in\n" +
			"  *\" cat-file -e \"*)\n" +
			"    if [ -f " + effectShellQuote(armed) + " ]; then\n" +
			"      repo=$(cat " + effectShellQuote(targetMarker) + ")\n" +
			"      \"$real\" -C \"$repo\" repack -a -d -q || exit 2\n" +
			"      rm -f " + effectShellQuote(armed) + "\n" +
			"    fi\n" +
			"    ;;\n" +
			"esac\n"
		_, ws, remote, _, _, _ := hostedRemoteEffectFixture(t, extra)
		managedCommit(t, ws.RootDir, "loose-before-repack")
		managedCommit(t, remote, "hosted-absent-during-repack")
		missingOID := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")

		before, err := newEffectSnapshot(t.Context(), ws.RootDir, effectOptions(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		defer before.close()

		if err := os.WriteFile(targetMarker, []byte(ws.RootDir), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
		reader := &effectGraphReader{snapshot: before, expectedRoot: ws.RootDir, expectedCommon: ws.ManagedIdentity.RepositoryCommonDir}
		_, closureErr := reader.targetClosure(t.Context(), ws.RootDir, effectDigest("https://example.invalid/private-secret"), missingOID, "sha1")
		if _, statErr := os.Stat(armed); !os.IsNotExist(statErr) {
			t.Fatalf("repack witness did not fire during cat-file -e: statErr=%v", statErr)
		}
		if closureErr == nil {
			t.Fatal("targetClosure succeeded on absent commit")
		}
		var absent *EffectCommitTargetAbsentError
		if errors.As(closureErr, &absent) {
			t.Fatalf("absence probe classified commit_target_absent despite object-store movement: %v", closureErr)
		}
	})

	t.Run("end_to_end_repack_during_absence_probe", func(t *testing.T) {
		armed := filepath.Join(t.TempDir(), "armed")
		targetMarker := filepath.Join(t.TempDir(), "target.path")
		extra := "case \" $* \" in\n" +
			"  *\" cat-file -e \"*)\n" +
			"    if [ -f " + effectShellQuote(armed) + " ]; then\n" +
			"      repo=$(cat " + effectShellQuote(targetMarker) + ")\n" +
			"      \"$real\" -C \"$repo\" repack -a -d -q || exit 2\n" +
			"      rm -f " + effectShellQuote(armed) + "\n" +
			"    fi\n" +
			"    ;;\n" +
			"esac\n"
		_, ws, remote, _, publishAdvertisement, _ := hostedRemoteEffectFixture(t, extra)
		if err := os.WriteFile(targetMarker, []byte(ws.RootDir), 0600); err != nil {
			t.Fatal(err)
		}

		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			// Local loose commit so repack -a -d during verifyAbsentTarget moves objects.
			managedCommit(t, w.RootDir, "local-loose-for-repack")
			managedCommit(t, remote, "hosted-absent-end-to-end")
			publishAdvertisement()
			if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
				t.Fatal(err)
			}
			return gate.StageOutput{Data: "must not escape"}, nil
		}}

		out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		if _, statErr := os.Stat(armed); !os.IsNotExist(statErr) {
			t.Fatalf("repack witness did not fire during cat-file -e: statErr=%v", statErr)
		}
		var recovery *ExternalEffectRecoveryError
		if !errors.As(err, &recovery) || out.Data != nil {
			t.Fatalf("want ExternalEffectRecoveryError, got out=%+v err=%v", out, err)
		}
		if recovery.Evidence.Reason != "attribution_unavailable" {
			t.Fatalf("Reason = %q, want attribution_unavailable", recovery.Evidence.Reason)
		}
		if recovery.Evidence.ErrorClass != "" {
			t.Fatalf("ErrorClass = %q, want empty (plain attribution_unavailable) when store moved during absence probe: %v", recovery.Evidence.ErrorClass, err)
		}
		if recovery.Evidence.UnknownChanges != 1 {
			t.Fatalf("UnknownChanges = %d, want 1", recovery.Evidence.UnknownChanges)
		}
		var absent *EffectCommitTargetAbsentError
		if errors.As(err, &absent) {
			t.Fatalf("end-to-end recovery wrapped EffectCommitTargetAbsentError despite store movement: %v", err)
		}
	})
}
