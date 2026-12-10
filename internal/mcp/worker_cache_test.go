package mcp_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

func TestSnapshotFromWorkers(t *testing.T) {
	tests := []struct {
		name    string
		workers []mcp.WorkerInfo
		want    mcp.WorkerLaneSnapshot
	}{
		{
			name:    "empty list yields empty snapshot",
			workers: nil,
			want:    mcp.WorkerLaneSnapshot{},
		},
		{
			name: "configured executors contribute deduped sorted engines",
			workers: []mcp.WorkerInfo{
				{WorkerID: "configured:codex", Engines: []string{"codex"}, Source: mcp.SourceConfigured, Status: mcp.StatusConfigured},
				{WorkerID: "configured:claude", Engines: []string{"claude"}, Source: mcp.SourceConfigured, Status: mcp.StatusConfigured},
				{WorkerID: "configured:dup", Engines: []string{"codex", ""}, Source: mcp.SourceConfigured, Status: mcp.StatusConfigured},
			},
			want: mcp.WorkerLaneSnapshot{LocalEngines: []string{"claude", "codex"}},
		},
		{
			name: "live local worker processes contribute no engines",
			workers: []mcp.WorkerInfo{
				{WorkerID: "worker-live-abc", Engines: []string{"codex"}, Source: mcp.SourceLocal, Status: "alive"},
			},
			want: mcp.WorkerLaneSnapshot{},
		},
		{
			name: "remote online workers counted, offline excluded",
			workers: []mcp.WorkerInfo{
				{WorkerID: "r1", Source: "remote", Status: "online"},
				{WorkerID: "r2", Source: "remote", Status: "idle"},
				{WorkerID: "r3", Source: "remote", Status: "active"},
				{WorkerID: "r4", Source: "remote", Status: "available"},
				{WorkerID: "r5", Source: "remote", Status: "offline"},
				{WorkerID: "r6", Source: "remote", Status: "draining"},
			},
			want: mcp.WorkerLaneSnapshot{RemoteOnline: 4},
		},
		{
			name: "cloud source sets dispatch flag",
			workers: []mcp.WorkerInfo{
				{WorkerID: "c1", Source: "cloud", Status: "online"},
			},
			want: mcp.WorkerLaneSnapshot{CloudDispatch: true},
		},
		{
			name: "mixed sources",
			workers: []mcp.WorkerInfo{
				{WorkerID: "configured:codex", Engines: []string{"codex"}, Source: mcp.SourceConfigured, Status: mcp.StatusConfigured},
				{WorkerID: "r1", Source: "remote", Status: "online"},
				{WorkerID: "c1", Source: "cloud", Status: "online"},
			},
			want: mcp.WorkerLaneSnapshot{LocalEngines: []string{"codex"}, RemoteOnline: 1, CloudDispatch: true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mcp.SnapshotFromWorkers(tt.workers)
			if got.RemoteOnline != tt.want.RemoteOnline {
				t.Errorf("RemoteOnline = %d, want %d", got.RemoteOnline, tt.want.RemoteOnline)
			}
			if got.CloudDispatch != tt.want.CloudDispatch {
				t.Errorf("CloudDispatch = %v, want %v", got.CloudDispatch, tt.want.CloudDispatch)
			}
			if len(got.LocalEngines) != len(tt.want.LocalEngines) {
				t.Fatalf("LocalEngines = %v, want %v", got.LocalEngines, tt.want.LocalEngines)
			}
			for i := range got.LocalEngines {
				if got.LocalEngines[i] != tt.want.LocalEngines[i] {
					t.Errorf("LocalEngines[%d] = %q, want %q", i, got.LocalEngines[i], tt.want.LocalEngines[i])
				}
			}
		})
	}
}

func TestWorkerLaneSnapshot_EmptyAndSummary(t *testing.T) {
	if !(mcp.WorkerLaneSnapshot{}).Empty() {
		t.Fatal("zero value should be Empty()")
	}
	if got := (mcp.WorkerLaneSnapshot{}).Summary(); got != "" {
		t.Fatalf("empty Summary() = %q, want \"\"", got)
	}

	full := mcp.WorkerLaneSnapshot{LocalEngines: []string{"claude", "codex"}, RemoteOnline: 2, CloudDispatch: true}
	if full.Empty() {
		t.Fatal("populated snapshot should not be Empty()")
	}
	summary := full.Summary()
	for _, want := range []string{"Local engines: claude, codex.", "Remote workers: 2 online.", "Push-based remote dispatch: available."} {
		if !contains(summary, want) {
			t.Errorf("Summary() = %q, missing %q", summary, want)
		}
	}
}

