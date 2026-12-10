package executor

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
)

// newFleetRunProbe builds a flat runner input whose Git transfer inputs come
// only from the lease: the provisioner is constructed with configuration alone.
func newFleetRunProbe(t *testing.T, beforeAdapter ...func(*testing.T)) (TaskLease, *flatProbeProvisioner, *flatProbeSource, fleetGitFixture) {
	t.Helper()
	f := newFleetGitFixture(t)
	for _, hook := range beforeAdapter {
		hook(t)
	}
	provider, err := NewFleetGitWorktreeProvisioner(filepath.Join(t.TempDir(), "workspaces"), f.config)
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := provider.ScopeManagedLease(f.binding.Lease, time.Second, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	descriptor := f.descriptor
	lease := TaskLease{
		TaskID: "fleet-probe", LeaseToken: f.binding.Lease.Token, LeaseGeneration: f.binding.Lease.Generation,
		RequiredEngine: "fixture", TaskSpec: []byte(`{}`), Run: f.binding, FleetGit: &descriptor,
		Contract: TaskContract{GateNames: []string{"inspect"}, RevisionBudget: 1},
	}
	probe := &flatProbeProvisioner{LeaseWorkspaceProvisioner: scoped}
	t.Cleanup(func() {
		if probe.allocated != nil {
			_ = scoped.Cleanup(t.Context(), probe.allocated)
		}
	})
	return lease, probe, &flatProbeSource{}, f
}

func committingFleetEngine(t *testing.T, head *string) *flatProbeEngine {
	return &flatProbeEngine{run: func(ws *Workspace, call int) (gate.StageOutput, error) {
		managedCommit(t, ws.RootDir, "fleet-delivery-"+strconv.Itoa(call))
		*head = gitfixture.Run(t, ws.RootDir, "rev-parse", "HEAD")
		return gate.StageOutput{Data: "fleet delivery"}, nil
	}}
}

func TestProvisionOptsFromLeaseCarriesFleetGit(t *testing.T) {
	descriptor := fleetGitTestDescriptor(strings.Repeat("a", 40))
	lease := TaskLease{Run: fleetGitTestBinding(), FleetGit: &descriptor}
	opts := ProvisionOptsFromLease(lease)
	if opts.FleetGit == nil || *opts.FleetGit != descriptor || !opts.Run.Equal(lease.Run) {
		t.Fatalf("projection dropped fleet inputs: fleet=%+v run=%+v", opts.FleetGit, opts.Run)
	}
	descriptor.ResultRef = "refs/heads/changed"
	if opts.FleetGit.ResultRef == descriptor.ResultRef {
		t.Fatal("projection aliases the lease descriptor")
	}
	if got := ProvisionOptsFromLease(TaskLease{}); got.FleetGit != nil {
		t.Fatalf("nonfleet lease projected fleet inputs: %+v", got.FleetGit)
	}
}

func TestFleetGitProvisionRequiresLeaseInputs(t *testing.T) {
	lease, p, _, f := newFleetRunProbe(t)
	opts := ProvisionOptsFromLease(lease)
	opts.TaskID = lease.TaskID
	opts.Mode = ModeWorktree

	missing := opts
	missing.FleetGit = nil
	// Each mismatch keeps a descriptor that is self-consistent for its own run,
	// so only the acquisition check can refuse it.
	otherRun := opts
	otherRun.Run.RunID = "other-run"
	otherRunDescriptor := *opts.FleetGit
	otherRunDescriptor.ResultRef = "refs/heads/weft/results/other-run/attempt-2-g9"
	otherRun.FleetGit = &otherRunDescriptor
	otherLease := opts
	otherLease.Run.Lease.Token = "other-grant"
	wrongRef := opts
	descriptor := *opts.FleetGit
	descriptor.ResultRef = "refs/heads/main"
	wrongRef.FleetGit = &descriptor
	for name, input := range map[string]ProvisionOpts{"missing": missing, "other-run": otherRun, "other-lease": otherLease, "unreserved-ref": wrongRef} {
		if ws, err := p.Provision(t.Context(), input); err == nil {
			_ = p.Cleanup(t.Context(), ws)
			t.Errorf("%s fleet inputs admitted", name)
		}
	}
	if entries, _ := os.ReadDir(f.config.CacheRoot); len(entries) != 0 {
		t.Fatalf("refused fleet inputs reached the transfer cache: %d entries", len(entries))
	}
	ws, err := p.Provision(t.Context(), opts)
	if err != nil {
		t.Fatalf("lease fleet inputs refused: %v", err)
	}
	if got := gitfixture.Run(t, ws.RootDir, "rev-parse", "HEAD"); got != f.descriptor.BaseOID {
		t.Fatalf("fleet worktree HEAD=%s want base %s", got, f.descriptor.BaseOID)
	}
}

func TestRunnerRuntimeFleetPublishesResult(t *testing.T) {
	lease, p, source, f := newFleetRunProbe(t)
	var head string
	rt := NewRunnerRuntime(lease, p, committingFleetEngine(t, &head), flatProbeGates{flatProbeAccept}, source)
	err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
	if err != nil || len(source.results) != 1 || source.fails != 0 || source.escalations != 0 {
		t.Fatalf("fleet run did not complete once: err=%v completes=%d fails=%v escalations=%d", err, len(source.results), source.failReasons, source.escalations)
	}
	got := source.results[0]
	want := FleetGitResultRef{RepositoryID: "project", ResultEndpointID: "results", Ref: f.descriptor.ResultRef, HeadOID: head, BaseOID: f.descriptor.BaseOID}
	if got.FleetResult == nil || *got.FleetResult != want {
		t.Fatalf("Complete fleet result=%+v want %+v", got.FleetResult, want)
	}
	if got.WorkspaceResultRef == nil || got.WorkspaceResultRef.HeadCommit != head {
		t.Fatalf("Complete lost the local result reference: %+v", got.WorkspaceResultRef)
	}
	if remote := gitfixture.Run(t, f.results, "rev-parse", f.descriptor.ResultRef); remote != head {
		t.Fatalf("result endpoint ref=%s want %s", remote, head)
	}
	if refs := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname)"); refs != f.descriptor.ResultRef {
		t.Fatalf("publication wrote other refs: %q", refs)
	}
}

