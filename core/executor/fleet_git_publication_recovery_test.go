package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfixture"
)

// Project just the fields this test needs from the allocation journal. This
// lets the test inspect the actual persisted bytes without a production stub.
type fleetPublicationRecordProbe struct {
	RetentionReason string `json:"fleet_retention_reason,omitempty"`
	Publication     *struct {
		Run           RunBinding         `json:"run"`
		Descriptor    FleetGitDescriptor `json:"descriptor"`
		HeadOID       string             `json:"head_oid"`
		BaseOID       string             `json:"base_oid"`
		Declared      *FleetGitResultRef `json:"declared_result,omitempty"`
		CreateReceipt bool               `json:"create_receipt,omitempty"`
	} `json:"fleet_publication,omitempty"`
}

func readFleetPublicationProbe(t *testing.T, path string) fleetPublicationRecordProbe {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record fleetPublicationRecordProbe
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestFleetPublicationIntentPrecedesTransport(t *testing.T) {
	dir := t.TempDir()
	pointer, snapshot := filepath.Join(dir, "record-path"), filepath.Join(dir, "before-push")
	preflight := filepath.Join(dir, "before-preflight")
	lease, p, source, f := newFleetRunProbe(t, func(t *testing.T) {
		git, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\ngit=" + strconv.Quote(git) + "\npointer=" + strconv.Quote(pointer) +
			"\npreflight=" + strconv.Quote(preflight) + "\nsnapshot=" + strconv.Quote(snapshot) + "\n" + `for arg do
    case "$arg" in
        --exit-code)
            # Only the adapter's exact-ref lookup uses --exit-code. Capture
            # the preflight once so verification cannot overwrite it.
            [ -f "$preflight" ] || /bin/cat "$(/bin/cat "$pointer")" > "$preflight" || exit 97
            ;;
        push)
            /bin/cat "$(/bin/cat "$pointer")" > "$snapshot" || exit 97
            "$git" "$@" >/dev/null || exit $?
            exit 1
            ;;
    esac
done
exec "$git" "$@"
`
		if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	})
	p.afterProvision = func(ws *Workspace) *Workspace {
		if err := os.WriteFile(pointer, []byte(fleetPublicationRecordPath(ws)), 0600); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	var head string
	rt := NewRunnerRuntime(lease, p, committingFleetEngine(t, &head), flatProbeGates{flatProbeAccept}, source)
	err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
	requireFleetGitError(t, err, FleetGitPushUnconfirmed, "push")
	if len(source.results)+source.fails+source.escalations != 0 {
		t.Fatalf("lost push reply produced a terminal report: %+v", source)
	}
	if got := gitfixture.Run(t, f.results, "rev-parse", f.descriptor.ResultRef); got != head {
		t.Fatalf("lost-reply fixture did not create the intended remote ref: %s", got)
	}
	for _, sample := range []struct{ name, path string }{
		{"at entry to the first result lookup", preflight},
		{"at entry to Git push", snapshot},
		{"after the lost reply", fleetPublicationRecordPath(p.allocated)},
	} {
		intent := readFleetPublicationProbe(t, sample.path).Publication
		if intent == nil {
			t.Errorf("%s: durable publication intent is missing", sample.name)
			continue
		}
		if !intent.Run.Equal(lease.Run) || intent.Descriptor != f.descriptor || intent.HeadOID != head || intent.BaseOID != f.descriptor.BaseOID {
			t.Errorf("%s: durable intent omitted or changed the acquisition, descriptor, head or base", sample.name)
		}
		if intent.CreateReceipt || intent.Declared != nil {
			t.Errorf("%s: publication without a create receipt was marked confirmed", sample.name)
		}
	}
}

func fleetPublicationRecordPath(ws *Workspace) string {
	return filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
}

type fleetTerminalProbe struct {
	*flatProbeSource
	onComplete func(RunResult) error
}

func (s *fleetTerminalProbe) Complete(ctx context.Context, token string, result RunResult) error {
	_ = s.flatProbeSource.Complete(ctx, token, result)
	return s.onComplete(result)
}

func TestFleetResultExternalEffectAccounting(t *testing.T) {
	t.Run("declared_output_and_confirmed_teardown", testFleetDeclaredOutputAndConfirmedTeardown)
	t.Run("engine_created_reserved_ref", testFleetEngineReservedRefIsViolation)
}

func testFleetDeclaredOutputAndConfirmedTeardown(t *testing.T) {
	lease, p, source, f := newFleetRunProbe(t)
	lease.Run.DispatchedAt = lease.Run.DispatchedAt.In(time.FixedZone("worker-utc", 0))
	var head string
	var before ExternalEffectRecord
	gates := flatProbeGates{run: func() (*gate.RunResult, error) {
		record, err := readWorktreeRecord(fleetPublicationRecordPath(p.allocated))
		if err != nil {
			t.Fatal(err)
		}
		before = *record.ExternalEffect
		if before.Status != "unchanged" || before.BaselineDigest != before.PostDigest {
			t.Fatalf("engine turn already contains a result publication: %+v", before)
		}
		if refs := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname)"); refs != "" {
			t.Fatalf("publication ran before the gate settled: %s", refs)
		}
		return flatProbeAccept()
	}}
	terminal := &fleetTerminalProbe{flatProbeSource: source, onComplete: func(result RunResult) error {
		record, err := readWorktreeRecord(fleetPublicationRecordPath(p.allocated))
		if err != nil {
			t.Fatal(err)
		}
		if record.ExternalEffect == nil || *record.ExternalEffect != before {
			t.Error("sanctioned push changed the settled engine observation")
		}
		if _, err := os.Stat(p.allocated.RootDir); err != nil {
			t.Errorf("worktree was removed before terminal acknowledgement: %v", err)
		}
		publication := readFleetPublicationProbe(t, fleetPublicationRecordPath(p.allocated)).Publication
		want := FleetGitResultRef{RepositoryID: f.descriptor.RepositoryID, ResultEndpointID: f.descriptor.ResultEndpointID, Ref: f.descriptor.ResultRef, HeadOID: head, BaseOID: f.descriptor.BaseOID}
		if publication == nil || publication.Declared == nil || *publication.Declared != want {
			t.Error("sanctioned push has no matching durable declared output at terminal delivery")
		}
		if result.FleetResult == nil || *result.FleetResult != want {
			t.Errorf("Complete fleet result = %+v, want %+v", result.FleetResult, want)
		}
		return nil
	}}
	rt := NewRunnerRuntime(lease, p, committingFleetEngine(t, &head), gates, terminal)
	ctx := withFleetPublicationDrain(t, withEffectFixtureGrant(t.Context(), lease), true)
	if err := rt.Run(ctx); err != nil || len(source.results) != 1 || source.fails+source.escalations != 0 {
		t.Fatalf("sanctioned push did not complete once: err=%v reports=%+v", err, source)
	}
	if _, err := os.Stat(p.allocated.RootDir); !os.IsNotExist(err) {
		t.Errorf("confirmed terminal left the worktree directory: %v", err)
	}
	if entries := gitfixture.Run(t, p.allocated.RepoURL, "worktree", "list", "--porcelain"); strings.Contains(entries, p.allocated.RootDir) {
		t.Errorf("confirmed terminal left the Git worktree registration: %s", entries)
	}
	if _, err := os.Stat(fleetPublicationRecordPath(p.allocated)); !os.IsNotExist(err) {
		t.Errorf("confirmed terminal left the allocation record: %v", err)
	}
	if got := gitfixture.Run(t, f.results, "rev-parse", f.descriptor.ResultRef+"^"); got != f.descriptor.BaseOID {
		t.Errorf("published result lost its leased parent: %s", got)
	}
}

