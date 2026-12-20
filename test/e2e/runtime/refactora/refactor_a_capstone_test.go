// Package refactora holds the Refactor A integration capstone.
//
// Import boundaries (why this file is shaped the way it is): a Go internal
// package is importable only from within its parent directory's subtree, so
// test/e2e CAN import wefthq.dev/weft/internal/... (the repo-root internal/) but
// it CANNOT import plugins/weft-local/internal/* (model, service, sqlite,
// queuepayload, storeinit). This capstone therefore never names a plugin-internal
// type, and — per test/e2e/AGENTS.md — it never assembles a plugin in-process
// either: every plugin interaction below goes to the STAGED bundled binary
// (`make build` output under internal/plugin/bundled/staged/weft-local/bin/),
// started as a real subprocess over a stdin/stdout frame pair. That is the same
// artifact the host spawns, so what is asserted here is the shipped assembly.
// Two consequences are deliberate and are recorded at their call sites: the
// store's lazy-retry seam is reached through a FILESYSTEM fixture rather than an
// injected opener, and the host-side lease-response classification stays pinned
// by its existing unit test in package cli instead of being re-proved here.
//
// The host/plugin split is modeled honestly: e2eutil.NewLocalWorkerEnv boots a
// real `weft mcp` host over an isolated temp project's .weft/sdlc.db, and the
// plugin subprocess in this file is started over the SAME dbPath and project
// root, which is exactly the two-opener arrangement the production worker path
// has (MCP session + worker-spawned plugin subprocess).
package refactora

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/procidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// pluginSession is the host side of ONE real weft-local plugin subprocess. It is
// a deliberately small stdio client for the same frame protocol the production
// transport speaks: write a request frame, read the response frame, require the
// request ids to match, and serialize the round trip under one lock because the
// production transport multiplexes.
//
// The subprocess is the STAGED bundled binary — the artifact `make build`
// produces and the host itself spawns. Assembling the plugin from imported
// symbols instead would test a different composition than the one that ships
// (test/e2e/AGENTS.md: real subprocesses, one binary).
type pluginSession struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Closer
	writer *transport.Writer
	reader *transport.Reader
	mu     *sync.Mutex
	seq    int
	done   chan struct{}
	stderr *syncBuffer
}

// syncBuffer is a mutex-guarded bytes.Buffer, so the subprocess's stderr can be
// captured on exec's copy goroutine while the test reads it for diagnostics.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// stagedPluginBinary resolves the staged bundled weft-local plugin binary. There
// is no freshness helper for this artifact in e2eutil; what matters is that it
// exists, and the failure text names the fix. WEFT_CAPSTONE_LOCAL_BINARY is the
// override the capstone family already honours, so the same escape hatch works
// here.
func stagedPluginBinary(t *testing.T) string {
	t.Helper()
	path := os.Getenv("WEFT_CAPSTONE_LOCAL_BINARY")
	if path == "" {
		path = filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "bundled", "staged", "weft-local", "bin", "weft-local")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolve staged plugin binary: %v", err)
	}
	info, err := os.Stat(abs) // #nosec G703 -- the staged binary path is the repo staging dir or the harness-supplied override.
	if err != nil || info.IsDir() {
		t.Fatalf("staged plugin binary %s unavailable (%v); run `make build` first", abs, err)
	}
	return abs
}

// startPluginSubprocess spawns the staged weft-local binary over a stdin/stdout
// pipe pair in its own temp project with its own temp HOME and .weft/, performs
// the real init handshake, and returns the host-side session. The handshake is
// part of the boundary under test: the plugin announces the components it
// serves, and the daemon component must be among them or every worker_* method
// would fail with a NOT_FOUND that says nothing about the contract.
func startPluginSubprocess(t *testing.T, home, dbPath, root string) *pluginSession {
	t.Helper()

	cmd := exec.Command(stagedPluginBinary(t)) // #nosec G204 -- the staged bundled plugin binary this test verified.
	cmd.Dir = root
	cmd.Env = e2eutil.BuildTestEnv(home, dbPath,
		"WEFT_PROJECT_ROOT="+root,
		"WEFT_LOG_LEVEL=INFO",
	)
	stderr := &syncBuffer{}
	cmd.Stderr = stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("plugin stdin pipe: %v", err)
	}
	// An *os.File stdout keeps the read end ours: cmd.Wait will not consume bytes
	// still buffered in it, so teardown cannot race the last response frame.
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatalf("plugin stdout pipe: %v", err)
	}
	cmd.Stdout = stdoutWriter
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		t.Fatalf("start staged plugin subprocess: %v", err)
	}
	// Only the child may hold the write end, otherwise the reader never sees EOF.
	_ = stdoutWriter.Close()

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	session := &pluginSession{
		t: t, cmd: cmd, stdin: stdin, stdout: stdout,
		writer: transport.NewWriter(stdin), reader: transport.NewReader(stdout),
		mu: &sync.Mutex{}, done: done, stderr: stderr,
	}
	t.Cleanup(session.stop)

	if err := session.writer.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		t.Fatalf("write init frame: %v (stderr: %s)", err, stderr.String())
	}
	frame, err := session.reader.ReadFrame()
	if err != nil {
		t.Fatalf("read init response: %v (stderr: %s)", err, stderr.String())
	}
	var init transport.InitResponse
	if err := json.Unmarshal(frame, &init); err != nil {
		t.Fatalf("decode init response: %v", err)
	}
	if init.Name != "weft-local" || init.ProtocolVersion != transport.ProtocolVersion {
		t.Fatalf("init response = %+v, want weft-local at protocol %s", init, transport.ProtocolVersion)
	}
	if !componentServed(init.Components, hostproto.ComponentDaemon) {
		t.Fatalf("init response components = %v, want %s", init.Components, hostproto.ComponentDaemon)
	}

	return session
}

// stop closes the subprocess and PROVES it exited. This fixture spawns no
// descendants, so the direct child is the whole tree — and rather than assume
// that, a live descendant is reported, because a survivor would make the
// liveness check below a partial guarantee.
func (s *pluginSession) stop() {
	s.t.Helper()
	if s.cmd.Process == nil {
		return
	}
	pid := s.cmd.Process.Pid
	if descendants, err := e2eutil.DescendantPids(pid); err == nil && len(descendants) != 0 {
		s.t.Errorf("plugin subprocess %d spawned descendants %v; stopping the direct child is not complete", pid, descendants)
	}
	// Closing stdin is the graceful path: the plugin's Serve loop sees EOF and
	// returns, which is how the host shuts a plugin down too.
	_ = s.stdin.Close()
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
	_ = s.stdout.Close()
	if s.t.Failed() {
		s.t.Logf("plugin subprocess stderr:\n%s", s.stderr.String())
	}
	if e2eutil.PidAlive(pid) {
		s.t.Fatalf("plugin subprocess pid %d still alive after shutdown\nstderr:\n%s", pid, s.stderr.String())
	}
}