func TestRunnerRuntimeFleetPublicationRefusalFails(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		setup      func(*testing.T, fleetGitFixture)
	}{
		{"result ref exists", FleetGitResultRefRefused, func(t *testing.T, f fleetGitFixture) {
			gitfixture.Run(t, f.checkout, "push", f.results, f.descriptor.BaseOID+":"+f.descriptor.ResultRef)
		}},
		{"result endpoint absent", FleetGitVerifyFailed, func(t *testing.T, f fleetGitFixture) {
			if err := os.RemoveAll(f.results); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease, p, source, f := newFleetRunProbe(t)
			var head string
			engine := committingFleetEngine(t, &head)
			gates := flatProbeGates{run: func() (*gate.RunResult, error) {
				tc.setup(t, f)
				return flatProbeAccept()
			}}
			rt := NewRunnerRuntime(lease, p, engine, gates, source)
			ctx := withFleetPublicationDrain(t, withEffectFixtureGrant(t.Context(), lease), true)
			err := rt.Run(ctx)
			var handled *HandledRunError
			if len(source.results) != 0 || source.fails != 1 || source.escalations != 0 || !errors.As(err, &handled) {
				t.Fatalf("definite publication failure: completes=%d fails=%v escalations=%d err=%v", len(source.results), source.failReasons, source.escalations, err)
			}
			if !strings.HasPrefix(source.failReasons[0], tc.code+": ") {
				t.Fatalf("Fail reason=%q want typed %s", source.failReasons[0], tc.code)
			}
			var typed *FleetGitError
			if !errors.As(err, &typed) || typed.Code != tc.code {
				t.Fatalf("accepted Fail lost its typed cause: %v", err)
			}
			if _, statErr := os.Stat(p.allocated.RootDir); !os.IsNotExist(statErr) {
				t.Fatalf("definite Fail did not release the workspace: %v", statErr)
			}
		})
	}
}