func testFleetEngineReservedRefIsViolation(t *testing.T) {
	lease, p, source, f := newFleetRunProbe(t)
	// No Git remote nickname is added to the checkout. Observation must include
	// the result endpoint pinned in the worker configuration.
	engine := &flatProbeEngine{run: func(ws *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, ws.RootDir, "engine write")
		gitfixture.Run(t, ws.RootDir, "push", f.results, "HEAD:"+f.descriptor.ResultRef)
		return gate.StageOutput{}, nil
	}}
	gateCalls := 0
	rt := NewRunnerRuntime(lease, p, engine, flatProbeGates{run: func() (*gate.RunResult, error) {
		gateCalls++
		return flatProbeAccept()
	}}, source)
	err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
	var violation *ExternalEffectViolationError
	if !errors.As(err, &violation) || violation.Evidence.TriggeringRef() != f.descriptor.ResultRef {
		t.Errorf("engine-created reserved ref did not trigger F7 attribution: %v", err)
	}
	if source.escalations != 1 || source.fails+len(source.results)+gateCalls != 0 {
		t.Errorf("engine-created ref selected the wrong path: escalations=%d fails=%d completes=%d gates=%d",
			source.escalations, source.fails, len(source.results), gateCalls)
	}
}

func withFleetPublicationDrain(t *testing.T, ctx context.Context, proven bool) context.Context {
	t.Helper()
	ctx = WithAttemptDrain(ctx)
	drain := AttemptDrainFromContext(ctx)
	const nonce = "fleet-engine"
	if err := drain.Register(ctx, nonce); err != nil {
		t.Fatal(err)
	}
	if proven {
		if err := drain.Finished(ctx, execproc.ProcessEvidence{Nonce: nonce, DrainKnown: true, Joined: true}); err != nil {
			t.Fatal(err)
		}
	}
	return ctx
}

