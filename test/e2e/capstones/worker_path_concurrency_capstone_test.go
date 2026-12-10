//go:build unix

package capstones

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const concurrencyDaemonConfig = "max_concurrent: 2\nexecutors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 2\nworker:\n  poll_interval: 50ms\n  backoff_max: 100ms\n"

func concurrencyWorkflow(gateName, policy string) string {
	binding := ""
	if policy != "" {
		binding = "   on_unavailable: " + policy + "\n"
	}
	return fmt.Sprintf(`process: {name: concurrency}
initial: in_progress
states:
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: in_progress, to: [completed]}
gate_bindings:
 - transition: {from: in_progress, to: completed}
   gate: %s
%sgates:
  %s: {}
`, gateName, binding, gateName)
}

type concurrencyCapstone struct {
	t                                  *testing.T
	env                                *e2eutil.LocalWorkerEnv
	binary, barrier, project, repoRoot string
	reader                             *e2eutil.WorkerConcurrencyReader
	calls                              []string
	judgeCalls                         atomic.Int32
	judgeMode                          atomic.Int32
	judge                              *httptest.Server
	guardFreshness                     bool
}

func newConcurrencyCapstone(t *testing.T, verification bool) *concurrencyCapstone {
	t.Helper()
	binary := e2eutil.ResolveCapstoneBinary(t).Binary
	env := e2eutil.NewLocalWorkerEnvWithBinary(t, binary, 0, concurrencyDaemonConfig, "WEFT_LOG_LEVEL=INFO", "WEFT_BUNDLED_PLUGIN_CACHE=")
	repoRoot, err := executor.CanonicalWorktreePath(env.Root)
	if err != nil {
		t.Fatal(err)
	}
	f := &concurrencyCapstone{t: t, env: env, binary: binary, repoRoot: repoRoot, barrier: filepath.Join(env.Home, "concurrency", "barriers")}
	e2eutil.WorkerConcurrencyWrite(t, filepath.Join(f.barrier, "fixture"), nil, 0600)
	t.Cleanup(func() { e2eutil.WorkerConcurrencyWrite(t, filepath.Join(f.barrier, "release-all"), nil, 0600) })
	e2eutil.WorkerConcurrencyWrite(t, filepath.Join(env.Root, "bin", "codex"), []byte(e2eutil.WorkerConcurrencyEngineScript), 0700)
	workflow := concurrencyWorkflow("llm_review", "")
	if verification {
		workflow = concurrencyWorkflow("verification", "")
		e2eutil.SeedAFVerificationWorkspaceAt(t, env.Root)
		realGo, err := exec.LookPath("go")
		if err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf("#!/bin/sh\nset -eu\npwd > %s/gate.$$.cwd\nexec %s \"$@\"\n", concurrencyShell(f.barrier), concurrencyShell(realGo))
		e2eutil.WorkerConcurrencyWrite(t, filepath.Join(env.Root, "bin", "go"), []byte(script), 0700)
	} else {
		f.judgeMode.Store(1)
		f.judge = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.judgeCalls.Add(1)
			if f.judgeMode.Load() == 0 {
				http.Error(w, "controlled provider unavailable", http.StatusServiceUnavailable)
				return
			}
			e2eutil.WriteReviewGateVerdict(w, r, true)
		}))
		t.Cleanup(f.judge.Close)
		manifest := fmt.Sprintf(`{"name":"concurrency-judge","version":"0.1.0","transport":"http","endpoint":%q,"components":{"review":{"enabled":true,"handles_gate_types":["llm_review"],
		"config":{"review_kind_by_type":{"llm_review":["change"]}}}}}`, f.judge.URL)
		e2eutil.WorkerConcurrencyWrite(t, filepath.Join(env.Root, ".weft", "plugins", "concurrency-judge", "plugin.yaml"), []byte(manifest), 0600)
	}
	e2eutil.WorkerConcurrencyWrite(t, filepath.Join(env.Root, ".weft", "process.yaml"), []byte(workflow), 0600)
	f.git("init", "-q")
	f.git("add", ".weft/process.yaml")
	f.git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "concurrency fixture")
	versionCmd := exec.Command(binary, "--version") // #nosec G702 -- attribute the test-selected assembled binary in the isolated project root.
	versionCmd.Dir = env.Root
	versionCmd.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath, "WEFT_LOG_LEVEL=INFO", "WEFT_BUNDLED_PLUGIN_CACHE=")
	version, err := versionCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("selected binary identity: %v\n%s", err, version)
	}
	t.Logf("selected binary %s:\n%s", binary, version)
	f.project = env.CreateProject(t, "worker path concurrency")
	t.Cleanup(func() {
		if t.Failed() {
			for _, event := range f.calls {
				t.Log(event)
			}
			artifactPath := filepath.Join(env.Home, "concurrency")
			artifactRoot, err := os.OpenRoot(artifactPath)
			if err != nil {
				t.Logf("artifact root %s: %v", artifactPath, err)
				return
			}
			defer func() { _ = artifactRoot.Close() }()
			artifactFS := artifactRoot.FS()
			_ = fs.WalkDir(artifactFS, ".", func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					data, _ := fs.ReadFile(artifactFS, path)
					t.Logf("artifact %s:\n%s", filepath.Join(artifactPath, path), data)
				}
				return nil
			})
		}
	})
	return f
}
func concurrencyShell(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func (f *concurrencyCapstone) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.env.Root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
func (f *concurrencyCapstone) tool(tool string, args map[string]any, out any) {
	f.t.Helper()
	raw := f.env.MCP.CallTool(tool, args)
	f.calls = append(f.calls, fmt.Sprintf("%s %v full=%s", tool, args, raw))
	if f.guardFreshness {
		f.assertGuardedResponse(raw)
	}
	text := e2eutil.ToolText(f.t, raw)
	if out != nil {
		if err := json.Unmarshal([]byte(text), out); err != nil {
			f.t.Fatalf("public read: %v full=%s", err, raw)
		}
	}
}

// Check the response, because TestMain normally forces the freshness opt-out.
func (f *concurrencyCapstone) assertGuardedResponse(raw json.RawMessage) {
	f.t.Helper()
	result := e2eutil.ParseToolResult(f.t, raw)
	if len(result.Content) < 2 {
		f.t.Fatalf("guarded response missing envelope: %s", raw)
	}
	var envelope struct {
		Freshness struct {
			State string `json:"freshness"`
			Mode  string `json:"evaluation_mode"`
			Scope string `json:"currency_scope"`
			PID   int    `json:"pid"`
		} `json:"daemon_freshness"`
	}
	if err := json.Unmarshal([]byte(result.Content[len(result.Content)-1].Text), &envelope); err != nil {
		f.t.Fatal(err)
	}
	if envelope.Freshness.State != "current" || envelope.Freshness.Mode != "source" || envelope.Freshness.Scope != "source_revision" || envelope.Freshness.PID != f.env.MCP.Cmd.Process.Pid {
		f.t.Fatalf("guarded MCP must prove source currency for the launched PID: %s", raw)
	}
}

func (f *concurrencyCapstone) task(id string) map[string]any {
	var task map[string]any
	f.tool("tasks", map[string]any{"action": "get", "task_id": id}, &task)
	if task["id"] != id {
		f.t.Fatal("task read instrument: identity mismatch")
	}
	return task
}
func (f *concurrencyCapstone) enqueue(title string) string {
	id := f.env.CreateTask(f.t, f.project, title, "LOCAL_WORKER_SUCCESS")
	f.env.EnqueueTask(f.t, id, "codex")
	return id
}
func (f *concurrencyCapstone) launch(epoch string, headless bool) *e2eutil.WorkerConcurrencyEpoch {
	return e2eutil.StartWorkerConcurrencyEpoch(f.t, f.binary, f.env, epoch, headless, "E2E_ENGINE_BARRIER="+f.barrier, "E2E_ENGINE_WORKTREE_MARKER=1")
}
func (f *concurrencyCapstone) waitStatus(id, status string) {
	e2eutil.WorkerConcurrencyWait(f.t, "task settle: "+id+" did not reach "+status, func() bool { task := f.task(id); f.queue(id); return task["status"] == status })
}
func (f *concurrencyCapstone) invocations(count int) []string {
	var inv []string
	e2eutil.WorkerConcurrencyWait(f.t, "two-live-acquisitions: second engine not ready before first release", func() bool { inv = e2eutil.WorkerConcurrencyInvocations(f.t, f.barrier); return len(inv) >= count })
	if len(inv) != count {
		f.t.Fatalf("execution ledger: got %d invocations want %d", len(inv), count)
	}
	return inv
}
func (f *concurrencyCapstone) release(inv string) {
	e2eutil.WorkerConcurrencyWrite(f.t, filepath.Join(inv, "release"), nil, 0600)
}
func (f *concurrencyCapstone) queue(id string) []map[string]any {
	var rows []map[string]any
	for offset := 0; ; {
		var page struct {
			Items      []map[string]any `json:"items"`
			Pagination struct {
				HasMore bool `json:"has_more"`
			} `json:"pagination"`
		}
		f.tool("tasks", map[string]any{"action": "list_queue", "all_projects": true, "task_id": id, "limit": 100, "offset": offset}, &page)
		rows = append(rows, page.Items...)
		if !page.Pagination.HasMore {
			return rows
		}
		offset += len(page.Items)
		if len(page.Items) == 0 {
			f.t.Fatal("queue read: empty page claims more rows")
		}
	}
}
func (f *concurrencyCapstone) audits(id string, want int) []e2eutil.GateEvaluation {
	f.t.Helper()
	rows, err := e2eutil.ReadGateEvaluationsMCP(f.env.MCP, id)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(rows) != want {
		f.t.Fatalf("audit bijection: got %d evaluations want %d", len(rows), want)
	}
	seen, semantics := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		key := fmt.Sprintf("%s/%s/%s/%s/%d/%s", row.TaskID, row.GateName, row.FromState, row.ToState, row.Attempt, row.Outcome)
		if row.EvaluationID == "" || seen[row.EvaluationID] || semantics[key] {
			f.t.Fatal("audit bijection: extra semantic evaluation")
		}
		seen[row.EvaluationID] = true
		semantics[key] = true
	}
	return rows
}
func (f *concurrencyCapstone) sessions(id string) []map[string]any {
	if f.reader == nil {
		f.reader = e2eutil.NewWorkerConcurrencyReader(f.t, f.env)
	}
	var all []map[string]any
	for offset := 0; ; offset += 2 {
		var page []map[string]any
		f.reader.Call("storage", "list", map[string]any{"entity": "work_sessions", "filter": map[string]any{"task_id": id, "limit": 2, "offset": offset}}, &page)
		all = append(all, page...)
		for _, session := range page {
			if session["task_id"] != id || session["repo_root"] != f.repoRoot {
				f.t.Fatalf("session instrument: task/root mismatch: want task=%s repo_root=%s got=%+v", id, f.repoRoot, session)
			}
			if session["status"] == "active" {
				if f.activeMap()[session["id"].(string)] != id {
					f.t.Fatal("session instrument: active saved ID absent from daemon map")
				}
			}
		}
		if len(page) < 2 {
			return all
		}
	}
}
func (f *concurrencyCapstone) closed(id string, expected map[string]string) {
	f.t.Helper()
	sessions := f.sessions(id)
	active := f.activeMap()
	if len(sessions) == 0 || len(sessions) != len(expected) {
		f.t.Fatalf("session instrument: terminal session set mismatch: expected=%v got=%+v", expected, sessions)
	}
	for _, session := range sessions {
		if active[session["id"].(string)] != "" {
			f.t.Fatal("session closure: terminal session still active")
		}
		metadata, ok := session["metadata"].(map[string]any)
		if session["status"] != "ended" || session["ended_at"] == nil {
			f.t.Fatalf("session closure: terminal session still active: %+v", session)
		}
		reason, known := expected[session["id"].(string)]
		if !known || !ok || metadata["terminal_reason"] != reason {
			f.t.Fatalf("session closure: terminal reason mismatch: session=%s want=%q got=%+v", session["id"], reason, metadata)
		}
	}
}
func concurrencyEscalationEnvelope(t *testing.T, envelope map[string]json.RawMessage, required ...string) {
	t.Helper()
	allowed := map[string]bool{"pattern_guidance": true}
	for _, key := range required {
		allowed[key] = true
		raw, ok := envelope[key]
		if !ok || string(raw) == "null" {
			t.Fatalf("escalation instrument: missing envelope key %q", key)
		}
	}
	for key := range envelope {
		if !allowed[key] {
			t.Fatalf("escalation instrument: unexpected envelope key %q", key)
		}
	}
}
func (f *concurrencyCapstone) pending(id string) []escalation.Escalation {
	var envelope map[string]json.RawMessage
	f.tool("tasks", map[string]any{"action": "list_escalations", "task_id": id}, &envelope)
	concurrencyEscalationEnvelope(f.t, envelope, "data")
	var out []escalation.Escalation
	if err := json.Unmarshal(envelope["data"], &out); err != nil {
		f.t.Fatalf("escalation instrument: malformed data: %v", err)
	}
	// This action is unpaginated; independently check the public daemon count.
	var daemonEnvelope map[string]json.RawMessage
	f.tool("daemon", map[string]any{"action": "list_escalations"}, &daemonEnvelope)
	concurrencyEscalationEnvelope(f.t, daemonEnvelope, "escalations", "count")
	var rows []escalation.Escalation
	var count int
	if err := json.Unmarshal(daemonEnvelope["escalations"], &rows); err != nil {
		f.t.Fatalf("escalation instrument: malformed daemon rows: %v", err)
	}
	if err := json.Unmarshal(daemonEnvelope["count"], &count); err != nil || count != len(rows) || count < 0 {
		f.t.Fatalf("escalation instrument: daemon total mismatch: count=%s rows=%d error=%v", daemonEnvelope["count"], len(rows), err)
	}
	expected, seen := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		if row.ID == "" || row.TaskID == "" || seen[row.ID] {
			f.t.Fatal("escalation instrument: invalid or duplicate daemon identity")
		}
		seen[row.ID] = true
		if row.TaskID == id {
			expected[row.ID] = true
		}
	}
	for _, row := range out {
		if row.TaskID != id || row.ResolvedAt != nil || !expected[row.ID] {
			f.t.Fatal("escalation instrument: extra or invalid task escalation")
		}
		delete(expected, row.ID)
	}
	if len(expected) != 0 {
		f.t.Fatal("escalation instrument: incomplete task escalation list")
	}
	return out
}
func (f *concurrencyCapstone) freshMCP() {
	e2eutil.CloseWorkerConcurrencyMCP(f.t, f.env.MCP)
	f.env.MCP = e2eutil.StartMCPWithBinary(f.t, f.binary, f.env.DBPath, f.env.Root, e2eutil.BuildTestEnv(f.env.Home, f.env.DBPath, "PATH="+f.env.PathEnv, "WEFT_LOG_LEVEL=INFO", "WEFT_BUNDLED_PLUGIN_CACHE=")...)
}
func TestWorkerPathConcurrencyCapstone(t *testing.T) {
	t.Run("HostPersistentIsolation", concurrencyHostIsolation)
	t.Run("RedispatchRecordedEngine", concurrencyRedispatchEngine)
	t.Run("WorkerCrashLogs", concurrencyWorkerCrash)
	t.Run("SessionsCloseCompletionBlockSupersession", concurrencySessions)
	t.Run("HumanEscalationRetentionAcrossRestart", concurrencyRetention)
}
func concurrencyHostIsolation(t *testing.T) {
	f := newConcurrencyCapstone(t, true)
	epoch := f.launch("isolation", false)
	a, b := f.enqueue("first"), f.enqueue("second")
	inv := f.invocations(2)
	roots := map[string]bool{}
	for _, path := range inv {
		data, err := os.ReadFile(filepath.Join(path, "cwd"))
		if err != nil {
			t.Fatal(err)
		}
		root := strings.TrimSpace(string(data))
		canonical, err := filepath.EvalSymlinks(f.env.Root)
		if err != nil {
			t.Fatal(err)
		}
		if root == canonical || roots[root] {
			t.Fatal("isolated-workspaces: engine cwd not distinct")
		}
		roots[root] = true
		marker, err := os.ReadFile(filepath.Join(root, "invocation-marker")) // #nosec G703 -- root is the cwd receipt from the fixture-owned engine; read its isolation marker.
		if err != nil || strings.TrimSpace(string(marker)) != path {
			t.Fatal("workspace instrument: owned marker absent")
		}
		pidRaw, err := os.ReadFile(filepath.Join(path, "pid"))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(pidRaw)))
		if err != nil || !e2eutil.PidAlive(pid) {
			t.Fatal("process instrument: held engine not live")
		}
	}
	sessionIDs := map[string]string{}
	for _, id := range []string{a, b} {
		rows := f.queue(id)
		if len(rows) != 1 || rows[0]["state"] != "leased" || rows[0]["lease_holder"] != epoch.Entry.WorkerID {
			t.Fatal("two-live-acquisitions: public lease identity missing")
		}
		sessions := f.sessions(id)
		if len(sessions) != 1 || sessions[0]["status"] != "active" {
			t.Fatal("session instrument: active acquisition missing")
		}
		sessionIDs[id] = sessions[0]["id"].(string)
	}
	for _, path := range inv {
		f.release(path)
	}
	f.waitStatus(a, "completed")
	f.waitStatus(b, "completed")
	epoch.Stop()
	if len(e2eutil.WorkerConcurrencyInvocations(t, f.barrier)) != 2 {
		t.Fatal("execution ledger: task executed twice")
	}
	for _, id := range []string{a, b} {
		f.audits(id, 1)
		f.closed(id, map[string]string{sessionIDs[id]: "task_completed"})
		rows := f.queue(id)
		if len(rows) != 1 || rows[0]["terminal_kind"] != "completed" {
			t.Fatal("terminal queue: healthy completion missing")
		}
	}
	matches, err := filepath.Glob(filepath.Join(f.barrier, "gate.*.cwd"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		seen[strings.TrimSpace(string(data))] = true
	}
	for root := range roots {
		if !seen[root] {
			t.Fatal("gate workspace: verification did not observe engine cwd")
		}
	}
}
func concurrencyRedispatchEngine(t *testing.T) {
	guarded := os.Getenv("WEFT_CAPSTONE_BINARY") != ""
	if guarded {
		t.Setenv("WEFT_MCP_DISABLE_STALENESS_CHECK", "0")
	}
	f := newConcurrencyCapstone(t, false)
	f.guardFreshness = guarded
	f.judgeMode.Store(0)
	epoch := f.launch("redispatch", false)
	id := f.enqueue("gate unavailable")
	first := f.invocations(1)
	sessions := f.sessions(id)
	if len(sessions) != 1 || sessions[0]["status"] != "active" {
		t.Fatal("session instrument: escalation session not active")
	}
	originalSession := sessions[0]["id"].(string)
	f.release(first[0])
	f.waitStatus(id, "escalated")
	f.freshMCP()
	pending := f.pending(id)
	if len(pending) != 1 {
		t.Fatal("redispatch instrument: expected one escalation")
	}
	recordedEngine := pending[0].Metadata["engine"]
	if strings.TrimSpace(recordedEngine) == "" || recordedEngine != "codex" {
		t.Fatal("redispatch instrument: recorded engine missing")
	}
	before := f.audits(id, 1)
	if before[0].Outcome != "unavailable" || before[0].Engine != recordedEngine || f.judgeCalls.Load() == 0 {
		t.Fatal("redispatch instrument: real unavailable gate missing")
	}
	f.closed(id, map[string]string{originalSession: "task_escalated"})
	f.judgeMode.Store(1)
	var out map[string]any
	f.tool("daemon", map[string]any{"action": "redispatch", "task_id": id, "model": "gpt-5"}, &out)
	if out["status"] != "redispatched" {
		t.Fatal("redispatch admission: request refused")
	}
	all := f.invocations(2)
	var successor string
	for _, path := range all {
		if path != first[0] {
			successor = path
		}
	}
	if successor == "" {
		t.Fatal("redispatch instrument: successor invocation missing")
	}
	for _, invocation := range []string{first[0], successor} {
		raw, err := os.ReadFile(filepath.Join(invocation, "executable"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := filepath.EvalSymlinks(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		want, err := filepath.EvalSymlinks(filepath.Join(f.env.Root, "bin", recordedEngine))
		if err != nil || got != want {
			t.Fatal("redispatch engine: selected executable differs from recorded engine")
		}
	}
	resumedSession, ok := out["session_id"].(string)
	if !ok || resumedSession == "" || resumedSession == originalSession {
		t.Fatal("session instrument: redispatch session receipt missing")
	}
	if session := f.session(id, resumedSession); session["status"] != "active" || session["execution_source"] != "daemon.redispatch" {
		t.Fatal("session instrument: redispatch successor not active")
	}
	f.release(successor)
	f.waitStatus(id, "completed")
	epoch.Stop()
	after := f.audits(id, 2)
	if after[1].Outcome != "passed" || after[1].Engine != recordedEngine {
		t.Fatal("redispatch engine: successor did not use recorded engine")
	}
	if len(e2eutil.WorkerConcurrencyInvocations(t, f.barrier)) != 2 {
		t.Fatal("redispatch exactly once: extra engine invocation")
	}
	f.closed(id, map[string]string{originalSession: "task_escalated", resumedSession: "task_completed"})
}
func concurrencyWorkerCrash(t *testing.T) {
	f := newConcurrencyCapstone(t, false)
	epoch := f.launch("crash", true)
	f.enqueue("crash while executing")
	inv := f.invocations(1)
	rawPID, err := os.ReadFile(filepath.Join(inv[0], "pid"))
	if err != nil {
		t.Fatal(err)
	}
	enginePID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || enginePID <= 1 || !e2eutil.PidAlive(enginePID) {
		t.Fatal("crash process control: owned engine not live")
	}
	var stopEngineOnce sync.Once
	stopEngine := func() {
		stopEngineOnce.Do(func() {
			if err := syscall.Kill(-enginePID, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
				t.Errorf("owned engine cleanup: %v", err)
			}
			e2eutil.WorkerConcurrencyWait(t, "worker crash cleanup: owned engine still live", func() bool { return !e2eutil.PidAlive(enginePID) })
		})
	}
	t.Cleanup(stopEngine)
	public := func(lines int) string {
		cmd := exec.Command(f.binary, "worker", "logs", epoch.Entry.WorkerID, "--lines", strconv.Itoa(lines))
		cmd.Dir = f.env.Root
		cmd.Env = e2eutil.BuildTestEnv(f.env.Home, f.env.DBPath, "WEFT_LOG_LEVEL=INFO", "PATH="+f.env.PathEnv)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("public worker logs: %v\n%s", err, out)
		}
		return string(out)
	}
	e2eutil.WorkerConcurrencyWait(t, "worker log instrument: executing-task INFO missing", func() bool { return strings.Contains(public(1000), "executing task") })
	ordinary, err := os.ReadFile(epoch.Entry.LogPath)
	if err != nil || !strings.Contains(string(ordinary), "executing task") {
		t.Fatal("worker log instrument: headless sink positive control absent")
	}
	command, found, err := e2eutil.ProcessCommand(epoch.Cmd.Process.Pid)
	if err != nil || !found || !strings.Contains(command, f.binary) {
		t.Fatalf("owned crash child fingerprint: command=%q error=%v", command, err)
	}
	root, err := executor.CanonicalWorktreePath(f.env.Root)
	if err != nil {
		t.Fatal(err)
	}
	if epoch.Entry.ProjectRoot != root || epoch.Entry.StartedAt.IsZero() {
		t.Fatal("owned crash child fingerprint: registry root/start missing")
	}
	if err := epoch.Cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	e2eutil.WorkerConcurrencyWait(t, "worker crash: owned child did not exit", func() bool {
		select {
		case <-epoch.Exited:
			return true
		default:
			return false
		}
	})
	if epoch.WaitErr() == nil {
		t.Fatal("worker crash instrument: fatal child unexpectedly succeeded")
	}
	// The detached collector persists the dump after the worker is gone. Its
	// receipt, not the worker's exit, says the crash file is complete.
	e2eutil.WorkerConcurrencyWait(t, "worker crash logs: crash capture receipt incomplete", func() bool {
		raw, err := os.ReadFile(epoch.Entry.LogPath + logsink.CaptureReceiptSuffix)
		var receipt struct {
			Crash string `json:"crash"`
		}
		return err == nil && json.Unmarshal(raw, &receipt) == nil && receipt.Crash == "complete"
	})
	crash, err := os.ReadFile(logsink.CrashPath(epoch.Entry.LogPath))
	if err != nil || !strings.Contains(string(crash), "goroutine ") {
		t.Fatal("worker crash logs: crash section missing")
	}
	// SetCrashOutput copies the fatal dump to stderr as well as the crash pipe,
	// so the ordinary log also holds the whole dump, one line per frame. Its
	// length grows with the live goroutine count, which rises under load, so a
	// fixed tail can hold only dump frames. Read the whole ordinary record.
	ordinaryAfterCrash, err := os.ReadFile(epoch.Entry.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	logs := public(strings.Count(string(ordinaryAfterCrash), "\n") + 1)
	if !strings.Contains(logs, "crash") || !strings.Contains(logs, "goroutine ") || !strings.Contains(logs, "executing task") {
		t.Fatal("worker crash logs: crash section missing")
	}
	stopEngine()
	epoch.Stop()
}

func (f *concurrencyCapstone) session(id, sessionID string) map[string]any {
	f.t.Helper()
	for _, session := range f.sessions(id) {
		if session["id"] == sessionID {
			return session
		}
	}
	f.t.Fatal("session instrument: exact saved session missing")
	return nil
}
func (f *concurrencyCapstone) activeMap() map[string]string {
	var out struct {
		PolicyOwner string `json:"policy_owner"`
		Error       string `json:"provenance_error"`
		Active      []struct {
			ID     string `json:"active_session_id"`
			TaskID string `json:"task_id"`
		} `json:"active_work_sessions"`
	}
	f.tool("worker", map[string]any{"action": "list", "view": "registry"}, &out)
	if out.Error != "" || out.PolicyOwner == "" {
		f.t.Fatalf("daemon session instrument: provenance unavailable: %+v", out)
	}
	active := map[string]string{}
	for _, row := range out.Active {
		if row.ID != "" {
			active[row.ID] = row.TaskID
		}
	}
	return active
}
func concurrencySessions(t *testing.T) {
	f := newConcurrencyCapstone(t, false)
	epoch := f.launch("sessions", false)
	unrelated := f.env.CreateTask(t, f.project, "unrelated active control", "LOCAL_WORKER_SUCCESS")
	unrelatedControl := f.prepareSession(unrelated, "unrelated-control", "").mustOpen()
	unrelatedSession := unrelatedControl.grant.SessionID
	unrelatedOwner := f.liveSessionProof(unrelated, unrelatedSession)
	if f.session(unrelated, unrelatedSession)["status"] != "active" || f.activeMap()[unrelatedSession] != unrelated {
		t.Fatal("session instrument: unrelated active control missing")
	}
	complete := f.enqueue("completion session")
	inv := f.invocations(1)
	sessions := f.sessions(complete)
	if len(sessions) != 1 || sessions[0]["status"] != "active" {
		t.Fatal("session instrument: completion not active")
	}
	f.release(inv[0])
	f.waitStatus(complete, "completed")
	f.closed(complete, map[string]string{sessions[0]["id"].(string): "task_completed"})
	f.judgeMode.Store(0)
	e2eutil.WorkerConcurrencyWrite(t, filepath.Join(f.env.Root, ".weft", "process.yaml"), []byte(concurrencyWorkflow("llm_review", "fail")), 0600)
	blocked := f.enqueue("blocked session")
	inv = f.invocations(2)
	blockedSessions := f.sessions(blocked)
	if len(blockedSessions) != 1 || blockedSessions[0]["status"] != "active" {
		t.Fatal("session instrument: blocked session not active")
	}
	for _, path := range inv {
		if _, err := os.Stat(filepath.Join(path, "release")); os.IsNotExist(err) {
			f.release(path)
		}
	}
	f.waitStatus(blocked, "blocked")
	f.closed(blocked, map[string]string{blockedSessions[0]["id"].(string): "task_blocked"})
	f.judgeMode.Store(1)
	e2eutil.WorkerConcurrencyWrite(t, filepath.Join(f.env.Root, ".weft", "process.yaml"), []byte(concurrencyWorkflow("llm_review", "")), 0600)
	bound := f.enqueue("bound supersession")
	boundInvocations := f.invocations(3)
	var boundRoot, boundInvocation string
	for _, path := range boundInvocations {
		if _, err := os.Stat(filepath.Join(path, "release")); os.IsNotExist(err) {
			data, err := os.ReadFile(filepath.Join(path, "cwd"))
			if err != nil {
				t.Fatal(err)
			}
			boundRoot = strings.TrimSpace(string(data))
			boundInvocation = path
		}
	}
	rawRecord, err := os.ReadFile(filepath.Join(filepath.Dir(boundRoot), "record.json")) // #nosec G703 -- boundRoot is the fixture engine cwd; inspect its adjacent managed acquisition record.
	if err != nil {
		t.Fatal(err)
	}
	var boundRecord executor.WorktreeRecord
	if err = json.Unmarshal(rawRecord, &boundRecord); err != nil {
		t.Fatal(err)
	}
	oldSessions := f.sessions(bound)
	if len(oldSessions) != 1 {
		t.Fatal("session supersession instrument: old session count")
	}
	old := oldSessions[0]
	metadata, ok := old["metadata"].(map[string]any)
	if !ok || metadata["lease_execution_id"] == nil || metadata["lease_execution_id"] == "" {
		t.Fatal("session supersession instrument: bound execution missing")
	}
	canonicalRoot, err := executor.CanonicalWorktreePath(f.env.Root)
	if err != nil {
		t.Fatal(err)
	}
	if metadata["lease_queue_row_id"] != boundRecord.LeaseToken || metadata["lease_generation"] != boundRecord.LeaseGeneration || metadata["lease_root"] != canonicalRoot || metadata["lease_worker_id"] != epoch.Entry.WorkerID || metadata["escalation_id"] == "bound-supersession" {
		t.Fatal("session supersession instrument: actual binding mismatch")
	}
	boundOwner := f.liveSessionProof(bound, old["id"].(string))
	// Exclusive preliminary ownership (design :129/:139) replaces a deliberately removed behaviour (implicit supersession).
	boundAttempt := f.refuseSessionPreparation(bound, "bound-competing", boundOwner)
	// The exact live worker lease owns this accepted session's fenced terminal end.
	f.release(boundInvocation)
	f.waitStatus(bound, "completed")
	f.closed(bound, map[string]string{boundOwner.owner: "task_completed"})
	boundAttempt.releaseRefusedIntent()
	next := f.prepareSession(bound, "bound-successor", boundOwner.run).mustOpen()
	next.assertSuccessor(boundOwner, "acceptance")
	next.abandon()
	if f.session(bound, next.grant.SessionID)["status"] != "abandoned" || f.activeMap()[next.grant.SessionID] != "" {
		t.Fatal("explicit session end: replacement remains active")
	}

	unbound := f.env.CreateTask(t, f.project, "unbound supersession", "LOCAL_WORKER_SUCCESS")
	previous := f.prepareSession(unbound, "unbound-owner", "").mustOpen()
	initial := f.session(unbound, previous.grant.SessionID)
	meta := initial["metadata"].(map[string]any)
	if initial["status"] != "active" || meta["lease_execution_id"] != nil {
		t.Fatal("session exclusivity instrument: unbound session not pinned")
	}
	unboundOwner := f.liveSessionProof(unbound, previous.grant.SessionID)
	// Exclusive preliminary ownership (design :129/:139) replaces a deliberately removed behaviour (implicit supersession).
	unboundAttempt := f.refuseSessionPreparation(unbound, "unbound-competing", unboundOwner)
	previous.abandon()
	unboundAttempt.releaseRefusedIntent()
	fresh := f.prepareSession(unbound, "unbound-successor", unboundOwner.run).mustOpen()
	fresh.assertSuccessor(unboundOwner, "abandon")
	fresh.abandon()
	if f.session(unbound, fresh.grant.SessionID)["status"] != "abandoned" || f.activeMap()[fresh.grant.SessionID] != "" {
		t.Fatal("explicit session end: replacement remains active")
	}

	if f.session(unrelated, unrelatedSession)["status"] != "active" || f.activeMap()[unrelatedSession] != unrelated {
		t.Fatal("session instrument: closure swallowed unrelated control")
	}
	f.assertLiveOwner(unrelated, unrelatedOwner)
	unrelatedControl.abandon()
	epoch.Stop()
}

type concurrencyPruneReport struct {
	Source    string    `json:"source"`
	ScannedAt time.Time `json:"scanned_at"`
	Complete  bool      `json:"complete"`
	Retained  []struct {
		Task       string `json:"task"`
		LeaseID    string `json:"lease_id"`
		Generation string `json:"generation"`
		Reason     string `json:"reason"`
		Root       string `json:"root_path"`
	} `json:"retained"`
}

func (f *concurrencyCapstone) reportPath() string {
	source, err := executor.CanonicalWorktreePath(f.env.Root)
	if err != nil {
		f.t.Fatal(err)
	}
	return filepath.Join(e2eutil.WorkerRuntime(f.t, f.env.Home, e2eutil.BuildTestEnv(f.env.Home, "")).PruneReports(), fmt.Sprintf("%x.json", sha256.Sum256([]byte(source))))
}
func (f *concurrencyCapstone) report() concurrencyPruneReport {
	data, err := os.ReadFile(f.reportPath())
	if err != nil {
		f.t.Fatalf("prune report: %v", err)
	}
	var report concurrencyPruneReport
	if err = json.Unmarshal(data, &report); err != nil {
		f.t.Fatal(err)
	}
	if !report.Complete || report.ScannedAt.IsZero() {
		f.t.Fatalf("prune report: incomplete or deferred: %s", data)
	}
	return report
}
func (f *concurrencyCapstone) registration(spool string, epoch *e2eutil.WorkerConcurrencyEpoch, joined bool) e2eutil.WorkerConcurrencyProvider {
	var provider e2eutil.WorkerConcurrencyProvider
	e2eutil.WorkerConcurrencyWait(f.t, "registration boundary: successful provider receipt missing", func() bool {
		provider = e2eutil.WorkerConcurrencyRegistration(f.t, spool, epoch.Entry.WorkerID, joined)
		return provider.PID != 0
	})
	if !joined {
		descendants, err := e2eutil.DescendantPids(epoch.Cmd.Process.Pid)
		if err != nil {
			f.t.Fatal(err)
		}
		found := false
		for _, pid := range descendants {
			if pid == provider.PID {
				found = true
			}
		}
		if !found {
			f.t.Fatal("registration boundary: provider not owned by worker")
		}
	}
	return provider
}
func (f *concurrencyCapstone) summary(provider e2eutil.WorkerConcurrencyProvider, scanned, deleted, retained int, target string) {
	data, err := os.ReadFile(provider.Stderr)
	if err != nil {
		f.t.Fatal(err)
	}
	text := string(data)
	summary := []string{}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "worker startup worktree prune complete") {
			summary = append(summary, line)
		}
	}
	if len(summary) != 1 || !concurrencyLogLevel(summary[0], "INFO") {
		f.t.Fatalf("prune log control: expected one INFO summary in joined provider stderr:\n%s", text)
	}
	for _, fragment := range []string{fmt.Sprintf("scanned=%d", scanned), fmt.Sprintf("deleted=%d", deleted), fmt.Sprintf("retained=%d", retained), "deferred=0", "errors=0", "incomplete=false"} {
		if !regexp.MustCompile(`(?:^|\s)` + regexp.QuoteMeta(fragment) + `(?:\s|$)`).MatchString(summary[0]) {
			f.t.Fatalf("prune summary mismatch: missing %s in %s", fragment, summary[0])
		}
	}
	if target != "" {
		found := false
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "managed worktree retained") && concurrencyLogLevel(line, "WARN") && strings.Contains(line, target) && strings.Contains(line, "inspection-hold") {
				found = true
			}
		}
		if !found {
			f.t.Fatal("retention log control: target WARN absent from registration provider")
		}
	}
}
func (f *concurrencyCapstone) corroborate(count int) {
	f.judgeMode.Store(1)
	id := f.enqueue("corroborating dispatch")
	inv := f.invocations(count)
	for _, path := range inv {
		if _, err := os.Stat(filepath.Join(path, "release")); os.IsNotExist(err) {
			f.release(path)
		}
	}
	f.waitStatus(id, "completed")
	f.audits(id, 1)
}
func concurrencyRetention(t *testing.T) {
	f := newConcurrencyCapstone(t, false)
	sourceHEAD := f.git("rev-parse", "HEAD")
	sourceSentinel, err := os.ReadFile(filepath.Join(f.env.Root, ".weft", "process.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	e2eutil.CloseWorkerConcurrencyMCP(t, f.env.MCP)
	spool := e2eutil.InstallWorkerConcurrencyDiagnostics(t, f.env)
	f.freshMCP()
	f.judgeMode.Store(0)
	epoch1 := f.launch("retention-1", false)
	f.registration(spool, epoch1, false)
	id := f.enqueue("human inspection hold")
	inv := f.invocations(1)
	cwd, err := os.ReadFile(filepath.Join(inv[0], "cwd"))
	if err != nil {
		t.Fatal(err)
	}
	target := strings.TrimSpace(string(cwd))
	marker, err := os.ReadFile(filepath.Join(target, "invocation-marker")) // #nosec G703 -- target is the fixture engine cwd; save its marker before the retention epochs.
	if err != nil {
		t.Fatal("human-retention instrument: marker missing")
	}
	sessions := f.sessions(id)
	if len(sessions) != 1 || sessions[0]["status"] != "active" {
		t.Fatal("session instrument: retention session not active")
	}
	f.release(inv[0])
	f.waitStatus(id, "escalated")
	f.freshMCP()
	pending := f.pending(id)
	if len(pending) != 1 || pending[0].WorktreePath != target || pending[0].ResolvedAt != nil {
		t.Fatalf("human-retention instrument: exact pending target absent: %+v", pending)
	}
	f.audits(id, 1)
	f.closed(id, map[string]string{sessions[0]["id"].(string): "task_escalated"})
	epoch1.Stop()
	f.registration(spool, epoch1, true)
	checkTarget := func() {
		data, err := os.ReadFile(filepath.Join(target, "invocation-marker")) // #nosec G703 -- re-read the same fixture-owned marker to prove retention across worker restarts.
		if err != nil || string(data) != string(marker) {
			t.Fatal("human-retention: unresolved escalation workspace removed")
		}
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(target), "record.json")) // #nosec G703 -- target is the fixture engine cwd; verify the retained managed record identity.
		if err != nil {
			t.Fatal("human-retention: managed record missing")
		}
		var record executor.WorktreeRecord
		if err = json.Unmarshal(raw, &record); err != nil || record.RootDir != target || record.TaskID != id {
			t.Fatal("human-retention instrument: record identity mismatch")
		}
		if !strings.Contains(f.git("worktree", "list", "--porcelain"), target) {
			t.Fatal("human-retention: Git registration removed")
		}
	}
	checkTarget()
	beforeRecords := f.recordPaths()
	epoch2 := f.launch("retention-2", false)
	f.registration(spool, epoch2, false)
	checkTarget()
	report2 := f.report()
	matched := false
	for _, entry := range report2.Retained {
		if entry.Root == target && entry.Task == id && entry.Reason == "inspection-hold" && entry.LeaseID != "" && entry.Generation != "" {
			matched = true
		}
	}
	if !matched {
		t.Fatal("human-retention: exact inspection hold report absent")
	}
	if len(f.pending(id)) != 1 {
		t.Fatal("human-retention instrument: pending escalation disappeared")
	}
	f.corroborate(2)
	epoch2.Stop()
	provider2 := f.registration(spool, epoch2, true)
	f.summary(provider2, len(beforeRecords), 0, len(beforeRecords), target)
	var resolved escalation.Escalation
	f.tool("tasks", map[string]any{"action": "resolve_escalation", "escalation_id": pending[0].ID, "answer": "inspection finished; release the workspace"}, &resolved)
	if resolved.ID != pending[0].ID || resolved.ResolvedAt == nil || resolved.ResolvedBy != "operator" {
		t.Fatal("resolution instrument: public receipt missing")
	}
	if len(f.pending(id)) != 0 {
		t.Fatal("resolution instrument: escalation still pending")
	}
	checkTarget()
	beforeRecords = f.recordPaths()
	targetRecord := filepath.Join(filepath.Dir(target), "record.json")
	beforeSet := map[string]bool{}
	for _, path := range beforeRecords {
		beforeSet[path] = true
	}
	if !beforeSet[targetRecord] {
		t.Fatalf("record instrument: target missing before resolved sweep: target=%s scan=%v", targetRecord, beforeRecords)
	}
	epoch3 := f.launch("retention-3", false)
	f.registration(spool, epoch3, false)
	if _, err = os.Stat(target); !os.IsNotExist(err) { // #nosec G703 -- inspect the exact fixture-owned worktree from the saved cwd receipt after pruning.
		t.Fatal("resolved-pruning: worktree remains after acknowledged sweep")
	}
	if strings.Contains(f.git("worktree", "list", "--porcelain"), target) {
		t.Fatal("resolved-pruning: Git worktree metadata remains")
	}
	postScanRecords := f.recordPaths()
	if len(postScanRecords) == 0 {
		if _, err := os.Stat(f.reportPath()); !os.IsNotExist(err) {
			t.Fatal("resolved-pruning: empty sweep retained the old report")
		}
	}
	if data, err := os.ReadFile(f.reportPath()); err == nil {
		var report concurrencyPruneReport
		if err = json.Unmarshal(data, &report); err != nil {
			t.Fatal(err)
		}
		if !report.Complete || !report.ScannedAt.After(report2.ScannedAt) {
			t.Fatal("resolved-pruning: report not fresh")
		}
		for _, entry := range report.Retained {
			if entry.Root == target {
				t.Fatal("resolved-pruning: target still retained")
			}
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	afterRecords := f.recordPaths()
	f.corroborate(3)
	epoch3.Stop()
	provider3 := f.registration(spool, epoch3, true)
	f.summary(provider3, len(beforeRecords), len(beforeRecords)-len(afterRecords), len(afterRecords), "")
	sentinel, err := os.ReadFile(filepath.Join(f.env.Root, ".weft", "process.yaml"))
	if err != nil || string(sentinel) != string(sourceSentinel) || f.git("rev-parse", "HEAD") != sourceHEAD {
		t.Fatal("source safety: committed source changed")
	}
	afterSet := map[string]bool{}
	for _, path := range afterRecords {
		afterSet[path] = true
		if !beforeSet[path] {
			t.Fatal("resolved-pruning: scan created foreign record")
		}
	}
	if afterSet[targetRecord] {
		t.Fatal("resolved-pruning: target record not removed from exact scan set")
	}
	for path := range beforeSet {
		if path != targetRecord && !afterSet[path] {
			t.Fatal("source safety: unrelated managed record removed")
		}
	}

}

func (f *concurrencyCapstone) recordPaths() []string {
	f.t.Helper()
	paths, err := filepath.Glob(filepath.Join(e2eutil.WorkerRuntime(f.t, f.env.Home, e2eutil.BuildTestEnv(f.env.Home, "")).Workspaces(), "*", "*", "record.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, path := range paths {
		canonical, err := executor.CanonicalWorktreePath(path)
		if err != nil || seen[canonical] {
			f.t.Fatalf("record instrument: canonical scan identity invalid: path=%s canonical=%s error=%v", path, canonical, err)
		}
		seen[canonical] = true
		paths[i] = canonical
	}
	return paths
}

func concurrencyLogLevel(line, level string) bool {
	return strings.Contains(line, "level="+level+" ") || strings.Contains(line, " "+level+" ")
}