func componentServed(components []string, want string) bool {
	for _, component := range components {
		if component == want {
			return true
		}
	}
	return false
}

// call sends one request on the daemon component and returns the decoded
// response. A nil params value sends no params object.
func (s *pluginSession) call(method string, params any) transport.Response {
	s.t.Helper()
	if s.mu == nil {
		s.t.Fatal("pluginSession built without a round-trip lock")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var raw json.RawMessage
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			s.t.Fatalf("marshal params for %s: %v", method, err)
		}
		raw = encoded
	}
	s.seq++
	requestID := method + "-" + strconv.Itoa(s.seq)
	if err := s.writer.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: hostproto.ComponentDaemon,
		Method:    method,
		Params:    raw,
		RequestID: requestID,
	}); err != nil {
		s.t.Fatalf("write %s request: %v\nstderr:\n%s", method, err, s.stderr.String())
	}
	frame, err := s.reader.ReadFrame()
	if err != nil {
		s.t.Fatalf("read %s response: %v\nstderr:\n%s", method, err, s.stderr.String())
	}
	var response transport.Response
	if err := json.Unmarshal(frame, &response); err != nil {
		s.t.Fatalf("decode %s response: %v", method, err)
	}
	if response.RequestID != requestID {
		s.t.Fatalf("%s response request_id = %q, want %q", method, response.RequestID, requestID)
	}
	return response
}

func requireRefusal(t *testing.T, response transport.Response, method, code, contains string) *transport.ProtocolError {
	t.Helper()
	if response.Error == nil {
		t.Fatalf("%s was accepted (result=%s), want refusal %s", method, response.Result, code)
	}
	if response.Error.Code != code {
		t.Fatalf("%s refusal code = %q (%s), want %q", method, response.Error.Code, response.Error.Message, code)
	}
	if !strings.Contains(response.Error.Message, contains) {
		t.Fatalf("%s refusal message = %q, want it to contain %q", method, response.Error.Message, contains)
	}
	return response.Error
}

func requireSuccess(t *testing.T, response transport.Response, method string) json.RawMessage {
	t.Helper()
	if response.Error != nil {
		t.Fatalf("%s was refused: %s: %s", method, response.Error.Code, response.Error.Message)
	}
	return response.Result
}

// queueRowDetail renders the routed queue row and its task status, for failure
// messages where "no tasks available" would otherwise hide WHICH predicate
// excluded the row.
func queueRowDetail(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) string {
	t.Helper()
	row := e2eutil.OpenCapstoneDB(t, env.DBPath).QueryRow("SELECT q.status, q.project_root, q.lease_generation, COALESCE(t.status, '<no task>'), json_valid(CAST(q.task_spec AS TEXT)) FROM task_queue q LEFT JOIN tasks t ON t.id = q.task_id WHERE q.task_id = ?", task)
	var status, root, generation, taskStatus string
	var specValid int
	if err := row.Scan(&status, &root, &generation, &taskStatus, &specValid); err != nil {
		return fmt.Sprintf("<unreadable: %v>", err)
	}
	return fmt.Sprintf("status=%s project_root=%q generation=%s task_status=%s json_valid=%d", status, root, generation, taskStatus, specValid)
}

// assertStoreAbsent asserts the store file does not exist, treating "not a
// directory" as absence-of-file rather than as an unexpected stat error: the
// clause-(d) fixture makes the whole .weft path a FILE, so os.Stat on the DB
// beneath it reports ENOTDIR, not ENOENT. Both mean no store was materialized.
func assertStoreAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		t.Fatalf("store file %s exists, want it absent", path)
	} else if !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("stat store file %s: %v", path, err)
	}
}

// canonicalRoot resolves a path the way the host resolves project roots
// (filepath.EvalSymlinks, the same step pathutil.Resolve takes).
//
// It matters here: the harness's t.TempDir() roots live under /var on macOS,
// which is a symlink to /private/var. The host's enqueue path stamps the
// PHYSICAL spelling into task_queue.project_root while the lease admission
// filter compares strings exactly, so a subprocess told the raw spelling can
// never admit its own project's row.
func canonicalRoot(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve project root %s: %v", path, err)
	}
	return resolved
}

// registerWorker binds an identity through the real worker_register method. It is
// the only public way to publish a binding: the fixture helper that plants a
// binding directly lives in an unexported test package inside the plugin, so the
// capstone drives the same path production does.
func registerWorker(t *testing.T, session *pluginSession, workerID, root string) coreworker.RegisterResponse {
	t.Helper()
	config, err := daemon.LoadConfig(root)
	if err != nil {
		t.Fatalf("load worker fixture config: %v", err)
	}
	engines := make([]string, 0, len(config.Executors))
	for _, configured := range config.Executors {
		engines = append(engines, configured.Name)
	}
	raw := requireSuccess(t, session.call(hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{
		Identity: coreworker.WorkerIdentity{
			WorkerID: workerID,
			Engines:  engines,
			Labels:   map[string]string{coreworker.ProjectRootLabel: root},
		},
	}), hostproto.MethodWorkerRegister)
	var registered coreworker.RegisterResponse
	if err := json.Unmarshal(raw, &registered); err != nil {
		t.Fatalf("decode worker_register result: %v", err)
	}
	return registered
}