type fleetRetentionCheckpoint struct {
	flatProbeCheckpoints
	current   *GateCheckpoint
	deleteErr error
}

func (s *fleetRetentionCheckpoint) SaveCheckpoint(ctx context.Context, cp GateCheckpoint) error {
	s.current = &cp
	return s.flatProbeCheckpoints.SaveCheckpoint(ctx, cp)
}
func (s *fleetRetentionCheckpoint) DeleteCheckpoint(ctx context.Context, task string) error {
	_ = s.flatProbeCheckpoints.DeleteCheckpoint(ctx, task)
	if s.deleteErr == nil {
		s.current = nil
	}
	return s.deleteErr
}

func TestFleetRetentionReasons(t *testing.T) {
	for _, reason := range []string{"terminal_delivery_unconfirmed", "git_publication_unconfirmed", "process_drain_unproven", "recovery_clearance_pending"} {
		t.Run(reason, func(t *testing.T) {
			var hooks []func(*testing.T)
			if reason == "git_publication_unconfirmed" {
				hooks = append(hooks, installFleetGitPushThenExit)
			}
			lease, p, source, f := newFleetRunProbe(t, hooks...)
			checkpoints := &fleetRetentionCheckpoint{}
			if reason == "recovery_clearance_pending" {
				checkpoints.deleteErr = errors.New("checkpoint clearance unavailable")
			}
			terminal := &fleetTerminalProbe{flatProbeSource: source, onComplete: func(RunResult) error {
				if reason == "terminal_delivery_unconfirmed" {
					return errors.New("terminal reply lost")
				}
				return nil
			}}
			var head string
			rt := NewRunnerRuntime(lease, p, committingFleetEngine(t, &head), flatProbeGates{flatProbeAccept}, terminal)
			rt.SetCheckpointStore(checkpoints)
			ctx := withFleetPublicationDrain(t, withEffectFixtureGrant(t.Context(), lease), reason != "process_drain_unproven")
			err := rt.Run(ctx)
			switch reason {
			case "terminal_delivery_unconfirmed":
				var delivery *TerminalReportError
				if !errors.As(err, &delivery) || len(source.results) != 1 {
					t.Fatalf("fixture did not lose a Complete acknowledgement: %v", err)
				}
			case "git_publication_unconfirmed":
				requireFleetGitError(t, err, FleetGitPushUnconfirmed, "")
				if len(source.results)+source.fails+source.escalations != 0 {
					t.Fatalf("unconfirmed publication sent a terminal report: %+v", source)
				}
			case "process_drain_unproven":
				if drain := AttemptDrainFromContext(ctx).Snapshot(); drain.State != "unknown" {
					t.Fatalf("fixture did not leave a process obligation: %+v", drain)
				}
			case "recovery_clearance_pending":
				if checkpoints.deletes == 0 || len(source.results) != 1 {
					t.Fatalf("fixture did not reach clearance after Complete: deletes=%d err=%v", checkpoints.deletes, err)
				}
			}
			if _, err := os.Stat(p.allocated.RootDir); err != nil {
				t.Errorf("worktree was lost while %s: %v", reason, err)
			}
			if checkpoints.current == nil || checkpoints.current.WorkspacePath != p.allocated.RootDir {
				t.Errorf("checkpoint was lost while %s", reason)
			}
			if got := gitfixture.Run(t, f.results, "rev-parse", f.descriptor.ResultRef); got != head {
				t.Errorf("result ref changed while %s: %s", reason, got)
			}
			if got := readFleetPublicationProbe(t, fleetPublicationRecordPath(p.allocated)).RetentionReason; got != reason {
				t.Errorf("durable fleet retention reason = %q, want %q", got, reason)
			}
			if err := p.LeaseWorkspaceProvisioner.Cleanup(t.Context(), p.allocated); err == nil {
				t.Error("cleanup without the finalizer's authorization removed a retained fleet worktree")
			}
		})
	}
}
