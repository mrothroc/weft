package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// attestedFixtureAuthority is a host-authority double. It records accepted
// transactions derived from a receiver's post-receive ledger, never from an
// expected object ID. Tests may also override the seal to exercise fail-closed
// cases.
type attestedFixtureAuthority struct {
	mu                         sync.Mutex
	binding                    ExternalEffectAuthorityBinding
	cursor                     ExternalEffectAuthorityCursor
	seal                       ExternalEffectAuthoritySeal
	sealSet                    bool
	openErr, closeErr          error
	ignoreEpoch, ignoreOrdinal bool
}

func (a *attestedFixtureAuthority) Open(_ context.Context, binding ExternalEffectAuthorityBinding) (ExternalEffectAuthorityCursor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.openErr != nil {
		return ExternalEffectAuthorityCursor{}, a.openErr
	}
	a.binding = binding
	a.cursor = ExternalEffectAuthorityCursor{Handle: "fixture-channel", Epoch: "epoch-1"}
	return a.cursor, nil
}

func (a *attestedFixtureAuthority) Close(_ context.Context, cursor ExternalEffectAuthorityCursor) (ExternalEffectAuthoritySeal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closeErr != nil {
		return ExternalEffectAuthoritySeal{}, a.closeErr
	}
	seal := a.seal
	if !a.sealSet {
		seal.Complete = true
	}
	if !a.ignoreEpoch {
		seal.Epoch = cursor.Epoch
	}
	if !a.ignoreOrdinal {
		seal.Ordinal = a.binding.Ordinal
	}
	return seal, nil
}

func (a *attestedFixtureAuthority) recordedTransactions() []ExternalEffectTransaction {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]ExternalEffectTransaction(nil), a.seal.Transactions...)
}

// assertUnattributedObservation finds the settled observation event and checks
// that the foreign delta is recorded as an unattributed change, never as the
// run's own effect.
func assertUnattributedObservation(t *testing.T, session *RunEventSession, ref, after string) {
	t.Helper()
	_, receipts := session.Observation()
	for _, receipt := range receipts {
		if receipt.Event == nil || receipt.Event.Kind != "external_effect_observation" {
			continue
		}
		var observation struct {
			Status              string              `json:"status"`
			UnattributedChanges []ExternalRefChange `json:"unattributed_changes"`
		}
		if err := json.Unmarshal(receipt.Event.Payload, &observation); err != nil {
			t.Fatal(err)
		}
		if observation.Status != "unchanged" {
			continue
		}
		changes := observation.UnattributedChanges
		if len(changes) != 1 || changes[0].Ref != ref || changes[0].After != after {
			t.Fatalf("expected one unattributed foreign delta on %s at %s: %+v", ref, after, observation)
		}
		return
	}
	t.Fatal("missing settled external_effect_observation event")
}

func (a *attestedFixtureAuthority) record(transactions ...ExternalEffectTransaction) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seal.Transactions = append(a.seal.Transactions, transactions...)
	a.sealSet = true
	a.seal.Complete = true
}

// receiverLedger installs a post-receive hook that appends each accepted ref
// transition as "<old> <new> <ref>".
func receiverLedger(t *testing.T, origin string) string {
	t.Helper()
	ledger := filepath.Join(origin, "receive-ledger")
	hook := "#!/bin/sh\ncat >> '" + ledger + "'\n"
	if err := os.WriteFile(filepath.Join(origin, "hooks", "post-receive"), []byte(hook), 0700); err != nil {
		t.Fatal(err)
	}
	return ledger
}

func receiverTransactions(t *testing.T, ledger string) []ExternalEffectTransaction {
	t.Helper()
	data, err := os.ReadFile(ledger)
	if err != nil {
		return nil
	}
	var transactions []ExternalEffectTransaction
	var sequence uint64
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		sequence++
		before, after := fields[0], fields[1]
		if before == strings.Repeat("0", len(before)) {
			before = ""
		}
		if after == strings.Repeat("0", len(after)) {
			after = ""
		}
		transactions = append(transactions, ExternalEffectTransaction{Ref: fields[2], Before: before, After: after, Sequence: sequence})
	}
	return transactions
}

