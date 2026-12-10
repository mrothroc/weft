package dispatch

import (
	"context"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type schedulerRenewalBarrier struct {
	SchedulerBackend
	entered   chan struct{}
	cancelled chan struct{}
	release   chan struct{}
	loss      error
}

func (b *schedulerRenewalBarrier) ExtendSchedulerAcquisition(ctx context.Context, p daemonproto.SchedulerExtendParams) (daemonproto.SchedulerExtendResult, error) {
	close(b.entered)
	if b.loss != nil {
		return daemonproto.SchedulerExtendResult{}, b.loss
	}
	<-ctx.Done()
	close(b.cancelled)
	<-b.release
	return daemonproto.SchedulerExtendResult{}, ctx.Err()
}
func TestSchedulerProducer_SourceRenewalJoined(t *testing.T) {
	b := &schedulerRenewalBarrier{entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{})}
	now := time.Now().UTC()
	s := NewService(Deps{Now: func() time.Time { return now }})
	lease := daemonproto.SchedulerLeaseResult{Grant: &daemonproto.SchedulerWorkLease{ExpiresAt: now.Add(90 * time.Millisecond), Acquisition: daemonproto.SchedulerAcquisition{AcquisitionID: "acquisition", TaskID: "task", RepoRoot: "/project", ProviderNamespace: "provider", Lease: daemonproto.SchedulerLeaseRef{Token: "token", Generation: "1"}}}}
	_, stop := s.maintainSchedulerSelection(t.Context(), b, lease)
	<-b.entered
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	<-b.cancelled
	early := false
	select {
	case <-done:
		early = true
	case <-time.After(30 * time.Millisecond):
	}
	close(b.release)
	<-done
	if early {
		t.Fatal("source cleanup returned before its renewal call joined")
	}
}
func TestSchedulerProducer_SourceRenewalLoss(t *testing.T) {
	loss := errors.New("source renewal refused")
	b := &schedulerRenewalBarrier{entered: make(chan struct{}), loss: loss}
	now := time.Now().UTC()
	s := NewService(Deps{Now: func() time.Time { return now }})
	lease := daemonproto.SchedulerLeaseResult{Grant: &daemonproto.SchedulerWorkLease{ExpiresAt: now.Add(90 * time.Millisecond), Acquisition: daemonproto.SchedulerAcquisition{AcquisitionID: "acquisition", TaskID: "task", RepoRoot: "/project", ProviderNamespace: "provider", Lease: daemonproto.SchedulerLeaseRef{Token: "token", Generation: "1"}}}}
	ctx, stop := s.maintainSchedulerSelection(t.Context(), b, lease)
	defer stop()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("source loss did not cancel preparation")
	}
	if !errors.Is(context.Cause(ctx), loss) {
		t.Fatalf("lost source refusal: %v", context.Cause(ctx))
	}
}
