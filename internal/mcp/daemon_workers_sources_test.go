package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// workersResponse is the decoded shape of `worker action=list view=execution`.
type workersResponse struct {
	Workers []struct {
		WorkerID string            `json:"worker_id"`
		Engines  []string          `json:"engines"`
		Labels   map[string]string `json:"labels"`
		Status   string            `json:"status"`
		Source   string            `json:"source"`
	} `json:"workers"`
	Count               int `json:"count"`
	LiveCount           int `json:"live_count"`
	ConfiguredExecutors []struct {
		Name    string `json:"name"`
		Adapter string `json:"adapter"`
		Model   string `json:"model"`
	} `json:"configured_executors"`
}

func decodeWorkersResponse(t *testing.T, resultText string) workersResponse {
	t.Helper()
	var parsed workersResponse
	if err := json.Unmarshal([]byte(resultText), &parsed); err != nil {
		t.Fatalf("decode workers response %q: %v", resultText, err)
	}
	return parsed
}

// writeDaemonYAML writes a real .weft/daemon.yaml under a fresh temp dir and
// returns the project root.
func writeDaemonYAML(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "daemon.yaml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write daemon.yaml: %v", err)
	}
	return root
}

// executionWorkerToolWithSources builds a WorkerTool whose worker lister reads an empty
// runtime registry and the real daemon.yaml at projectRoot.
func executionWorkerToolWithSources(t *testing.T, projectRoot string, entries []runtimeregistry.Entry, entriesErr error) *mcp.WorkerTool {
	t.Helper()
	lister := mcp.NewLocalWorkerListerWithSources(
		projectRoot,
		func() ([]runtimeregistry.Entry, error) { return entries, entriesErr },
		nil, // default: daemon.LoadConfig(projectRoot)
	)
	return mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{WorkerLister: lister}, nil)
}

// TestDaemonWorkers_ZeroWorkersDefaultConfig: zero registry entries -> no
// synthetic workers; the configured executors are still listed. This is the
// exact defect: it used to report one synthetic "idle" worker per registered
// adapter.
func TestDaemonWorkers_ZeroWorkersDefaultConfig(t *testing.T) {
	root := writeDaemonYAML(t, "max_concurrent: 3\nexecutors:\n  - name: pi\n    adapter: pi\n    max_concurrent: 1\n")
	tool := executionWorkerToolWithSources(t, root, nil, nil)

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}
	parsed := decodeWorkersResponse(t, daemonResultText(t, result))

	if parsed.Count != 0 || len(parsed.Workers) != 0 {
		t.Fatalf("want zero workers, got count=%d workers=%+v", parsed.Count, parsed.Workers)
	}
	if parsed.LiveCount != 0 {
		t.Fatalf("live_count = %d, want 0", parsed.LiveCount)
	}
	if len(parsed.ConfiguredExecutors) != 1 || parsed.ConfiguredExecutors[0].Name != "pi" {
		t.Fatalf("configured_executors = %+v, want [pi]", parsed.ConfiguredExecutors)
	}
	if parsed.ConfiguredExecutors[0].Adapter != "pi" {
		t.Fatalf("configured_executors[0].adapter = %q, want pi", parsed.ConfiguredExecutors[0].Adapter)
	}
	for _, w := range parsed.Workers {
		if w.Status == "idle" {
			t.Fatalf("synthetic idle worker leaked into response: %+v", w)
		}
	}
}

// TestDaemonWorkers_ExplicitListReplacesDefaults: a daemon.yaml explicit list
// with only pi must not surface claude/codex/opencode anywhere.
func TestDaemonWorkers_ExplicitListReplacesDefaults(t *testing.T) {
	root := writeDaemonYAML(t, "max_concurrent: 3\nexecutors:\n  - name: pi\n    adapter: pi\n    max_concurrent: 1\n")
	tool := executionWorkerToolWithSources(t, root, nil, nil)

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}
	raw := daemonResultText(t, result)
	parsed := decodeWorkersResponse(t, raw)

	if len(parsed.ConfiguredExecutors) != 1 || parsed.ConfiguredExecutors[0].Name != "pi" {
		t.Fatalf("configured_executors = %+v, want exactly [pi]", parsed.ConfiguredExecutors)
	}
	for _, forbidden := range []string{"claude", "codex", "opencode"} {
		if contains(raw, forbidden) {
			t.Fatalf("response mentions %q although daemon.yaml configures only pi: %s", forbidden, raw)
		}
	}
}

