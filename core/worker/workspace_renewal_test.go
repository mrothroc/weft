package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type observationLeaser struct {
	lease *executor.TaskLease
	err   error
}

func (l observationLeaser) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return l.lease, l.err
}

type observationRenewer struct {
	observationLeaser
	reply LeaseRenewal
	err   error
	calls int
}

func (l *observationRenewer) RenewLease(context.Context, executor.LeaseRef) (LeaseRenewal, error) {
	l.calls++
	return l.reply, l.err
}

type observationDecliner struct {
	TaskLeaser
	calls *int
	err   error
}

func (l observationDecliner) DeclineLease(context.Context, executor.LeaseRef) error {
	*l.calls++
	return l.err
}

type observationBoth struct {
	*observationRenewer
	observationDecliner
}

func (l observationBoth) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	return l.observationRenewer.LeaseTask(ctx)
}

func TestRenewalObserverCapabilities(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ref := executor.LeaseRef{Token: "token", Generation: "generation"}
	now := time.Now().UTC()
	for _, renew := range []bool{false, true} {
		for _, decline := range []bool{false, true} {
			name := "plain"
			if renew {
				name += "-renew"
			}
			if decline {
				name += "-decline"
			}
			t.Run(name, func(t *testing.T) {
				lease := &executor.TaskLease{TaskID: "task"}
				sentinel := errors.New("forwarded")
				base := observationLeaser{lease: lease, err: sentinel}
				r := &observationRenewer{observationLeaser: base, reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
				calls := 0
				d := observationDecliner{TaskLeaser: base, calls: &calls, err: sentinel}
				var original TaskLeaser = base
				switch {
				case renew && decline:
					original = observationBoth{r, d}
				case renew:
					original = r
				case decline:
					original = d
				}
				observer := newLeaseRenewalObserver()
				wrapped := observeLeaseRenewals(original, observer)
				got, err := wrapped.LeaseTask(context.Background())
				if got != lease || err != sentinel {
					t.Fatalf("LeaseTask forwarding = %v, %v", got, err)
				}
				renewer, hasRenew := wrapped.(LeaseRenewer)
				if hasRenew != renew {
					t.Fatalf("LeaseRenewer presence=%v, want %v", hasRenew, renew)
				}
				if hasRenew {
					if reply, err := renewer.RenewLease(context.Background(), ref); err != nil || reply.Lease != r.reply.Lease || !reply.ServerTime.Equal(r.reply.ServerTime) || !reply.ExpiresAt.Equal(r.reply.ExpiresAt) || r.calls != 1 {
						t.Fatalf("RenewLease forwarding=%v, %v, calls=%d", reply, err, r.calls)
					}
				}
				decliner, hasDecline := wrapped.(LeaseDecliner)
				if hasDecline != decline {
					t.Fatalf("LeaseDecliner presence=%v, want %v", hasDecline, decline)
				}
				if hasDecline {
					if err := decliner.DeclineLease(context.Background(), ref); err != sentinel || calls != 1 {
						t.Fatalf("DeclineLease forwarding=%v, calls=%d", err, calls)
					}
				}
			})
		}
	}
}

func TestRenewalObserverRejectsUnconfirmed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ref := executor.LeaseRef{Token: "token", Generation: "generation"}
	now := time.Now().UTC()
	good := LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}
	for _, name := range []string{"refused", "unavailable", "mismatch", "empty-reference", "zero-time", "expired", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			ref := ref
			r := &observationRenewer{reply: good}
			ctx := context.Background()
			switch name {
			case "refused":
				r.err = errors.New("refused")
			case "unavailable":
				r.err = context.DeadlineExceeded
			case "mismatch":
				r.reply.Lease.Generation = "other"
			case "empty-reference":
				ref = executor.LeaseRef{}
				r.reply.Lease = ref
			case "zero-time":
				r.reply.ServerTime = time.Time{}
			case "expired":
				r.reply.ExpiresAt = now
			case "cancelled":
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			}
			observer := newLeaseRenewalObserver()
			got, err := observeLeaseRenewals(r, observer).(LeaseRenewer).RenewLease(ctx, ref)
			if got.Lease != r.reply.Lease || !got.ServerTime.Equal(r.reply.ServerTime) || !got.ExpiresAt.Equal(r.reply.ExpiresAt) || err != r.err {
				t.Fatalf("changed original reply/error: %v, %v", got, err)
			}
			if _, ok := observer.latest(ref); ok {
				t.Fatal("unconfirmed renewal recorded")
			}
		})
	}
}