// A push the remote may have applied is never reported. The run retains its
// workspace for reconciliation instead of reporting Fail or Complete.
func TestRunnerRuntimeFleetPublicationUnconfirmedRetains(t *testing.T) {
	lease, p, source, f := newFleetRunProbe(t, installFleetGitPushThenExit)
	var head string
	rt := NewRunnerRuntime(lease, p, committingFleetEngine(t, &head), flatProbeGates{flatProbeAccept}, source)
	err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
	var recovery *WorkspaceResultRecoveryError
	if len(source.results) != 0 || source.fails != 0 || source.escalations != 0 || !errors.As(err, &recovery) {
		t.Fatalf("unconfirmed publication reported: completes=%d fails=%v escalations=%d err=%v", len(source.results), source.failReasons, source.escalations, err)
	}
	var typed *FleetGitError
	if !errors.As(err, &typed) || typed.Code != FleetGitPushUnconfirmed {
		t.Fatalf("retention lost the unconfirmed cause: %v", err)
	}
	if p.cleanupCalls != 0 {
		t.Fatalf("unconfirmed publication crossed the retention barrier: cleanup=%d", p.cleanupCalls)
	}
	if _, statErr := os.Stat(p.allocated.RootDir); statErr != nil {
		t.Fatalf("unconfirmed publication lost the workspace: %v", statErr)
	}
	if remote := gitfixture.Run(t, f.results, "rev-parse", f.descriptor.ResultRef); remote != head {
		t.Fatalf("fixture did not apply the push: %s", remote)
	}
}

// installFleetGitPushThenExit applies a real push and then reports failure, so
// the remote holds the ref while the adapter has no success receipt.
func installFleetGitPushThenExit(t *testing.T) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nfor arg do\n    [ \"$arg\" = push ] || continue\n    '" + git + "' \"$@\"\n    exit 1\ndone\nexec '" + git + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A run whose gate never passes must publish nothing.
func TestRunnerRuntimeFleetGateRejectionPublishesNothing(t *testing.T) {
	lease, p, source, f := newFleetRunProbe(t)
	var head string
	gateCalls := 0
	gates := flatProbeGates{run: func() (*gate.RunResult, error) {
		gateCalls++
		return &gate.RunResult{Accepted: false, Results: []gate.GateResult{{GateName: "inspect", Passed: false}}}, nil
	}}
	rt := NewRunnerRuntime(lease, p, committingFleetEngine(t, &head), gates, source)
	err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
	if gateCalls == 0 || len(source.results) != 0 || source.escalations+source.fails == 0 {
		t.Fatalf("gate rejection did not end without Complete: err=%v gates=%d completes=%d fails=%v escalations=%d", err, gateCalls, len(source.results), source.failReasons, source.escalations)
	}
	if refs := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname)"); refs != "" {
		t.Fatalf("gate-rejected run published %q", refs)
	}
}

// A fleet worker never completes a managed result that lacks its lease's Git
// binding, such as one rebuilt from a record on resume. It retains instead.
func TestPublishFleetResultRefusesUnboundFleetWorkspace(t *testing.T) {
	_, p, _, f := newFleetRunProbe(t)
	base := f.descriptor.BaseOID
	unbound := func() (*Workspace, *RunResult) {
		return &Workspace{RootDir: t.TempDir(), ManagedIdentity: &ManagedWorkspaceIdentity{BaseCommit: base}},
			&RunResult{WorkspaceResultRef: &WorkspaceResultRef{BaseCommit: base, HeadCommit: base}}
	}
	if !RequiresFleetPublication(p.LeaseWorkspaceProvisioner) {
		t.Fatal("fleet provisioner does not declare its publication requirement")
	}
	ws, result := unbound()
	err := PublishFleetResult(t.Context(), p.LeaseWorkspaceProvisioner, ws, result)
	var recovery *WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || !errors.Is(err, ErrFleetResultUnpublished) || result.FleetResult != nil {
		t.Fatalf("unbound fleet result was not retained: err=%v fleet=%+v", err, result.FleetResult)
	}
	if refs := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname)"); refs != "" {
		t.Fatalf("unbound result published %q", refs)
	}

	local, _, _ := managedWorktreeFixture(t)
	if RequiresFleetPublication(local) {
		t.Fatal("local managed provisioner claims fleet publication")
	}
	ws, result = unbound()
	if err := PublishFleetResult(t.Context(), local, ws, result); err != nil || result.FleetResult != nil {
		t.Fatalf("local managed result changed: err=%v fleet=%+v", err, result.FleetResult)
	}
}