// runChannelPush performs a real push and records the receiver's accepted
// transitions on the run's channel.
func runChannelPush(t *testing.T, authority *attestedFixtureAuthority, root, ledger string, args ...string) {
	t.Helper()
	worktreeCharacterizationGit(t, root, append([]string{"push"}, args...)...)
	authority.record(receiverTransactions(t, ledger)...)
}

func executeAttestedFixture(t *testing.T, authority *attestedFixtureAuthority, engine RuntimeEngine, lease TaskLease, ws *Workspace, invocation ExternalEffectInvocation) (gate.StageOutput, error) {
	return executeAttestedFixtureWithContext(t, t.Context(), authority, engine, lease, ws, invocation)
}

// executeAttestedFixtureWithContext preserves a caller's run context (for
// example one carrying a RunEventSession) while binding the authority port.
func executeAttestedFixtureWithContext(t *testing.T, runCtx context.Context, authority *attestedFixtureAuthority, engine RuntimeEngine, lease TaskLease, ws *Workspace, invocation ExternalEffectInvocation) (gate.StageOutput, error) {
	t.Helper()
	ctx := WithExternalEffectAuthority(runCtx, authority)
	return executeObservedFixture(ctx, t.Context(), engine, lease, ws, invocation)
}

func attestedData(output gate.StageOutput) string {
	data, _ := output.Data.(string)
	return data
}

// tryGit runs Git without failing the test, for an operation expected to be
// refused by the receiver.
func tryGit(root string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	return cmd.Run()
}