// TestDaemonWorkers_LiveAndDeadRows verifies one row per runtime-registry entry
// with the REAL worker id and identity-verified state, and live_count = 1.
func TestDaemonWorkers_LiveAndDeadRows(t *testing.T) {
	root := writeDaemonYAML(t, "max_concurrent: 3\nexecutors:\n  - name: pi\n    adapter: pi\n    max_concurrent: 1\n")

	// A genuine long-lived child process so identity-verified "alive" runs end
	// to end (real Signal(0) + real probe), not a stub.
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

	entries := []runtimeregistry.Entry{
		{
			WorkerID:    "worker-live-abc",
			PID:         cmd.Process.Pid,
			StartedAt:   id.StartedAt,
			Exe:         id.Exe,
			ProjectRoot: root,
			Mode:        runtimeregistry.ModeHeadless,
		},
		{
			// PID 0 is never alive, so this renders dead deterministically. It
			// records no project root, so it must not be labelled as bound to
			// the lister's project.
			WorkerID: "worker-dead-xyz",
			PID:      0,
			Mode:     runtimeregistry.ModeForeground,
		},
	}
	tool := executionWorkerToolWithSources(t, root, entries, nil)

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}
	parsed := decodeWorkersResponse(t, daemonResultText(t, result))

	if parsed.Count != 2 || len(parsed.Workers) != 2 {
		t.Fatalf("want 2 workers, got count=%d workers=%+v", parsed.Count, parsed.Workers)
	}
	if parsed.LiveCount != 1 {
		t.Fatalf("live_count = %d, want 1", parsed.LiveCount)
	}
	byID := map[string]string{}
	for _, w := range parsed.Workers {
		byID[w.WorkerID] = w.Status
		if w.Source != "local" {
			t.Fatalf("worker %q source = %q, want local", w.WorkerID, w.Source)
		}
		if w.Labels["class"] != "self-hosted" {
			t.Errorf("worker %q labels[class] = %q, want self-hosted", w.WorkerID, w.Labels["class"])
		}
		wantRoot := root
		if w.WorkerID == "worker-dead-xyz" {
			wantRoot = ""
		}
		if w.Labels["project_root"] != wantRoot {
			t.Errorf("worker %q labels[project_root] = %q, want %q", w.WorkerID, w.Labels["project_root"], wantRoot)
		}
		if w.Labels["mode"] == "" {
			t.Errorf("worker %q labels[mode] missing", w.WorkerID)
		}
	}
	if byID["worker-live-abc"] != "alive" {
		t.Fatalf("worker-live-abc status = %q, want alive", byID["worker-live-abc"])
	}
	if byID["worker-dead-xyz"] != "dead" {
		t.Fatalf("worker-dead-xyz status = %q, want dead", byID["worker-dead-xyz"])
	}
}

// TestDaemonWorkers_UnparseableConfigIsAnError: a daemon.yaml that cannot be
// parsed must error and name the file, never silently fall back to defaults.
func TestDaemonWorkers_UnparseableConfigIsAnError(t *testing.T) {
	root := writeDaemonYAML(t, "executors: [this is not valid yaml")
	tool := executionWorkerToolWithSources(t, root, nil, nil)

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if !result.IsError {
		t.Fatalf("want error for unparseable daemon.yaml, got: %s", daemonResultText(t, result))
	}
	text := daemonResultText(t, result)
	if !contains(text, "daemon.yaml") {
		t.Fatalf("error does not name daemon.yaml: %q", text)
	}
}

// TestLaneSnapshotFromConfiguredExecutors verifies the lane hint's LocalEngines
// now come from the CONFIGURED executors, not the boot registry, and name the
// executor (what a dispatch's --executor selects), not its adapter.
func TestLaneSnapshotFromConfiguredExecutors(t *testing.T) {
	root := writeDaemonYAML(t, "max_concurrent: 3\nexecutors:\n  - name: reviewer\n    adapter: pi\n    max_concurrent: 1\n")
	lister := mcp.NewLocalWorkerListerWithSources(
		root,
		func() ([]runtimeregistry.Entry, error) { return nil, nil },
		nil,
	)
	workers, err := lister.ListWorkers(context.Background())
	if err != nil {
		t.Fatalf("ListWorkers: %v", err)
	}
	snap := mcp.SnapshotFromWorkers(workers)
	if len(snap.LocalEngines) != 1 || snap.LocalEngines[0] != "reviewer" {
		t.Fatalf("LocalEngines = %v, want [reviewer] (configured executor name)", snap.LocalEngines)
	}
}

