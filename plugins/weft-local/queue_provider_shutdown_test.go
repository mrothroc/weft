package weftlocal

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSDLCQueueProviderStopReaper(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		provider := NewSDLCQueueProvider(ctx, &fakeQueueStore{}, nil, "daemon", time.Minute, time.Hour)
		provider.Stop()
		provider.Stop()
		exited := make(chan struct{})
		go func() {
			provider.reaperWG.Wait()
			close(exited)
		}()
		synctest.Wait()
		select {
		case <-exited:
		default:
			t.Fatal("provider stop left the reaper running")
		}
	})
}

type reaperCloseStore struct {
	storage.Store
	storage.SchedulerLifecycleStore
	entered, cancelled, release, closed chan struct{}
}

func (s *reaperCloseStore) SchedulerRecoveryCandidates(ctx context.Context, _ time.Time) ([]daemonproto.SchedulerAcquisition, error) {
	close(s.entered)
	<-ctx.Done()
	close(s.cancelled)
	<-s.release
	return nil, nil
}

func (s *reaperCloseStore) Close() error {
	close(s.closed)
	return nil
}

func TestPluginCloseJoinsSchedulerReaperBeforeStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &reaperCloseStore{
			entered: make(chan struct{}), cancelled: make(chan struct{}),
			release: make(chan struct{}), closed: make(chan struct{}),
		}
		plugin := &Plugin{store: store}
		provider, err := plugin.NewSchedulerQueueProvider(nil, "daemon", time.Minute, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer provider.Stop()
		released := false
		defer func() {
			if !released {
				close(store.release)
			}
		}()
		<-store.entered
		finished := make(chan error, 1)
		go func() { finished <- plugin.Close() }()
		synctest.Wait()
		select {
		case <-store.closed:
			t.Fatal("plugin closed the store while its scheduler reaper was still running")
		default:
		}
		select {
		case <-store.cancelled:
		default:
			t.Fatal("plugin close did not cancel the scheduler reaper")
		}
		close(store.release)
		released = true
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
		<-store.closed
		provider.reaperWG.Wait()
	})
}