func TestWorkerLaneSnapshotter(t *testing.T) {
	t.Run("nil lister yields empty snapshot", func(t *testing.T) {
		s := mcp.NewWorkerLaneSnapshotter(nil, time.Second)
		if !s.Snapshot(context.Background()).Empty() {
			t.Fatal("nil-lister snapshot should be empty")
		}
	})

	t.Run("derives non-empty snapshot from the project's configured executors", func(t *testing.T) {
		root := writeDaemonYAML(t, "max_concurrent: 1\nexecutors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 1\n")
		lister := mcp.NewLocalWorkerListerWithSources(
			root,
			func() ([]runtimeregistry.Entry, error) { return nil, nil },
			nil,
		)
		s := mcp.NewWorkerLaneSnapshotter(lister, time.Second)
		snap := s.Snapshot(context.Background())
		if snap.Empty() {
			t.Fatal("snapshot from a configured executor should not be empty")
		}
		if len(snap.LocalEngines) != 1 || snap.LocalEngines[0] != "codex" {
			t.Fatalf("LocalEngines = %v, want [codex]", snap.LocalEngines)
		}
	})

	t.Run("caches within TTL then refreshes", func(t *testing.T) {
		fake := &countingLister{workers: []mcp.WorkerInfo{{WorkerID: "r1", Source: "remote", Status: "online"}}}
		s := mcp.NewWorkerLaneSnapshotter(fake, 50*time.Millisecond)
		_ = s.Snapshot(context.Background())
		_ = s.Snapshot(context.Background())
		if fake.calls != 1 {
			t.Fatalf("calls within TTL = %d, want 1", fake.calls)
		}
		time.Sleep(60 * time.Millisecond)
		_ = s.Snapshot(context.Background())
		if fake.calls != 2 {
			t.Fatalf("calls after TTL = %d, want 2", fake.calls)
		}
	})

	t.Run("concurrent callers do not block on a slow refresh", func(t *testing.T) {
		// A slow lister must not head-of-line-block concurrent Snapshot callers:
		// one goroutine performs the refresh; the others return immediately with
		// the current (initially empty) cache rather than serializing on the I/O.
		started := make(chan struct{})
		release := make(chan struct{})
		slow := &blockingLister{started: started, release: release}
		s := mcp.NewWorkerLaneSnapshotter(slow, time.Nanosecond)

		// First call elects itself refresher and blocks inside ListWorkers.
		go func() { _ = s.Snapshot(context.Background()) }()
		<-started // refresh is now in flight, holding no lock

		// Concurrent callers must return promptly (not block on the in-flight I/O).
		done := make(chan struct{})
		go func() {
			for i := 0; i < 50; i++ {
				_ = s.Snapshot(context.Background())
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent Snapshot callers blocked on in-flight refresh")
		}
		close(release) // let the refresher finish
	})

	t.Run("refresh error returns last good", func(t *testing.T) {
		fake := &countingLister{workers: []mcp.WorkerInfo{{WorkerID: "r1", Source: "remote", Status: "online"}}}
		s := mcp.NewWorkerLaneSnapshotter(fake, time.Nanosecond)
		first := s.Snapshot(context.Background())
		if first.RemoteOnline != 1 {
			t.Fatalf("first RemoteOnline = %d, want 1", first.RemoteOnline)
		}
		fake.err = errors.New("boom")
		time.Sleep(time.Millisecond)
		second := s.Snapshot(context.Background())
		if second.RemoteOnline != 1 {
			t.Fatalf("after error RemoteOnline = %d, want last-good 1", second.RemoteOnline)
		}
	})
}

// blockingLister blocks inside ListWorkers until release is closed, signalling
// started once it has been entered, so a test can hold a refresh "in flight".
type blockingLister struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *blockingLister) ListWorkers(context.Context) ([]mcp.WorkerInfo, error) {
	l.once.Do(func() { close(l.started) })
	<-l.release
	return []mcp.WorkerInfo{{WorkerID: "r1", Source: "remote", Status: "online"}}, nil
}

type countingLister struct {
	workers []mcp.WorkerInfo
	err     error
	calls   int
}

func (l *countingLister) ListWorkers(context.Context) ([]mcp.WorkerInfo, error) {
	l.calls++
	if l.err != nil {
		return nil, l.err
	}
	return l.workers, nil
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