// TestRefactorA_BoundaryRefusalsAndLazyStoreRecovery pins, at the wire, two
// boundary claims that the local worker path depends on:
//
//	(a)/(d)   A worker delivery that carries no usable lease token is refused on
//	          the specific method that received it, naming the field, and writes
//	          NOTHING — no progress row, no escalation database, and not even the
//	          main store file.
//	(d)       The plugin's store is opened LAZILY and a failure to open is NOT
//	          latched: the transient failure is injected by a filesystem fixture
//	          the test removes between requests, so the retry is request-driven
//	          rather than timing-driven.
//
// The refused methods are the body-reporting half of the worker contract; the
// identical gap class for peer actions is pinned in
// internal/daemon/daemonproto/worker_decode_test.go.
func TestRefactorA_BoundaryRefusalsAndLazyStoreRecovery(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	dbPath := filepath.Join(weftDir, "sdlc.db")
	daemonDBPath := filepath.Join(weftDir, "daemon.db")

	// The fixture: a FILE where the store's parent directory must be. sqlite.New
	// and the lazy store both fail cleanly on this (os.MkdirAll returns
	// "not a directory"), and the failure is an ordinary error rather than one of
	// the two latched classes (IncompatibleDatabaseError, SchemaVersionMismatch),
	// so the handle must retry after the file is replaced by a directory.
	//
	// It must be planted BEFORE the subprocess starts: the plugin opens its store
	// lazily, so a fixture put in place later would race the first request.
	if err := os.WriteFile(weftDir, []byte("blocking the store directory"), 0o600); err != nil {
		t.Fatalf("plant store-directory fixture: %v", err)
	}

	session := startPluginSubprocess(t, home, dbPath, root)

	// The fixture must be an ORDERING control, not a timing one: every refusal
	// below is the direct answer to a request the test just sent, so the store is
	// known to be un-openable at the moment each one is observed. The refused
	// methods are exactly the body-reporting half of the worker contract; each
	// expected message is the literal text produced by
	// internal/daemon/daemonproto/worker_decode.go, whose per-method unit pin
	// lives in that package.
	for _, tc := range []struct {
		method string
		params any
		names  string
	}{
		{hostproto.MethodWorkerAck, map[string]any{}, "worker_ack requires lease_token"},
		{hostproto.MethodWorkerProgress, map[string]any{}, "worker_progress requires lease_token"},
		{hostproto.MethodWorkerOutput, map[string]any{}, "worker_output requires lease_token"},
		{daemonproto.MethodWorkerComplete, map[string]any{}, "worker_complete requires lease_token"},
		{daemonproto.MethodWorkerFail, map[string]any{}, "worker_fail requires lease_token"},
		{daemonproto.MethodWorkerEscalate, map[string]any{}, "worker_escalate requires lease_token"},
		{daemonproto.MethodWorkerWorkflowState, map[string]any{}, "worker_workflow_state requires lease_token"},
		{hostproto.MethodWorkerGateEvaluation, map[string]any{}, "worker_gate_evaluation requires record.task_id"},
	} {
		t.Run("malformed/"+tc.method, func(t *testing.T) {
			_ = requireRefusal(t, session.call(tc.method, tc.params), tc.method, daemonproto.CodeInvalidParams, tc.names)
			assertStoreAbsent(t, dbPath)
		})
	}

	// A blank-but-nonempty token is NOT a missing field: the decode layer only
	// refuses the empty string, so the request reaches execution-authority
	// resolution and is refused there as a lost lease. Asserting the CODE (not
	// just "an error") is the point: a blank token must never be treated as a
	// usable delivery.
	//
	// It cannot be observed in THIS window: resolving the daemon worker backend
	// opens the store first (lazyDaemonWorkerBackend.dispatch builds the backend
	// before the handler runs), so a blocked store refuses earlier with
	// STORAGE_INIT_FAILED. The blank-token assertion therefore lives in
	// blank-token-writes-nothing below, where the store is open — and there it is
	// combined with the row-count half, which is the stronger form.
	//
	// The un-openable store now answers with the structured storage-init refusal,

	t.Run("unopenable-store-refuses-and-does-not-latch", func(t *testing.T) {
		for attempt := 1; attempt <= 2; attempt++ {
			response := session.call(hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{
				Identity: coreworker.WorkerIdentity{
					WorkerID: "worker-a",
					Labels:   map[string]string{coreworker.ProjectRootLabel: root},
				},
			})
			refusal := requireRefusal(t, response, hostproto.MethodWorkerRegister, "STORAGE_INIT_FAILED", "failed to initialize local storage")
			if !strings.Contains(refusal.Message, "not a directory") {
				t.Fatalf("attempt %d refusal = %q, want the filesystem cause (not a directory)", attempt, refusal.Message)
			}
		}
		assertStoreAbsent(t, dbPath)
	})

	// Remove the fixture. The next registration must succeed WITHOUT the process
	// being restarted: that is the recovery half of (d), and it is what proves the
	// two refusals above recorded nothing.
	if err := os.Remove(weftDir); err != nil {
		t.Fatalf("remove store-directory fixture: %v", err)
	}
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("recreate .weft directory: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	var recovered coreworker.RegisterResponse
	for {
		response := session.call(hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{
			Identity: coreworker.WorkerIdentity{
				WorkerID: "worker-a",
				Labels:   map[string]string{coreworker.ProjectRootLabel: root},
			},
		})
		if response.Error == nil {
			if err := json.Unmarshal(response.Result, &recovered); err != nil {
				t.Fatalf("decode recovered worker_register result: %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("store did not recover after the fixture was removed; last refusal: %s: %s", response.Error.Code, response.Error.Message)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !recovered.Accepted || recovered.WorkerID != "worker-a" {
		t.Fatalf("recovery registration = %+v, want accepted worker-a", recovered)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("recovered registration did not open the store: %v", err)
	}

	// Zero effects, measured on a real store: the blank token above was refused
	// and must not have advanced any durable counter. The store exists now, so
	// this is a row count rather than the "no file" proxy the blocked-store
	// window could offer. task_progress is the plugin's per-run progress table
	// and the escalation store is the second database: both must be untouched.
	t.Run("blank-token-writes-nothing", func(t *testing.T) {
		progressBefore := tableCount(t, dbPath, "task_progress")
		_ = requireRefusal(t, session.call(hostproto.MethodWorkerAck, map[string]any{"lease_token": "   "}),
			hostproto.MethodWorkerAck, daemonproto.CodeLeaseLost, "worker execution ownership lost")
		if progressAfter := tableCount(t, dbPath, "task_progress"); progressAfter != progressBefore {
			t.Fatalf("refused blank-token delivery changed task_progress rows: before=%d after=%d", progressBefore, progressAfter)
		}
		requireAbsent(t, daemonDBPath, daemonDBPath+"-wal", daemonDBPath+"-shm", daemonDBPath+".lock")
	})

	// An empty queue is NO WORK, not a malformed lease: the lease result decoder
	// must report the structured no-work encoding (host maps it to ErrNoTasks)
	// rather than a partial lease the host would have to reject.
	t.Run("empty-queue-is-no-tasks", func(t *testing.T) {
		_ = requireRefusal(t, session.call(daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{RunContractVersion: hostproto.RunContractVersion, ProcessDrainVersion: 1, ProcessHost: nativeRecoveryHost(t)}), daemonproto.MethodWorkerLease, "NO_TASKS", "no tasks available")
	})

	// Zero effects at the boundary, part 2: the host's OTHER local write path is
	// the ad-hoc enqueue, which creates a work session before it submits a queue
	// row. Neither the plugin's store nor the escalation store may be created in
	// the same window the refusals above opened.
	t.Run("unopenable-store-refuses-enqueue", func(t *testing.T) {
		blocked := t.TempDir()
		blockedRoot := filepath.Join(blocked, "project")
		blockedDB := filepath.Join(blockedRoot, ".weft", "sdlc.db")
		if err := os.MkdirAll(blockedRoot, 0o755); err != nil {
			t.Fatalf("create project root: %v", err)
		}
		if err := os.WriteFile(filepath.Join(blockedRoot, ".weft"), []byte("blocking"), 0o600); err != nil {
			t.Fatalf("plant store-directory fixture: %v", err)
		}
		enqueueSession := startPluginSubprocess(t, t.TempDir(), blockedDB, blockedRoot)
		response := enqueueSession.call(hostproto.MethodEnqueue, map[string]any{
			"run_contract_version": hostproto.RunContractVersion,
			"available_executors":  []string{"codex"},
			"request": map[string]any{
				"admission_key":   "blocked-store-admission",
				"run_admission":   executor.RunAdmission{RunID: "blocked-store-run", Placement: "pool", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)},
				"contract":        map[string]string{"execution_timeout": "1m"},
				"task_id":         "bootstrap-task",
				"task_spec":       []byte(`{"prompt":"blocked"}`),
				"required_engine": "codex",
			},
		})
		if response.Error == nil {
			t.Fatalf("enqueue over an un-openable store was accepted: %s", response.Result)
		}
		assertStoreAbsent(t, blockedDB)
	})

	// Zero effects at the boundary, part 3: the escalation store is the plugin's
	// second database and a refused delivery must never bring it into existence.
	if _, err := os.Stat(daemonDBPath); !os.IsNotExist(err) {
		t.Fatalf("refused worker deliveries created the escalation store: %v", err)
	}
}

// TestRefactorA_RebindRefusalPreservesHeldBinding pins clause (b): a
// registration that would change a binding dimension while a lease is held is
// refused with the typed worker-binding conflict, and the HELD binding keeps
// serving afterwards.
//
// The refusal half alone would be weak — a server that dropped its binding on
// refusal would also refuse. The load-bearing assertions are the ones after it:
// the same session still answers worker_heartbeat, a second lease reports NO
// TASKS rather than a binding fault, and the queue row is UNCHANGED (still
// leased), so the held grant was neither replaced nor released.
//
// The state is seeded through the real host path: e2eutil.NewLocalWorkerEnv
// boots a `weft mcp` session over an isolated temp project's .weft/sdlc.db and
// the project/task/queue row are created through MCP calls. The plugin
// subprocess is started over the SAME store, mirroring the production split
// between the host session and the worker-spawned plugin subprocess.
func TestRefactorA_RebindRefusalPreservesHeldBinding(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	env.WriteSingleStageWorkflow(t)

	project := env.CreateProject(t, "refactor a held binding")
	task := env.CreateTask(t, project, "held lease", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")

	root := canonicalRoot(t, env.Root)
	session := startPluginSubprocess(t, env.Home, env.DBPath, root)

	if registered := registerWorker(t, session, "worker-a", root); !registered.Accepted {
		t.Fatalf("first registration = %+v, want accepted", registered)
	}

	var lease daemonproto.WorkerLeaseResult
	leaseResponse := session.call(daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{RunContractVersion: hostproto.RunContractVersion, ProcessDrainVersion: 1, ProcessHost: nativeRecoveryHost(t)})
	if leaseResponse.Error != nil {
		t.Fatalf("worker_lease was refused: %s: %s; queue row %s", leaseResponse.Error.Code, leaseResponse.Error.Message, queueRowDetail(t, env, task))
	}
	var err error
	lease, err = daemonproto.DecodeWorkerLeaseForRecovery(leaseResponse.Result)
	if err != nil {
		t.Fatalf("decode worker_lease result: %v", err)
	}
	if lease.TaskID != task || lease.LeaseToken == "" || lease.ExecutionID == "" || lease.LeaseGeneration == "" {
		t.Fatalf("lease = %+v, want a live grant for task %s with a token, execution id and generation; queue row %s", lease, task, queueRowDetail(t, env, task))
	}
	if heldRow, ok := env.QueueStatus(t, task); !ok || heldRow != "leased" {
		t.Fatalf("queue status after lease = %q (present=%t), want leased", heldRow, ok)
	}

	// A worker_id change AND a project-root change are both binding-dimension
	// changes; either must be refused while the grant is live.
	for _, tc := range []struct {
		name       string
		workerID   string
		root       string
		wantKind   string
		wantPhrase string
	}{
		{"worker-id-change", "worker-b", root, "worker_binding_held", "draining leases"},
		{"root-change", "worker-a", filepath.Join(root, "other"), "worker_binding_held", "draining leases"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "root-change" {
				// The other root must be a REAL directory: the plugin still opens its
				// store from the bound root, and a missing directory would make this a
				// test of os.MkdirAll rather than of the binding refusal.
				if err := os.MkdirAll(tc.root, 0o755); err != nil {
					t.Fatalf("create alternate root: %v", err)
				}
			}
			response := session.call(hostproto.MethodWorkerRegister, hostproto.WorkerRegisterParams{
				Identity: coreworker.WorkerIdentity{
					WorkerID: tc.workerID,
					Labels:   map[string]string{coreworker.ProjectRootLabel: tc.root},
				},
			})
			refusal := requireRefusal(t, response, hostproto.MethodWorkerRegister, transport.ProtocolCodeConflict, tc.wantPhrase)
			if kind, _ := refusal.Details[daemonproto.ErrorKindDetailKey].(string); kind != tc.wantKind {
				t.Fatalf("refusal error_kind = %q, want %q (details=%v)", kind, tc.wantKind, refusal.Details)
			}

			// The held binding still serves: the same session answers a heartbeat,
			// and a fresh lease reports NO WORK rather than a binding failure.
			requireSuccess(t, session.call(hostproto.MethodWorkerHeartbeat, nil), hostproto.MethodWorkerHeartbeat)
			_ = requireRefusal(t, session.call(daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{RunContractVersion: hostproto.RunContractVersion, ProcessDrainVersion: 1, ProcessHost: nativeRecoveryHost(t)}), daemonproto.MethodWorkerLease, "NO_TASKS", "no tasks available")

			// And the grant itself is untouched: the row is still leased, so no
			// refusal path silently released or re-issued it.
			if status, ok := env.QueueStatus(t, task); !ok || status != "leased" {
				t.Fatalf("queue status after refused registration = %q (present=%t), want leased", status, ok)
			}
		})
	}
}

// TestRefactorA_LocalOwnerServesEscalationsWithCloudCredentials pins clause (c).
//
// A4 resolves daemon dependencies from capability OWNERS, not credentials: a
// project whose STORAGE owner is local keeps its local escalation provider even
// when the environment carries cloud credentials, and only a cloud OWNER gets
// the "escalation access not served by owner" refusal. This test runs on the
// local worker path with WEFT_API_KEY and WEFT_API_URL present.
//
// "No cloud call is made" is asserted with the strongest witness available at
// this level and is stated honestly: WEFT_API_URL points at https://fixture.invalid,
// a name that cannot resolve, so a read routed to the cloud would have failed
// rather than returned the operator's own row. The positive control is the row
// itself, in the same run (test/e2e/AGENTS.md: an absence assertion needs a
// same-run positive control): the escalation created by the real worker is
// returned by two independent local surfaces and is present exactly once in the
// local escalation store on disk.
func TestRefactorA_LocalOwnerServesEscalationsWithCloudCredentials(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	extra := []string{
		"PATH=" + env.PathEnv,
		"E2E_ENGINE_EXEC_LOG=" + env.ExecLog,
		"E2E_ENGINE_SLEEP_SECS=" + env.SleepValue,
		// BuildTestEnv clears WEFT_API_URL/TOKEN/AUTH and applies extra LAST, so
		// these are the credential values the booted host actually sees.
		"WEFT_API_KEY=fake-key",
		"WEFT_API_URL=https://fixture.invalid",
	}
	daemonPath := filepath.Join(env.Root, ".weft", "daemon.db")

	// The local escalation provider reads <projectRoot>/.weft/daemon.db and never
	// creates it, so this is the provider-gating observation itself: the read
	// SUCCEEDS and returns no rows. A cloud OWNER would instead have refused here
	// with the exact text "escalation access not served by owner <owner>" (see
	// internal/app/daemon_binding_guards.go). Credentials must not select that
	// branch, and the positive control is the local row read later in this run.
	if cold := escalationRows(t, env.MCP, "daemon", map[string]any{"action": "list_escalations"}, "escalations"); len(cold) != 0 {
		t.Fatalf("cold local escalation read = %v, want no rows", cold)
	}
	requireAbsent(t, daemonPath, daemonPath+"-wal", daemonPath+"-shm", daemonPath+".lock")

	// An escalation in this fixture is a transition bound to a gate the plugin
	// cannot serve, so the worker records it rather than completing the task.
	const workflow = `
process: {name: refactor-a-local-owner}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: unserved_gate
gates:
  unserved_gate: {}
`
	writeProcessFixture(t, env.Root, workflow)

	project := env.CreateProject(t, "refactor a local owner")
	task := env.CreateTask(t, project, "cloud credentials present", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")

	stderrPath, stop := e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "local escalation worker"), env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath, extra...))
	defer stop()

	durable := waitForEscalationRow(t, env, task, stderrPath)
	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	env.WaitForQueueStatus(t, task, "failed", e2eutil.WorkerTerminalTimeout)
	stop()

	escalationID := e2eutil.StringField(t, durable, "id")

	// Surface 1: the task-scoped tool.
	rows := escalationRows(t, env.MCP, "tasks", map[string]any{"action": "list_escalations", "task_id": task}, "data")
	if len(rows) != 1 || rows[0]["id"] != escalationID {
		t.Fatalf("local task surface returned %v, want the single escalation %s despite cloud credentials", rows, escalationID)
	}

	// Surface 2: the daemon tool's own listing.
	daemonRows := escalationRows(t, env.MCP, "daemon", map[string]any{"action": "list_escalations"}, "escalations")
	found := false
	for _, row := range daemonRows {
		if row["id"] == escalationID && row["task_id"] == task {
			found = true
		}
	}
	if !found {
		t.Fatalf("local daemon surface returned %v, want the escalation %s", daemonRows, escalationID)
	}

	// And exactly one durable row in the local store: the provider served the
	// operator's own local record, and nothing was written anywhere else.
	var durableCount int
	if err := e2eutil.OpenCapstoneDB(t, daemonPath).QueryRow("SELECT count(*) FROM "+e2eutil.EscalationHistoryTable+" WHERE id = ?", escalationID).Scan(&durableCount); err != nil {
		t.Fatalf("read local escalation store: %v", err)
	}
	if durableCount != 1 {
		t.Fatalf("local escalation store rows for %s = %d, want 1", escalationID, durableCount)
	}
}

// TestRefactorA_TerminalReportIsExactlyOnce pins clause (e), ledger row R1
// (docs/architecture/runner-contract.md) — "R1 — accepted completion,
// WorkflowRunner column" — on the WorkflowRunner path. R1's workflow column is
// the one this path executes: the local worker takes the workflow path whenever
// the enqueue carries a workflow.
//
// What is asserted is ONE LOGICAL TERMINAL OUTCOME OBSERVED AT THE BOUNDARY: a
// single terminal transition in `tasks list_status_history` plus the terminal
// queue row, with no second terminal marker after the drain. That is deliberately
// not a raw per-lease report count — the number of internal report attempts is
// not part of this contract, so counting them here would pin an implementation
// detail rather than the outcome the boundary exposes.
//
// The companion unit pin is TestRunnerContract_Workflow_AcceptedCompletion in
// core/worker; this capstone adds the end-to-end observation the unit pin cannot
// make.
//
// The drain point is DETERMINISTIC, not a sleep: the queue row is sticky-terminal
// only after the accepted report, so waiting for it is waiting for the report to
// have been committed. The second history read after that point is what proves no
// extra terminal marker arrives late.
func TestRefactorA_TerminalReportIsExactlyOnce(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	env.StartWorker(t)

	const workflow = `
process: {name: refactor-a-r1}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
`
	writeProcessFixture(t, env.Root, workflow)

	project := env.CreateProject(t, "refactor a r1")
	task := env.CreateTask(t, project, "accepted completion once", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")

	// The deterministic drain point: a completed queue row exists only after the
	// worker's terminal report was accepted.
	env.WaitForQueueStatus(t, task, "completed", e2eutil.WorkerTerminalTimeout)
	env.WaitForTask(t, task, func(row e2eutil.DBTask) bool { return row.Status == "checked" }, e2eutil.WorkerTerminalTimeout)

	if first := countTerminalTransitions(t, env, task); first != 1 {
		t.Fatalf("terminal transitions after the accepted report = %d, want exactly 1", first)
	}

	// No second terminal marker may follow the drain. Re-reading after the queue
	// row and the task are both sticky-terminal is conclusive for this fixture:
	// any later report would have to arrive against an already-terminal task.
	if second := countTerminalTransitions(t, env, task); second != 1 {
		t.Fatalf("terminal transitions after the drain point = %d, want exactly 1", second)
	}
}

// countTerminalTransitions reads the public status history and counts the
// terminal dispositions. Reading it through the wire (rather than SQL) is
// required by the harness: gate evaluations are read through
// tasks list_gate_evaluations, and status history through
// tasks list_status_history.
func countTerminalTransitions(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) int {
	t.Helper()
	body := e2eutil.ToolObject(t, env.MCP.CallTool("tasks", map[string]any{
		"action":  "list_status_history",
		"task_id": task,
		"limit":   200,
	}))
	raw, err := json.Marshal(body["history"])
	if err != nil {
		t.Fatalf("marshal status history: %v", err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("decode status history %s: %v", raw, err)
	}
	terminal := 0
	for _, entry := range entries {
		switch entry["new_status"] {
		case "checked", "completed", "failed", "escalated":
			terminal++
		}
	}
	return terminal
}

// waitForEscalationRow polls the daemon surface until the worker's escalation for
// task appears, returning its durable row. The polling loop is bounded and the
// failure path prints the worker's stderr, so a fixture that never escalates is
// diagnosable instead of a bare timeout.
func waitForEscalationRow(t *testing.T, env *e2eutil.LocalWorkerEnv, task, stderrPath string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		rows := escalationRows(t, env.MCP, "daemon", map[string]any{"action": "list_escalations"}, "escalations")
		for _, row := range rows {
			if row["task_id"] == task {
				return row
			}
		}
		if time.Now().After(deadline) {
			stderr, _ := os.ReadFile(stderrPath) // #nosec G304 -- test-owned path beneath the isolated temp project.
			t.Fatalf("real worker did not record an escalation for %s\nstderr:\n%s", task, stderr)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func escalationRows(t *testing.T, session *e2eutil.MCPSession, tool string, args map[string]any, key string) []map[string]any {
	t.Helper()
	body := e2eutil.ToolObject(t, session.CallTool(tool, args))
	raw, err := json.Marshal(body[key])
	if err != nil {
		t.Fatalf("marshal %s rows: %v", key, err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
		t.Fatalf("invalid %s list: %s %v", key, raw, err)
	}
	return rows
}

// writeProcessFixture writes the workflow definition the booted worker resolves
// for its project root.
func writeProcessFixture(t *testing.T, root, workflow string) {
	t.Helper()
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.WriteFile(path, []byte(workflow), 0o600); err != nil { // #nosec G304/G306 -- test-owned fixture beneath the isolated temp project.
		t.Fatalf("write process fixture %s: %v", path, err)
	}
}

// requireAbsent asserts none of the given paths exists. It is used as the
// cold-start half of "a read never creates the escalation store"; the positive
// control is the escalation row read later in the same run.
func requireAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("cold read created %s: %v", path, err)
		}
	}
}

// A compile-time guard: the executor lease reference is the shape the wire
// binding carries, and the capstone asserts against that same type so a rename
// cannot silently leave these tests reasoning about a different contract.
var _ = executor.LeaseRef{}

// tableCount reads one table's row count through the shared capstone opener.
// The table name is a package constant at every call site, never caller input.
// tableCount counts rows in table, treating an absent store file or an absent
// table as zero. That is deliberate: for a run where the store was never
// materialized, "no such table" IS the zero-row answer, and the assertion that
// follows cares about a change across the window rather than about the schema
// being present. A real read error still fails.
func tableCount(t *testing.T, dbPath, table string) int {
	t.Helper()
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return 0
	}
	db := e2eutil.OpenCapstoneDBReadOnly(t, dbPath)
	var count int
	// #nosec G201 -- table is a package constant at each call site.
	if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return 0
		}
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

// fakeCloudWorkerBinaryOnce builds the fake cloud worker fixture at most once
// per package run. The runtime package has its own once (it cannot be imported);
// duplicating four lines is cheaper than moving the fixture build into e2eutil
// for one caller.
var (
	fakeCloudWorkerBinaryOnce sync.Once
	fakeCloudWorkerBinaryPath string
	fakeCloudWorkerBinaryErr  error
)

func buildFakeCloudWorkerBinary(t *testing.T) string {
	t.Helper()
	fakeCloudWorkerBinaryOnce.Do(func() {
		dir, err := os.MkdirTemp("", "weft-fake-cloud-worker-*")
		if err != nil {
			fakeCloudWorkerBinaryErr = fmt.Errorf("temp dir for fake cloud worker: %w", err)
			return
		}
		name := "fake-cloud-worker"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		binPath := filepath.Join(dir, name)
		src := filepath.Join(e2eutil.FindRepoRoot(), "test", "e2e", "testdata", "fakecloudworker")
		cmd := exec.Command("go", "build", "-o", binPath, src) // #nosec G204 -- test fixture build with a repo-relative source path.
		cmd.Dir = e2eutil.FindRepoRoot()
		var output bytes.Buffer
		cmd.Stdout = &output
		cmd.Stderr = &output
		if err := cmd.Run(); err != nil {
			fakeCloudWorkerBinaryErr = fmt.Errorf("go build fake cloud worker: %w\n%s", err, output.String())
			return
		}
		fakeCloudWorkerBinaryPath = binPath
	})
	if fakeCloudWorkerBinaryErr != nil {
		t.Fatalf("%v", fakeCloudWorkerBinaryErr)
	}
	if fakeCloudWorkerBinaryPath == "" {
		t.Fatal("fake cloud worker binary path is empty")
	}
	return fakeCloudWorkerBinaryPath
}

// writeCloudDaemonCapabilityPlugin installs the fixture as an OPERATOR-scoped
// daemon plugin. The location matters: internal/app.TrustedDaemonOperatorSource
// trusts a stdio plugin that is not inside <projectRoot>/.weft/plugins, so a
// plugin under the harness HOME selects the cloud-worker credential backend and
// makes `weft worker start` drive worker_lease THROUGH this fixture. That is the
// only way to put a plugin-produced lease result on the host's decode path
// without a production hook.
func writeCloudDaemonCapabilityPlugin(t *testing.T, homeDir, binPath string) {
	t.Helper()
	pluginDir := filepath.Join(homeDir, ".weft", "plugins", "fake-cloud-worker")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("create plugin dir: %v", err)
	}
	manifest := "name: fake-cloud-worker\n" +
		"version: 1.0.0\n" +
		"transport: stdio\n" +
		"binary: " + binPath + "\n" +
		"consumes_credentials: true\n" +
		"components:\n" +
		"  daemon:\n" +
		"    enabled: true\n" +
		"    capabilities:\n" +
		"      - {name: execution:process-drain-recovery-v1, trust: cloud, category: execution}\n" +
		"      - {name: daemon:worker-lifecycle, trust: cloud, category: worker}\n" +
		"      - {name: daemon:worker-fleet, trust: cloud, category: worker}\n" +
		"      - {name: daemon:worker-operator, trust: cloud, category: worker}\n"
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

// writeCloudWorkerDaemonConfig declares the fake codex executor so worker
// startup passes its non-empty-registry check. The fake executor writes to
// E2E_ENGINE_EXEC_LOG, which is the "the executor was never launched" witness.
func writeCloudWorkerDaemonConfig(t *testing.T, root string) {
	t.Helper()
	config := "worker:\n" +
		"  poll_interval: 100ms\n" +
		"  backoff_max: 250ms\n" +
		"executors:\n" +
		"  - name: codex\n" +
		"    adapter: codex\n" +
		"    max_concurrent: 1\n"
	if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte(e2eutil.WorkerFixtureEnvConfig(t, config)), 0o600); err != nil {
		t.Fatalf("write daemon config: %v", err)
	}
}

// TestRefactorA_MalformedLeaseRefusedBeforeEffects pins the HOST half of clause
// (a), "malformed leases ... refused before effects".
//
// The sibling test proves the plugin refuses malformed worker_* REQUESTS. This
// one proves the host refuses a malformed worker_lease RESULT: the fixture daemon
// plugin answers worker_lease with a partial lease (a token and no task id, and
// the mirror shape), and daemonproto.DecodeWorkerLease refuses it with
// CodeInternal + error_kind=malformed_lease (internal/daemon/daemonproto/worker_decode.go).
// The classification's unit pin lives in package daemonproto; what this test
// adds, and the unit pin cannot, is that the refusal reaches a LIVE worker and
// that the worker then acts on nothing at all.
//
// The no-effects half is asserted with four independent witnesses:
//
//  1. the worker's stderr carries the refusal (the rendered text is
//     "worker_lease result missing <field>"; the error_kind detail is NOT part
//     of Error(), so the message is what a log grep can match);
//  2. the fixture's method record contains no delivery frame for the lease — no
//     worker_ack, worker_progress, worker_complete, worker_escalate;
//  3. the fake executor never ran (its exec log is absent or empty);
//  4. no task_progress row and no escalation row was written, and the escalation
//     store was never created.
//
// The worker runs WITHOUT --silent on purpose: --silent clamps stderr to ERROR,
// which would hide the slog.Warn("lease poll error") this test looks for.
// (--quiet is fine: it only sets the executor verbosity.)
func TestRefactorA_MalformedLeaseRefusedBeforeEffects(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		wantField string
	}{
		{"malformed-missing-task", "task_id"},
		{"malformed-missing-token", "lease_token"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			runMalformedLeaseCase(t, tc.mode, tc.wantField)
		})
	}
}