// TestConfiguredExecutorsFromLoadConfigOrder proves the configured rows follow
// daemon.LoadConfig order (which is the daemon.yaml order).
func TestConfiguredExecutorsFromLoadConfigOrder(t *testing.T) {
	root := writeDaemonYAML(t, "max_concurrent: 4\nexecutors:\n  - name: zeta\n    adapter: pi\n    max_concurrent: 1\n  - name: alpha\n    adapter: pi\n    max_concurrent: 1\n")
	cfg, err := daemon.LoadConfig(root)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Executors) != 2 || cfg.Executors[0].Name != "zeta" || cfg.Executors[1].Name != "alpha" {
		t.Fatalf("LoadConfig executors = %+v, want [zeta alpha]", cfg.Executors)
	}
	tool := executionWorkerToolWithSources(t, root, nil, nil)
	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}
	parsed := decodeWorkersResponse(t, daemonResultText(t, result))
	if len(parsed.ConfiguredExecutors) != 2 ||
		parsed.ConfiguredExecutors[0].Name != "zeta" ||
		parsed.ConfiguredExecutors[1].Name != "alpha" {
		t.Fatalf("configured_executors = %+v, want config order [zeta alpha]", parsed.ConfiguredExecutors)
	}
}

// TestDaemonWorkers_ListingLeavesProjectTreeClean pins that the PRODUCTION lister
// (default runtime registry + daemon.LoadConfig) is a pure read. Every
// worker-lane-aware tool call lists workers, and e2e/isolated runs point HOME at
// the project checkout, so a read that created the registry dir or its lock file
// dirtied the tree and a deploy git_state check refused it (gate wb23).
func TestDaemonWorkers_ListingLeavesProjectTreeClean(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := writeDaemonYAML(t, "executors:\n  - name: pi\n    adapter: pi\n    max_concurrent: 1\n")
	t.Setenv("HOME", root)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q")
	git("-c", "user.email=t@example.test", "-c", "user.name=t", "add", ".")
	git("-c", "user.email=t@example.test", "-c", "user.name=t", "commit", "-qm", "init")

	tool := mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{WorkerLister: mcp.NewLocalWorkerListerWithRoot(root, runtimepath.Capture())}, nil)
	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}
	if dirty := git("status", "--porcelain", "-uall"); dirty != "" {
		t.Fatalf("listing workers wrote into the project tree:\n%s", dirty)
	}
}

// plainWorkerLister implements only WorkerLister (no RowLister), the shape of a
// remote fleet querier.
type plainWorkerLister []mcp.WorkerInfo

func (l plainWorkerLister) ListWorkers(context.Context) ([]mcp.WorkerInfo, error) { return l, nil }

// TestDaemonWorkers_PlainListerNeverReportsConfiguredRowsAsWorkers keeps the
// workers array to live or fleet processes on the non-RowLister path too: a
// lister that returns a configured-executor row must not have it counted as a
// worker.
func TestDaemonWorkers_PlainListerNeverReportsConfiguredRowsAsWorkers(t *testing.T) {
	tool := mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{WorkerLister: plainWorkerLister{
		{WorkerID: "fleet-1", Status: "alive", Source: "remote"},
		{WorkerID: "pi", Source: mcp.SourceConfigured},
	}}, nil)
	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}
	parsed := decodeWorkersResponse(t, daemonResultText(t, result))
	if parsed.Count != 1 || len(parsed.Workers) != 1 || parsed.Workers[0].WorkerID != "fleet-1" {
		t.Fatalf("workers = %+v (count %d), want only fleet-1", parsed.Workers, parsed.Count)
	}
}

// TestDaemonWorkers_LiveCountIncludesOnlineFleetWorkers: remote and cloud
// workers report provider statuses ("online", "idle", ...), not the local
// roster's "alive". live_count must count every worker that is up, whichever
// source reported it.
func TestDaemonWorkers_LiveCountIncludesOnlineFleetWorkers(t *testing.T) {
	tool := mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{WorkerLister: plainWorkerLister{
		{WorkerID: "fleet-online", Status: "online", Source: "cloud"},
		{WorkerID: "fleet-idle", Status: "idle", Source: "remote"},
		{WorkerID: "fleet-offline", Status: "offline", Source: "cloud"},
	}}, nil)
	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}
	parsed := decodeWorkersResponse(t, daemonResultText(t, result))
	if parsed.Count != 3 || parsed.LiveCount != 2 {
		t.Fatalf("count = %d, live_count = %d; want 3 and 2 (online + idle)", parsed.Count, parsed.LiveCount)
	}
}
