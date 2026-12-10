package mcp_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

type staticWorkerLister struct {
	workers []mcp.WorkerInfo
	err     error
}

func (l staticWorkerLister) ListWorkers(context.Context) ([]mcp.WorkerInfo, error) {
	return l.workers, l.err
}

// aliveRegistryEntry starts a genuine long-lived child process and returns a
// runtime-registry entry whose recorded identity matches it, so roster.Build
// reports identity-verified State "alive" end to end. The test is skipped on
// platforms where procidentity cannot read a process identity.
func aliveRegistryEntry(t *testing.T, workerID, projectRoot string) runtimeregistry.Entry {
	t.Helper()
	cmd := exec.Command("sleep", "120")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	id, err := procidentity.Probe(cmd.Process.Pid)
	if err == procidentity.ErrUnsupported {
		t.Skipf("procidentity unsupported on this platform; liveness verified on darwin/linux")
	}
	if err != nil {
		t.Fatalf("probe sleeper: %v", err)
	}
	return runtimeregistry.Entry{
		WorkerID:    workerID,
		PID:         cmd.Process.Pid,
		StartedAt:   id.StartedAt,
		Exe:         id.Exe,
		ProjectRoot: projectRoot,
		Mode:        runtimeregistry.ModeHeadless,
	}
}

// gitWorktree creates a directory that looks like a git worktree so
// workerlabels.DeriveShape reports persistent_project.
func gitWorktree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatalf("creating fake .git dir: %v", err)
	}
	return root
}