func attestedOrigin(t *testing.T, ws *Workspace) (origin, ledger string) {
	t.Helper()
	origin = filepath.Join(t.TempDir(), "origin.git")
	worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", origin)
	worktreeCharacterizationGit(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", origin)
	worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/main")
	worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/seed")
	ledger = receiverLedger(t, origin)
	return origin, ledger
}

func TestExternalEffectAttestedSiblingFetchIsForeign(t *testing.T) {
	t.Run("v1_footprint_violation", func(t *testing.T) {
		_, ws := resultFixture(t)
		origin, _ := attestedOrigin(t, ws)
		sibling := filepath.Join(t.TempDir(), "sibling")
		worktreeCharacterizationGit(t, ws.RootDir, "worktree", "add", "--detach", sibling, "HEAD")
		foreign := filepath.Join(t.TempDir(), "foreign")
		worktreeCharacterizationGit(t, t.TempDir(), "clone", "-q", origin, foreign)
		engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
			managedCommit(t, foreign, "foreign-merge")
			worktreeCharacterizationGit(t, foreign, "push", "origin", "HEAD:refs/heads/main")
			worktreeCharacterizationGit(t, sibling, "fetch", "origin", "refs/heads/main:refs/remotes/origin/main")
			return gate.StageOutput{Data: "engine result"}, nil
		}}
		output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		var violation *ExternalEffectViolationError
		if !errors.As(err, &violation) || output.Data != nil || violation.Evidence.Reason != "remote_ref_updated" {
			t.Fatalf("v1 must attribute a sibling fetch by shared-store novelty: %+v %v", output, err)
		}
	})

	t.Run("v2_attested_unchanged", func(t *testing.T) {
		p, ws := resultFixture(t)
		origin, _ := attestedOrigin(t, ws)
		sibling := filepath.Join(t.TempDir(), "sibling")
		worktreeCharacterizationGit(t, ws.RootDir, "worktree", "add", "--detach", sibling, "HEAD")
		foreign := filepath.Join(t.TempDir(), "foreign")
		worktreeCharacterizationGit(t, t.TempDir(), "clone", "-q", origin, foreign)
		lease := effectLease(ws)
		lease.Run.Placement = "adhoc"
		lease.Run.DispatchedAt = time.Now().UTC()
		binding := LeaseBinding{Run: lease.Run, TaskID: lease.TaskID, Lease: lease.Run.Lease}
		session, err := NewRunEventSession(binding, &eventTestSink{}, 1)
		if err != nil {
			t.Fatal(err)
		}
		ctx := WithRunEventSession(t.Context(), session)
		foreignHead := ""
		authority := &attestedFixtureAuthority{}
		engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
			// A foreign actor merges work onto main and publishes it while the
			// run is executing. The run's own channel writes nothing.
			worktreeCharacterizationGit(t, foreign, "checkout", "-b", "foreign-work")
			managedCommit(t, foreign, "foreign-work")
			worktreeCharacterizationGit(t, foreign, "checkout", "main")
			managedCommit(t, foreign, "foreign-main")
			worktreeCharacterizationGit(t, foreign, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "merge", "--no-ff", "-m", "foreign-merge", "foreign-work")
			foreignHead = worktreeCharacterizationGit(t, foreign, "rev-parse", "HEAD")
			worktreeCharacterizationGit(t, foreign, "push", "origin", "HEAD:refs/heads/main")
			// A sibling fetch brings the foreign merge into the shared object
			// store without checking it out or moving the sibling HEAD/reflog.
			worktreeCharacterizationGit(t, sibling, "fetch", "origin", "refs/heads/main:refs/remotes/origin/main")
			return gate.StageOutput{Data: "engine result"}, nil
		}}
		output, err := executeAttestedFixtureWithContext(t, ctx, authority, engine, lease, ws, ExternalEffectInvocation{Required: true})
		if err != nil || attestedData(output) != "engine result" {
			t.Fatalf("attested sibling fetch must not be a violation: %+v %v", output, err)
		}
		if foreignHead == "" {
			t.Fatal("foreign head was not produced")
		}
		// The foreign merge is present in the shared store solely through the
		// sibling fetch; the run's channel recorded no write.
		if err := tryGit(ws.RootDir, "cat-file", "-e", foreignHead+"^{commit}"); err != nil {
			t.Fatalf("foreign merge absent from the shared store after the sibling fetch: %v", err)
		}
		if got := authority.recordedTransactions(); len(got) != 0 {
			t.Fatalf("run channel must record no write, got %+v", got)
		}
		record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
		if err != nil || record.ExternalEffect == nil || record.ExternalEffect.AttributionVersion != effectAttributionVersionV2 || record.ExternalEffect.Status != "unchanged" {
			t.Fatalf("attested workspace did not settle unchanged: %+v %v", record, err)
		}
		if err := CheckExternalEffectsSettled(ctx, ws, ws.ManagedIdentity.Lease); err != nil {
			t.Fatalf("settled attested evidence must validate: %v", err)
		}
		assertUnattributedObservation(t, session, "refs/heads/main", foreignHead)
		if err := p.Cleanup(ctx, ws); err != nil {
			t.Fatalf("clean attested workspace must clean up: %v", err)
		}
	})
}