func runMalformedLeaseCase(t *testing.T, mode, wantField string) {
	t.Helper()

	root := t.TempDir()
	homeDir := t.TempDir()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	dbPath := filepath.Join(weftDir, "sdlc.db")

	writeCloudWorkerDaemonConfig(t, root)
	writeCloudDaemonCapabilityPlugin(t, homeDir, buildFakeCloudWorkerBinary(t))

	// The fake codex executor: writes start/end markers into E2E_ENGINE_EXEC_LOG.
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	pathEnv := binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	execLog := filepath.Join(root, "exec.log")
	writeRefactorAFakeCodex(t, filepath.Join(binDir, "codex"))

	recordPath := filepath.Join(root, "worker-methods.log")
	stderrPath := filepath.Join(root, "worker-stderr.log")

	// Registered before the worker starts, so LIFO runs the stop cleanup first
	// and the worker no longer holds a retained workspace when it is removed.
	e2eutil.RemoveRetainedWorkspaces(t, dbPath)
	cmd := exec.Command(e2eutil.HeadBinary(t, "runMalformedLeaseCase"), "worker", "start", "--quiet")
	cmd.Dir = root
	cmd.Env = e2eutil.BuildTestEnv(homeDir, dbPath,
		"PATH="+pathEnv,
		"E2E_ENGINE_EXEC_LOG="+execLog,
		"E2E_ENGINE_SLEEP_SECS=0",
		"WEFT_WORKER_CREDENTIAL="+fakeCloudWorkerCredential(t, "refactor-a-tenant"),
		"WEFT_PLUGIN_ENV_MODE=observe",
		"FAKE_WORKER_LEASE_MODE="+mode,
		"FAKE_WORKER_RECORD="+recordPath,
	)
	stderrFile, err := os.Create(stderrPath) // #nosec G304 -- test-owned path beneath the isolated temp project.
	if err != nil {
		t.Fatalf("create worker stderr log: %v", err)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = stderrFile

	exited, _, err := e2eutil.StartInProcessGroup(cmd)
	if err != nil {
		_ = stderrFile.Close()
		t.Fatalf("start worker: %v", err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		e2eutil.StopProcessGroup(t, cmd, exited)
		_ = stderrFile.Close()
	}
	defer stop()

	// The refusal is the only observable a malformed lease produces: the executor
	// is never launched, so there is no queue or task transition to wait on
	// instead. Wait for the literal message the decode layer renders.
	wantMessage := "worker_lease result missing " + wantField
	deadline := time.Now().Add(20 * time.Second)
	var observed string
	for time.Now().Before(deadline) {
		if lines := requireRecorded(t, recordPath); containsLine(lines, "worker_lease") && capturedStderr(stderrPath, wantMessage) {
			observed = wantMessage
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if observed == "" {
		t.Fatalf("worker never reported %q\nstderr:\n%s\nrecorded methods:\n%s",
			wantMessage, readIfExists(t, stderrPath), requireRecorded(t, recordPath))
	}

	// Witness 2: the fixture saw the lease request and nothing else that delivers
	// a body for it. Only the request/answer frames may appear.
	methods := requireRecorded(t, recordPath)
	if !containsLine(methods, "worker_lease") {
		t.Fatalf("fixture never received worker_lease; recorded:\n%s", methods)
	}
	for _, forbidden := range []string{
		hostproto.MethodWorkerAck,
		hostproto.MethodWorkerProgress,
		daemonproto.MethodWorkerComplete,
		daemonproto.MethodWorkerEscalate,
		hostproto.MethodWorkerGateEvaluation,
	} {
		if containsLine(methods, forbidden) {
			t.Fatalf("malformed lease produced a %s delivery; recorded:\n%s", forbidden, methods)
		}
	}

	// Witness 3: the fake executor never ran. It writes on its first line, so an
	// absent or empty log is conclusive for this fixture.
	if data, err := os.ReadFile(execLog); err == nil && len(strings.TrimSpace(string(data))) != 0 { // #nosec G304 -- test-owned path beneath the isolated temp project.
		t.Fatalf("malformed lease launched the executor: %s", data)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read exec log: %v", err)
	}

	// Witness 4: nothing durable was written. The task list was never told about a
	// queue row either, so the counts here are the ones worker startup itself
	// created — which is why the assertion is "unchanged across the window",
	// measured before and after a second observation rather than against zero.
	progressBefore := tableCount(t, dbPath, "task_progress")
	time.Sleep(250 * time.Millisecond)
	if progressAfter := tableCount(t, dbPath, "task_progress"); progressAfter != progressBefore {
		t.Fatalf("malformed lease advanced task_progress: before=%d after=%d", progressBefore, progressAfter)
	}
	daemonDBPath := filepath.Join(weftDir, "daemon.db")
	requireAbsent(t, daemonDBPath, daemonDBPath+"-wal", daemonDBPath+"-shm", daemonDBPath+".lock")

	// Stop by process group and prove the worker exited.
	pid := cmd.Process.Pid
	stop()
	if e2eutil.PidAlive(pid) {
		t.Fatalf("worker pid %d still alive after StopProcessGroup", pid)
	}
}

// fakeCloudWorkerCredential builds a minimally well-formed credential blob for
// WEFT_WORKER_CREDENTIAL. It needs no valid signature: the fixture daemon plugin
// answers the lease from its env mode and never verifies it, and the host only
// decodes the blob. A WorkER id is set so the pre-registered lifecycle shim
// suppresses the in-process worker_register RPC, which keeps the fixture's method
// record readable (no register frame to filter out).
func fakeCloudWorkerCredential(t *testing.T, tenant string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"tenant_id": tenant,
		"worker_id": "fake-worker-1",
		"exp":       time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("marshal credential payload: %v", err)
	}
	sign := func(part []byte) string { return base64.RawURLEncoding.EncodeToString(part) }
	token := sign([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + sign(payload) + "." + sign([]byte("sig"))
	blob, err := json.Marshal(map[string]any{
		"access_token":  token,
		"refresh_token": token,
		"worker_id":     "fake-worker-1",
		"scope_id":      tenant,
		"attributes":    map[string]string{"scope_id": tenant},
	})
	if err != nil {
		t.Fatalf("marshal credential: %v", err)
	}
	return string(blob)
}

// requireRecorded reads the fixture's method record, returning "" when it does
// not exist yet (the worker may not have polled).
func requireRecorded(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test-owned path beneath the isolated temp project.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		t.Fatalf("read worker method record: %v", err)
	}
	return string(data)
}

func containsLine(blob, line string) bool {
	for _, candidate := range strings.Split(blob, "\n") {
		if strings.TrimSpace(candidate) == line {
			return true
		}
	}
	return false
}

func capturedStderr(path, want string) bool {
	data, err := os.ReadFile(path) // #nosec G304 -- test-owned path beneath the isolated temp project.
	if err != nil {
		return false
	}
	if want == "" {
		return len(data) > 0
	}
	return strings.Contains(string(data), want)
}

// readIfExists returns a diagnostic file's contents, or a placeholder when it is
// not there yet. Used only on failure paths, where a missing log is itself
// information.
func readIfExists(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test-owned path beneath the isolated temp project.
	if err != nil {
		return fmt.Sprintf("<unreadable: %v>", err)
	}
	return string(data)
}

// writeRefactorAFakeCodex writes a POSIX sh executor double that records a start
// line into E2E_ENGINE_EXEC_LOG. It is deliberately minimal: the assertions only
// need to know whether it ran at all, and it must never be reached by a
// malformed-lease test.
func writeRefactorAFakeCodex(t *testing.T, path string) {
	t.Helper()
	script := "#!/bin/sh\n" +
		"input=$(cat)\n" +
		"id=$(printf '%s' \"$input\" | sed -n 's/.*\"id\":\"\\([^\"]*\\)\".*/\\1/p' | head -n1)\n" +
		"printf 'start %s\\n' \"$id\" >> \"$E2E_ENGINE_EXEC_LOG\"\n" +
		"printf 'simulated success for %s\\n' \"$id\"\n" +
		"printf 'end %s success\\n' \"$id\" >> \"$E2E_ENGINE_EXEC_LOG\"\n"
	executortest.WriteFakeEngine(t, path, script)
}

func nativeRecoveryHost(t *testing.T) daemonproto.ProcessHostIdentity {
	t.Helper()
	host, err := procidentity.ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatalf("native process identity source unavailable: %v", err)
	}
	return host
}