func TestRenewalObserverAcceptedActivityAndBoundedSubscription(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ref := executor.LeaseRef{Token: "token", Generation: "generation"}
	now := time.Now().UTC()
	r := &observationRenewer{reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
	observer := newLeaseRenewalObserver()
	renewer := observeLeaseRenewals(r, observer).(LeaseRenewer)
	if _, err := renewer.RenewLease(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	var anchors []time.Time
	close, err := observer.subscribe(ref, func(reply LeaseRenewal) error { anchors = append(anchors, reply.ServerTime); return nil })
	if err != nil {
		t.Fatal(err)
	}
	waitRenewalRecordStatus(t, observer, ref, 1, false)
	r.reply.ServerTime = now.Add(time.Second)
	r.reply.ExpiresAt = r.reply.ServerTime.Add(time.Minute)
	if _, err := renewer.RenewLease(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	waitRenewalRecordStatus(t, observer, ref, 2, false)
	if len(anchors) != 2 || anchors[0] != now || anchors[1] != r.reply.ServerTime {
		t.Fatalf("admission/rolling anchors=%v", anchors)
	}
	previous := r.reply
	r.reply.ServerTime = now
	if _, err := renewer.RenewLease(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if got, _ := observer.latest(ref); got.Lease != previous.Lease || !got.ServerTime.Equal(previous.ServerTime) || !got.ExpiresAt.Equal(previous.ExpiresAt) {
		t.Fatalf("anchor regressed: %v", got)
	}
	close()
	r.reply.ServerTime = now.Add(2 * time.Second)
	if _, err := renewer.RenewLease(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if len(anchors) != 2 {
		t.Fatal("closed subscription wrote another anchor")
	}
}

// Replaced TestRenewalObserverPersistenceFailure: accepted and durable anchors
// no longer share one field; recorder failure is observed after acknowledgment.
func TestWorkspaceRenewalFailureKeepsDurableAnchorAndHonestStatus(t *testing.T) {
	var logs bytes.Buffer
	originalLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(originalLogger) })
	ref := executor.LeaseRef{Token: "private-observation-bearer", Generation: "generation"}
	now := time.Now().UTC()
	reply := LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}
	observer := newLeaseRenewalObserver()
	observer.recordAccepted(reply, 1)
	closeSink, err := observer.subscribe(ref, func(r LeaseRenewal) error {
		if r.ServerTime.Equal(now.Add(time.Second)) {
			return renewalTestRootError{root: "private-root"}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSink()
	waitRenewalRecordStatus(t, observer, ref, 1, false)
	failed := reply
	failed.ServerTime = now.Add(time.Second)
	failed.ExpiresAt = failed.ServerTime.Add(time.Minute)
	observer.recordAccepted(failed, 2)
	waitRenewalRecordStatus(t, observer, ref, 1, true)
	if accepted, _ := observer.latest(ref); accepted.Lease != failed.Lease || !accepted.ServerTime.Equal(failed.ServerTime) || !accepted.ExpiresAt.Equal(failed.ExpiresAt) {
		t.Error("physical failure erased accepted authority evidence")
	}
	known, stale, accepted, persisted, anchor, state := observer.status(ref)
	if !known || !stale || accepted != 2 || persisted != 1 || !anchor.Equal(now) || state != "failed" {
		t.Fatalf("failure fabricated durable evidence: %v %v %d %d %v %s", known, stale, accepted, persisted, anchor, state)
	}
	recovered := reply
	recovered.ServerTime = now.Add(2 * time.Second)
	recovered.ExpiresAt = recovered.ServerTime.Add(time.Minute)
	observer.recordAccepted(recovered, 3)
	waitRenewalRecordStatus(t, observer, ref, 3, false)
	closeSink()
	for _, field := range []string{"level=WARN", "root=private-root", "lease_id=" + LeaseID(ref), "record write failed"} {
		if !strings.Contains(logs.String(), field) {
			t.Errorf("renewal diagnostic missing %s: %s", field, logs.String())
		}
	}
	if strings.Contains(logs.String(), ref.Token) {
		t.Error("renewal diagnostic leaked private lease bearer")
	}
}
func waitRenewalRecordStatus(t *testing.T, o *leaseRenewalObserver, ref executor.LeaseRef, persisted uint64, failed bool) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(3 * time.Second)
	for {
		known, stale, _, epoch, _, state := o.status(ref)
		settled := state == "recorded"
		if failed {
			settled = state == "failed"
		}
		if known && epoch == persisted && stale == failed && settled {
			return
		}
		select {
		case <-ticker.C:
		case <-timeout:
			t.Fatalf("physical renewal status never settled: durable=%d failed=%v", persisted, failed)
		}
	}
}

func TestRenewalObserverAcceptedAdmissionAndManagedRecordSeam(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if runtime.GOOS == "windows" {
		t.Skip("cross-process worktree locking requires unix")
	}
	ctx := context.Background()
	repo := filepath.Join(t.TempDir(), "repo")
	initGitRepo(t, repo)
	if out, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("initial commit: %v\n%s", err, out)
	}
	ref := executor.LeaseRef{Token: "token", Generation: "generation"}
	now := time.Now().UTC()
	r := &observationRenewer{reply: LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}}
	loop := NewWorkerLoop(r, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
	loop.runs.cadence = time.Second
	h := newLeaseHandle(ctx, executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: ref}, nil, nil)
	defer h.Retire()
	if err := loop.startLeaseRenewal(h, time.Minute, false); err != nil {
		t.Fatal(err)
	}
	if r.calls != 1 {
		t.Fatalf("admission renewals=%d, want exactly one", r.calls)
	}
	if loop.leaser != r {
		t.Fatal("original leaser replaced")
	}
	observer := h.renewal.observer
	admission, ok := observer.latest(ref)
	if !ok {
		t.Fatal("admission activity missing")
	}
	prov, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(t.TempDir(), "managed"), Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: admission.ServerTime}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := prov.Provision(ctx, executor.ProvisionOpts{RunID: "fixture-run", TaskID: "task", RepoURL: repo, Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := prov.Cleanup(ctx, ws); err != nil {
			t.Error(err)
		}
	}()
	readAnchor := func() time.Time {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
		if err != nil {
			t.Fatal(err)
		}
		var record executor.WorktreeRecord
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		return record.LastRenewalServerTime
	}
	if !readAnchor().Equal(now) {
		t.Fatal("Provision returned before admission anchor was durable")
	}
	close, err := observer.subscribe(ref, func(reply LeaseRenewal) error {
		return prov.(executor.WorkspaceRenewalRecorder).RecordWorkspaceRenewal(ctx, ws, ref, reply.ServerTime)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	r.reply.ServerTime = now.Add(time.Second)
	r.reply.ExpiresAt = r.reply.ServerTime.Add(time.Minute)
	if err := h.renewal.renew(false, false); err != nil {
		t.Fatal(err)
	}
	waitRenewalRecordStatus(t, observer, ref, 2, false)
	if r.calls != 2 || !readAnchor().Equal(r.reply.ServerTime) {
		t.Fatalf("rolling renewal calls=%d, anchor=%v", r.calls, readAnchor())
	}
	close()
	if err := prov.Cleanup(ctx, ws); err != nil {
		t.Fatal(err)
	}
	// A closed sink cannot recreate a record after teardown.
	r.reply.ServerTime = now.Add(2 * time.Second)
	if err := h.renewal.renew(false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(ws.RootDir)); !os.IsNotExist(err) {
		t.Fatalf("late renewal recreated workspace: %v", err)
	}
}

type testRenewalProvider struct {
	executor.Provisioner
	calls int
}

func (p *testRenewalProvider) RecordWorkspaceRenewal(context.Context, *executor.Workspace, executor.LeaseRef, time.Time) error {
	p.calls++
	return nil
}
func TestGuardProvisionerRenewalCapability(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := &wfMockProvisioner{}
	for _, present := range []bool{false, true} {
		t.Run(fmt.Sprint(present), func(t *testing.T) {
			h := newLeaseHandle(t.Context(), executor.LeaseBinding{TaskID: "task", Lease: executor.LeaseRef{Token: "token", Generation: "1"}}, nil, nil)
			defer h.Retire()
			recorder := &testRenewalProvider{Provisioner: base}
			var provider executor.Provisioner = base
			if present {
				provider = recorder
			}
			guarded := guardProvisioner(provider, h)
			sink, ok := guarded.(executor.WorkspaceRenewalRecorder)
			if ok != present {
				t.Fatalf("renewal capability=%v want=%v", ok, present)
			}
			if ok {
				if err := sink.RecordWorkspaceRenewal(t.Context(), &executor.Workspace{}, h.binding.Lease, time.Now()); err != nil || recorder.calls != 1 {
					t.Fatalf("forward=%v calls=%d", err, recorder.calls)
				}
				h.Lose(executor.LeaseLossExpired, nil)
				if err := sink.RecordWorkspaceRenewal(t.Context(), &executor.Workspace{}, h.binding.Lease, time.Now()); !errors.Is(err, executor.ErrLeaseLost) || recorder.calls != 1 {
					t.Fatalf("lost forward=%v calls=%d", err, recorder.calls)
				}
			}
		})
	}
}

type completeRenewalTestProvider struct {
	*testRenewalProvider
	executor.WorkspaceDispositionRecorder
}

func (*completeRenewalTestProvider) VerifiesTeardown() {}
func TestGuardProvisionerManagedCapabilities(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	h := newLeaseHandle(t.Context(), executor.LeaseBinding{TaskID: "task", Lease: executor.LeaseRef{Token: "token", Generation: "1"}}, nil, nil)
	defer h.Retire()
	d := &dispositionGuardProvider{}
	r := &testRenewalProvider{Provisioner: d}
	provider := &completeRenewalTestProvider{r, d}
	wrapped := guardProvisioner(provider, h)
	renewal, ok := wrapped.(executor.WorkspaceRenewalRecorder)
	if !ok {
		t.Fatal("renewal recorder hidden")
	}
	disposition, ok := wrapped.(executor.WorkspaceDispositionRecorder)
	if !ok {
		t.Fatal("disposition recorder hidden")
	}
	if _, ok := wrapped.(executor.TeardownVerifier); !ok {
		t.Fatal("teardown verifier hidden")
	}
	ws := &executor.Workspace{RootDir: t.TempDir()}
	if err := renewal.RecordWorkspaceRenewal(t.Context(), ws, h.binding.Lease, time.Now()); err != nil || r.calls != 1 {
		t.Fatal("renewal not forwarded", err)
	}
	if err := disposition.RecordWorkspaceDisposition(t.Context(), ws, executor.WorktreeRecoveryUnsettled); err != nil || d.writes != 1 {
		t.Fatal("disposition not forwarded", err)
	}
	h.Lose(executor.LeaseLossExpired, nil)
	if err := disposition.RecordWorkspaceDisposition(t.Context(), ws, executor.WorktreeCleanupReady); !errors.Is(err, executor.ErrLeaseLost) || d.writes != 1 {
		t.Fatal("lost disposition forwarded", err)
	}
	if err := renewal.RecordWorkspaceRenewal(t.Context(), ws, h.binding.Lease, time.Now()); !errors.Is(err, executor.ErrLeaseLost) || r.calls != 1 {
		t.Fatal("lost renewal forwarded", err)
	}
}

type renewalTestRootError struct{ root string }

func (e renewalTestRootError) Error() string         { return "record write failed" }
func (e renewalTestRootError) WorkspaceRoot() string { return e.root }