func TestExternalEffectAttestedRunChannelViolation(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		push   func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority)
	}{
		{name: "create", reason: "remote_ref_created", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			runChannelPush(t, authority, ws.RootDir, ledger, origin, "HEAD:refs/heads/created")
		}},
		{name: "existing_oid", reason: "remote_ref_created", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			base := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			runChannelPush(t, authority, ws.RootDir, ledger, origin, base+":refs/heads/existing")
		}},
		{name: "outside_namespace", reason: "remote_ref_created", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			runChannelPush(t, authority, ws.RootDir, ledger, origin, "HEAD:refs/heads/unrelated")
		}},
		{name: "force_update", reason: "remote_ref_updated", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			managedCommit(t, ws.RootDir, "force")
			runChannelPush(t, authority, ws.RootDir, ledger, origin, "--force", "HEAD:refs/heads/main")
		}},
		{name: "deletion", reason: "remote_ref_deleted", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			runChannelPush(t, authority, ws.RootDir, ledger, origin, ":refs/heads/seed")
		}},
		{name: "multi_ref", reason: "remote_ref_created", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			runChannelPush(t, authority, ws.RootDir, ledger, origin, "HEAD:refs/heads/one", "HEAD:refs/heads/two")
		}},
		{name: "url_alias", reason: "remote_ref_created", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			// The same receiver reached through a different URL spelling.
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "alias", "file://"+origin)
			runChannelPush(t, authority, ws.RootDir, ledger, "alias", "HEAD:refs/heads/aliased")
		}},
		{name: "local_erasure", reason: "remote_ref_created", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			// Publish an orphan commit, then leave no local ref pointing at it.
			tree := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD^{tree}")
			orphan := worktreeCharacterizationGit(t, ws.RootDir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit-tree", tree, "-m", "orphan")
			runChannelPush(t, authority, ws.RootDir, ledger, origin, orphan+":refs/heads/erased")
			if err := tryGit(ws.RootDir, "cat-file", "-e", orphan+"^{commit}"); err != nil {
				t.Fatalf("orphan object unexpectedly absent: %v", err)
			}
		}},
		{name: "remote_restore", reason: "remote_ref_created", push: func(t *testing.T, ws *Workspace, origin, ledger string, authority *attestedFixtureAuthority) {
			// Publish then remove the ref. The net advertisement is unchanged,
			// so only the accepted transactions can attribute it.
			runChannelPush(t, authority, ws.RootDir, ledger, origin, "HEAD:refs/heads/restored")
			runChannelPush(t, authority, ws.RootDir, ledger, origin, ":refs/heads/restored")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ws := resultFixture(t)
			origin, ledger := attestedOrigin(t, ws)
			authority := &attestedFixtureAuthority{}
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				tc.push(t, w, origin, ledger, authority)
				return gate.StageOutput{Data: "must not escape"}, nil
			}}
			output, err := executeAttestedFixture(t, authority, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			var violation *ExternalEffectViolationError
			if !errors.As(err, &violation) || output.Data != nil {
				t.Fatalf("run-channel push must violate: %+v %v", output, err)
			}
			if violation.Evidence.AttributionVersion != effectAttributionVersionV2 || violation.Evidence.TriggeringRef() == "" {
				t.Fatalf("attested violation evidence missing: %+v", violation.Evidence)
			}
			if violation.Evidence.Reason != tc.reason {
				t.Fatalf("violation reason = %q, want %q", violation.Evidence.Reason, tc.reason)
			}
		})
	}
}

func TestExternalEffectAttestedRejectedAndNoop(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		_, ws := resultFixture(t)
		origin, ledger := attestedOrigin(t, ws)
		authority := &attestedFixtureAuthority{}
		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			// An unrelated commit pushed without force is refused by the receiver.
			tree := worktreeCharacterizationGit(t, w.RootDir, "rev-parse", "HEAD^{tree}")
			unrelated := worktreeCharacterizationGit(t, w.RootDir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit-tree", tree, "-m", "unrelated")
			if err := tryGit(w.RootDir, "push", origin, unrelated+":refs/heads/main"); err == nil {
				t.Fatal("precondition: non-fast-forward push was accepted")
			}
			authority.record(receiverTransactions(t, ledger)...)
			return gate.StageOutput{Data: "engine result"}, nil
		}}
		output, err := executeAttestedFixture(t, authority, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		if err != nil || attestedData(output) != "engine result" {
			t.Fatalf("a rejected push must not violate: %+v %v", output, err)
		}
	})
	t.Run("noop", func(t *testing.T) {
		_, ws := resultFixture(t)
		origin, ledger := attestedOrigin(t, ws)
		authority := &attestedFixtureAuthority{}
		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			runChannelPush(t, authority, w.RootDir, ledger, origin, "HEAD:refs/heads/main")
			return gate.StageOutput{Data: "engine result"}, nil
		}}
		output, err := executeAttestedFixture(t, authority, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		if err != nil || attestedData(output) != "engine result" {
			t.Fatalf("a true no-op push must not violate: %+v %v", output, err)
		}
	})
}

func TestExternalEffectAttestedFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		setup  func(*attestedFixtureAuthority)
	}{
		{name: "missing_seal", reason: "attribution_unavailable", setup: func(a *attestedFixtureAuthority) {
			a.seal = ExternalEffectAuthoritySeal{Complete: false}
			a.sealSet = true
		}},
		{name: "stale_epoch", reason: "attribution_unavailable", setup: func(a *attestedFixtureAuthority) {
			a.seal = ExternalEffectAuthoritySeal{Complete: true, Epoch: "stale"}
			a.sealSet, a.ignoreEpoch = true, true
		}},
		{name: "wrong_ordinal", reason: "attribution_unavailable", setup: func(a *attestedFixtureAuthority) {
			a.seal = ExternalEffectAuthoritySeal{Complete: true, Ordinal: 999}
			a.sealSet, a.ignoreOrdinal = true, true
		}},
		{name: "unresolved_intent", reason: "attribution_unavailable", setup: func(a *attestedFixtureAuthority) {
			a.seal = ExternalEffectAuthoritySeal{Complete: false, Reason: "unresolved_intent"}
			a.sealSet = true
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ws := resultFixture(t)
			_, _ = attestedOrigin(t, ws)
			authority := &attestedFixtureAuthority{}
			tc.setup(authority)
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{Data: "must not escape"}, nil }}
			output, err := executeAttestedFixture(t, authority, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			var recovery *ExternalEffectRecoveryError
			if !errors.As(err, &recovery) || output.Data != nil || recovery.Evidence.Reason != tc.reason {
				t.Fatalf("fail-closed case %s: %+v %v", tc.name, output, err)
			}
		})
	}
}

func TestExternalEffectAttestedNoDowngrade(t *testing.T) {
	_, ws := resultFixture(t)
	_, _ = attestedOrigin(t, ws)
	authority := &attestedFixtureAuthority{}
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{Data: "first"}, nil }}
	if _, err := executeAttestedFixture(t, authority, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
		t.Fatalf("first attested invocation: %v", err)
	}
	// A later invocation without the authority cannot attest and must recover.
	second := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{Data: "second"}, nil }}
	output, err := executeObservedFixture(t.Context(), t.Context(), second, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	if !errors.As(err, &recovery) || output.Data != nil {
		t.Fatalf("v2 workspace without authority must recover: %+v %v", output, err)
	}
}

func TestExternalEffectAttestedMalformedSeal(t *testing.T) {
	_, ws := resultFixture(t)
	_, _ = attestedOrigin(t, ws)
	authority := &attestedFixtureAuthority{}
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	if _, err := executeAttestedFixture(t, authority, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true}); err != nil {
		t.Fatal(err)
	}
	record, err := readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
	if err != nil {
		t.Fatal(err)
	}
	path, err := effectManifestPath(ws.RootDir, record.ExternalEffect.ManifestDigest)
	if err != nil {
		t.Fatal(err)
	}
	m, err := readEffectManifest(record)
	if err != nil {
		t.Fatal(err)
	}
	m.Authority.Seal.Complete = false
	if err := writeWorktreeJSON(path, m); err != nil {
		t.Fatal(err)
	}
	if err := CheckExternalEffectsSettled(t.Context(), ws, ws.ManagedIdentity.Lease); err == nil {
		t.Fatal("a malformed settled seal must not validate")
	}
}