func TestLocalWorkerLister(t *testing.T) {
	t.Run("lists live processes and configured executors separately", func(t *testing.T) {
		root := writeDaemonYAML(t, "max_concurrent: 2\nexecutors:\n  - name: claude\n    adapter: claude\n    max_concurrent: 1\n")
		entry := aliveRegistryEntry(t, "worker-live-abc", root)

		lister := mcp.NewLocalWorkerListerWithSources(
			root,
			func() ([]runtimeregistry.Entry, error) { return []runtimeregistry.Entry{entry}, nil },
			nil,
		)
		rows, err := lister.ListRows(context.Background())
		if err != nil {
			t.Fatalf("ListRows: %v", err)
		}
		if len(rows) != 2 {
			t.Fatalf("len(rows) = %d, want 2 (one live process + one configured executor)", len(rows))
		}

		// Live worker-process row: real id, real liveness state, Source local.
		live := rows[0]
		if live.Source != mcp.SourceLocal {
			t.Fatalf("rows[0].Source = %q, want %q", live.Source, mcp.SourceLocal)
		}
		if live.Info.WorkerID != "worker-live-abc" {
			t.Fatalf("live WorkerID = %q, want worker-live-abc (the real id, not synthetic)", live.Info.WorkerID)
		}
		if live.Info.Status != "alive" {
			t.Fatalf("live Status = %q, want alive", live.Info.Status)
		}
		if live.Info.Labels["class"] != "self-hosted" {
			t.Errorf("live Labels[class] = %q, want self-hosted", live.Info.Labels["class"])
		}
		if live.Info.Labels["mode"] != "headless" {
			t.Errorf("live Labels[mode] = %q, want headless", live.Info.Labels["mode"])
		}

		// Configured-executor row: capacity, never a liveness claim.
		configured := rows[1]
		if configured.Source != mcp.SourceConfigured {
			t.Fatalf("rows[1].Source = %q, want %q", configured.Source, mcp.SourceConfigured)
		}
		if configured.Executor == nil || configured.Executor.Name != "claude" || configured.Executor.Adapter != "claude" {
			t.Fatalf("configured Executor = %+v, want {claude claude}", configured.Executor)
		}
		if configured.Info.Status == "idle" {
			t.Fatalf("configured row must not claim idle: %+v", configured.Info)
		}
		if len(configured.Info.Engines) != 1 || configured.Info.Engines[0] != "claude" {
			t.Fatalf("configured Engines = %v, want [claude]", configured.Info.Engines)
		}
	})

	t.Run("reports persistent_project when project_root is a git worktree", func(t *testing.T) {
		root := gitWorktree(t)
		entry := aliveRegistryEntry(t, "worker-live-def", root)

		lister := mcp.NewLocalWorkerListerWithSources(
			root,
			func() ([]runtimeregistry.Entry, error) { return []runtimeregistry.Entry{entry}, nil },
			nil,
		)
		workers, err := lister.ListWorkers(context.Background())
		if err != nil {
			t.Fatalf("ListWorkers: %v", err)
		}
		// daemon.yaml is absent, so daemon.LoadConfig falls back to defaults and
		// yields exactly one configured executor; the live row is rows[0].
		if len(workers) < 1 {
			t.Fatalf("len(workers) = %d, want >= 1", len(workers))
		}
		if workers[0].Labels["shape"] != "persistent_project" {
			t.Errorf("workers[0].Labels[shape] = %q, want persistent_project", workers[0].Labels["shape"])
		}
		if workers[0].Labels["class"] != "self-hosted" {
			t.Errorf("workers[0].Labels[class] = %q, want self-hosted", workers[0].Labels["class"])
		}
	})

	t.Run("composes live local and remote workers", func(t *testing.T) {
		local := staticWorkerLister{
			workers: []mcp.WorkerInfo{
				{WorkerID: "worker-live-abc", Status: "alive", Source: mcp.SourceLocal},
			},
		}
		remote := staticWorkerLister{
			workers: []mcp.WorkerInfo{
				{
					WorkerID: "worker-cloud-1",
					Engines:  []string{"opencode"},
					Status:   "online",
					Source:   "cloud",
				},
			},
		}

		workers, err := mcp.NewCompositeWorkerLister(local, remote).ListWorkers(context.Background())
		if err != nil {
			t.Fatalf("ListWorkers: %v", err)
		}

		if len(workers) != 2 {
			t.Fatalf("len(workers) = %d, want 2", len(workers))
		}
		if workers[0].WorkerID != "worker-live-abc" {
			t.Fatalf("workers[0].WorkerID = %q, want worker-live-abc", workers[0].WorkerID)
		}
		if workers[0].Source != mcp.SourceLocal {
			t.Fatalf("workers[0].Source = %q, want %q", workers[0].Source, mcp.SourceLocal)
		}
		if workers[1].WorkerID != "worker-cloud-1" {
			t.Fatalf("workers[1].WorkerID = %q, want worker-cloud-1", workers[1].WorkerID)
		}
	})

	t.Run("deduplicates by worker id", func(t *testing.T) {
		local := staticWorkerLister{
			workers: []mcp.WorkerInfo{
				{WorkerID: "worker-1", Status: "alive", Source: mcp.SourceLocal},
			},
		}
		remote := staticWorkerLister{
			workers: []mcp.WorkerInfo{
				{WorkerID: "worker-1", Engines: []string{"claude"}, Source: "remote", Status: "online"},
				{WorkerID: "worker-2", Engines: []string{"codex"}, Source: "remote", Status: "online"},
			},
		}

		workers, err := mcp.NewCompositeWorkerLister(local, remote).ListWorkers(context.Background())
		if err != nil {
			t.Fatalf("ListWorkers: %v", err)
		}

		if len(workers) != 2 {
			t.Fatalf("len(workers) = %d, want 2", len(workers))
		}
		if workers[0].Source != mcp.SourceLocal {
			t.Fatalf("workers[0].Source = %q, want %q", workers[0].Source, mcp.SourceLocal)
		}
		if workers[1].WorkerID != "worker-2" {
			t.Fatalf("workers[1].WorkerID = %q, want worker-2", workers[1].WorkerID)
		}
	})

	t.Run("returns partial results when remote lister fails", func(t *testing.T) {
		local := staticWorkerLister{
			workers: []mcp.WorkerInfo{
				{WorkerID: "worker-live-abc", Status: "alive", Source: mcp.SourceLocal},
			},
		}
		remoteErr := errors.New("remote unavailable")

		workers, err := mcp.NewCompositeWorkerLister(local, staticWorkerLister{err: remoteErr}).ListWorkers(context.Background())
		if err != nil {
			t.Fatalf("ListWorkers: %v", err)
		}

		if len(workers) != 1 {
			t.Fatalf("len(workers) = %d, want 1", len(workers))
		}
		if workers[0].WorkerID != "worker-live-abc" {
			t.Fatalf("workers[0].WorkerID = %q, want worker-live-abc", workers[0].WorkerID)
		}
	})
}
