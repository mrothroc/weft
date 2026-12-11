package e2eutil

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

const WorkerConcurrencyEngineScript = `#!/bin/sh
if [ "${1:-}" = --version ]; then echo "codex-cli 0.172.0"; exit; fi
set -eu
inv=$(mktemp -d "$E2E_ENGINE_BARRIER/inv.XXXXXX")
cat > "$inv/input"
pwd > "$inv/cwd"
printf '%s\n' "$0" > "$inv/executable"
printf '%s\n' "$$" > "$inv/pid"
printf 'start %s\n' "$inv" >> "$E2E_ENGINE_EXEC_LOG"
printf '%s\n' "$inv" > "$inv/invocation-marker"
if [ "${E2E_ENGINE_WORKTREE_MARKER:-}" = 1 ] && [ -e .git ] && [ "$(git rev-parse --is-inside-work-tree 2>/dev/null)" = true ]; then
 printf '%s\n' "$inv" > invocation-marker
fi
touch "$inv/ready"
i=0
while [ ! -f "$inv/release" ] && [ ! -f "$E2E_ENGINE_BARRIER/release-all" ]; do
 i=$((i+1)); if [ "$i" -ge 1200 ]; then exit 7; fi
 sleep 0.1
done
if [ "${E2E_ENGINE_WORKTREE_MARKER:-}" = 1 ] && [ -f invocation-marker ]; then
 git add -- invocation-marker
 git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'fixture invocation'
fi
printf 'end %s\n' "$inv" >> "$E2E_ENGINE_EXEC_LOG"
echo 'simulated success'
`

func WorkerConcurrencyWait(t *testing.T, label string, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(WorkerTerminalTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if condition() {
			return
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal(label)
		}
	}
}
func WorkerConcurrencyWrite(t *testing.T, path string, data []byte, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	writeFile := os.WriteFile
	if mode&0111 != 0 {
		writeFile = execproc.WriteExecutable
	}
	if err := writeFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}
func WorkerConcurrencyInvocations(t *testing.T, barrier string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(barrier, "inv.*"))
	if err != nil {
		t.Fatal(err)
	}
	var ready []string
	for _, dir := range dirs {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			ready = append(ready, dir)
		}
	}
	return ready
}

type WorkerConcurrencyEpoch struct {
	Cmd            *exec.Cmd
	Entry          runtimeregistry.Entry
	Stderr, Stdout string
	Exited         <-chan struct{}
	WaitErr        func() error
	stop           func()
}

func (e *WorkerConcurrencyEpoch) Stop() { e.stop() }
func StartWorkerConcurrencyEpoch(t *testing.T, binary string, env *LocalWorkerEnv, epoch string, headless bool, extra ...string) *WorkerConcurrencyEpoch {
	t.Helper()
	logdir := filepath.Join(env.Home, "concurrency", epoch)
	if err := os.MkdirAll(logdir, 0700); err != nil {
		t.Fatal(err)
	}
	childEnv := BuildTestEnv(env.Home, env.DBPath, append([]string{"PATH=" + env.PathEnv, "WEFT_LOG_LEVEL=DEBUG", "WEFT_BUNDLED_PLUGIN_CACHE=", "E2E_ENGINE_EXEC_LOG=" + env.ExecLog}, extra...)...)
	args := []string{"worker", "start", "--silent", "--quiet"}
	if headless {
		args = append(args, "--headless-worker-id", "concurrency-"+epoch, "--headless-log-path", filepath.Join(WorkerRuntime(t, env.Home, childEnv).Workers(), "concurrency-"+epoch+".log"))
	}
	cmd := exec.Command(binary, args...)
	cmd.Dir = env.Root
	cmd.Env = childEnv
	stderrPath, stdoutPath := filepath.Join(logdir, "stderr"), filepath.Join(logdir, "stdout")
	stderr, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := os.Create(stdoutPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = stderr
	cmd.Stdout = stdout
	var bootRead, bootWrite, statusRead, statusWrite *os.File
	if headless {
		var bootErr error
		bootRead, bootWrite, bootErr = os.Pipe()
		if bootErr != nil {
			t.Fatal(bootErr)
		}
		statusRead, statusWrite, bootErr = os.Pipe()
		if bootErr != nil {
			t.Fatal(bootErr)
		}
		defer func() { _ = bootRead.Close(); _ = bootWrite.Close(); _ = statusRead.Close(); _ = statusWrite.Close() }()
		cmd.ExtraFiles = []*os.File{bootRead, statusWrite}
		deadline := time.Now().Add(5 * time.Second)
		if _, bootErr = fmt.Fprintf(bootWrite, "START 1 fixture %d\n", deadline.UnixNano()); bootErr != nil {
			t.Fatal(bootErr)
		}
		if bootErr = statusRead.SetReadDeadline(deadline); bootErr != nil {
			t.Fatal(bootErr)
		}
	}
	exited, waitErr, err := StartInProcessGroup(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if headless {
		_ = bootRead.Close()
		_ = statusWrite.Close()
		reader := bufio.NewReader(statusRead)
		for {
			line, bootErr := reader.ReadString('\n')
			if bootErr != nil {
				_ = bootWrite.Close()
				_ = cmd.Process.Kill()
				<-exited
				t.Fatalf("headless startup: %v", bootErr)
			}
			if strings.HasPrefix(line, "COLLECTOR") {
				continue
			}
			if line != "PREPARED fixture\n" {
				_ = cmd.Process.Kill()
				<-exited
				t.Fatalf("headless startup refused: %q", line)
			}
			if _, bootErr = io.WriteString(bootWrite, "COMMIT fixture\n"); bootErr != nil {
				t.Fatal(bootErr)
			}
			break
		}
	}
	result := &WorkerConcurrencyEpoch{Cmd: cmd, Stderr: stderrPath, Stdout: stdoutPath, Exited: exited, WaitErr: waitErr}
	var once sync.Once
	result.stop = func() {
		once.Do(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(8 * time.Second):
			}
			StopProcessGroup(t, cmd, exited)
			_ = stderr.Close()
			_ = stdout.Close()
		})
	}
	t.Cleanup(result.Stop)
	for _, setting := range extra {
		if barrier, ok := strings.CutPrefix(setting, "E2E_ENGINE_BARRIER="); ok {
			t.Cleanup(func() {
				WorkerConcurrencyWrite(t, filepath.Join(barrier, "release-all"), nil, 0600)
			})
		}
	}
	t.Cleanup(func() {
		if t.Failed() {
			for _, path := range []string{stderrPath, stdoutPath} {
				data, _ := os.ReadFile(path)
				t.Logf("full epoch output %s:\n%s", path, data)
			}
		}
	})
	registry, err := runtimeregistry.NewAt(WorkerRuntime(t, env.Home, cmd.Env).Workers())
	if err != nil {
		t.Fatal(err)
	}
	WorkerConcurrencyWait(t, "owned worker registry acknowledgement missing", func() bool {
		select {
		case <-exited:
			t.Fatalf("worker exited before registry: %v", waitErr())
		default:
		}
		entries, err := registry.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.PID == cmd.Process.Pid {
				result.Entry = entry
				return true
			}
		}
		return false
	})
	if headless && (result.Entry.Mode != runtimeregistry.ModeHeadless || result.Entry.LogPath == "") {
		t.Fatal("owned headless child: capture identity missing")
	}
	return result
}

// The copied runtime remains unchanged; only its byte-preserving launcher is a fixture.
func InstallWorkerConcurrencyDiagnostics(t *testing.T, env *LocalWorkerEnv) string {
	t.Helper()
	sources, err := filepath.Glob(filepath.Join(env.Home, ".weft", "cache", "bundled-plugins-v2", "weft-local", "*", "plugin.yaml"))
	if err != nil || len(sources) != 1 {
		t.Fatalf("selected bundled runtime: %v %v", sources, err)
	}
	source := filepath.Dir(sources[0])
	dest := filepath.Join(env.Home, ".weft", "plugins", "weft-local")
	if err := os.CopyFS(dest, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(dest, "bin", "weft-local")
	original, err := os.ReadFile(runtime)
	if err != nil {
		t.Fatal(err)
	}
	real := runtime + ".real"
	if err := os.Rename(runtime, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(real, 0700); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(env.Home, "concurrency", "providers")
	if err := os.MkdirAll(spool, 0700); err != nil {
		t.Fatal(err)
	}
	sourceCode := fmt.Sprintf(`package main
import("encoding/json";"fmt";"io";"os";"os/exec";"os/signal";"path/filepath";"syscall";"time")
func main(){dir,e:=os.MkdirTemp(%q,"pid-");if e!=nil{panic(e)};open:=func(name string)*os.File{f,e:=os.Create(filepath.Join(dir,name));if e!=nil{panic(e)};return f};in,out,errfile:=open("requests"),open("responses"),open("stderr");cmd:=exec.Command(%q,os.Args[1:]...);cmd.Stdin=io.TeeReader(os.Stdin,in);cmd.Stdout=io.MultiWriter(os.Stdout,out);cmd.Stderr=errfile;cmd.WaitDelay=time.Second;signals:=make(chan os.Signal,4);signal.Notify(signals,syscall.SIGTERM,os.Interrupt);go func(){for range signals{}}();if e=cmd.Start();e!=nil{panic(e)};data,_:=json.Marshal(map[string]any{"pid":cmd.Process.Pid,"parent_pid":os.Getppid(),"executable":%q});os.WriteFile(filepath.Join(dir,"identity.json"),data,0600);e=cmd.Wait();in.Close();out.Close();errfile.Close();os.WriteFile(filepath.Join(dir,"joined"),[]byte(fmt.Sprint(e)),0600);if e!=nil{os.Exit(1)}}
`, spool, real, real)
	buildDir := t.TempDir()
	file := filepath.Join(buildDir, "capture.go")
	WorkerConcurrencyWrite(t, file, []byte(sourceCode), 0600)
	cmd := exec.Command("go", "build", "-o", runtime, file)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build diagnostic launcher: %v\n%s", err, output)
	}
	after, err := os.ReadFile(real)
	if err != nil || sha256.Sum256(original) != sha256.Sum256(after) {
		t.Fatal("selected runtime changed while installing diagnostics")
	}
	t.Logf("diagnostic runtime manifest=%s sha256=%x", sources[0], sha256.Sum256(original))
	return spool
}

// LogWorkerConcurrencyFailure runs after release-all and the existing stop/join.
// Print only the explicit terminal fields below, never the raw request or its
// lease_token/token/secret fields. Queue IDs are bearer tokens, so use them only
// for correlation and redact any occurrence in reasons or joined stderr.
func LogWorkerConcurrencyFailure(t *testing.T, env *LocalWorkerEnv, spool, stderr string, unexpected map[string]string) {
	t.Helper()
	var evidence strings.Builder
	for row, task := range unexpected {
		var status, generation, run, attempt, owner string
		err := env.DB.QueryRow("SELECT status, lease_generation, COALESCE(run_id,''), COALESCE(run_attempt,0), COALESCE(leased_by,'') FROM task_queue WHERE id=?", row).Scan(&status, &generation, &run, &attempt, &owner)
		fmt.Fprintf(&evidence, "queue evidence: task=%s status=%s generation=%s run=%s attempt=%s owner=%s read_error=%v\n", task, status, generation, run, attempt, owner, err)
		// FailTask records its reason on the blocked transition in task_status_log;
		// escalation/completion/cancellation reasons use the same history table.
		var from, to, actor, at, reason string
		err = env.DB.QueryRow("SELECT from_status, to_status, changed_by, changed_at, reason FROM task_status_log WHERE task_id=? AND to_status IN ('blocked','escalated','completed','cancelled') ORDER BY rowid DESC LIMIT 1", task).Scan(&from, &to, &actor, &at, &reason)
		fmt.Fprintf(&evidence, "task terminal history: task=%s from=%s to=%s actor=%s at=%s reason=%q read_error=%v\n", task, from, to, actor, at, reason, err)
	}
	dirs, err := filepath.Glob(filepath.Join(spool, "pid-*"))
	if err != nil {
		fmt.Fprintf(&evidence, "provider capture discovery failed: %v\n", err)
	}
	matched := false
	for _, dir := range dirs {
		codes := make(map[string]string)
		for _, frame := range concurrencyFrames(t, filepath.Join(dir, "responses"), true, true) {
			var response transport.Response
			if json.Unmarshal(frame, &response) == nil {
				codes[response.RequestID] = "none"
				if response.Error != nil {
					codes[response.RequestID] = response.Error.Code
				}
			}
		}
		for _, frame := range concurrencyFrames(t, filepath.Join(dir, "requests"), true, true) {
			var request transport.Request
			if json.Unmarshal(frame, &request) != nil || (request.Method != "worker_fail" && request.Method != "worker_escalate") {
				continue
			}
			var p struct {
				daemonproto.WorkerFailParams
				Event struct{ Reason, Question string }
			}
			if json.Unmarshal(request.Params, &p) != nil {
				continue
			}
			task, ok := unexpected[p.LeaseToken]
			if !ok {
				continue
			}
			matched = true
			kind, reason, generation := "Fail", p.Reason, "unavailable"
			if request.Method == "worker_escalate" {
				kind, reason = "Escalate", p.Event.Reason
			}
			if p.Lease != nil {
				generation = p.Lease.Generation
			}
			code, replied := codes[request.RequestID]
			fmt.Fprintf(&evidence, "provider terminal: method=%s kind=%s task=%s execution=%s generation=%s reason=%q question=%q reply_present=%t reply_error_code=%q\n", request.Method, kind, task, p.ExecutionID, generation, reason, p.Event.Question, replied, code)
		}
		data, err := os.ReadFile(filepath.Join(dir, "stderr"))
		fmt.Fprintf(&evidence, "joined provider stderr (read_error=%v):\n%s\n", err, data)
	}
	if len(unexpected) != 0 && !matched {
		fmt.Fprintln(&evidence, "no matching terminal request: reaping or incomplete capture remain possible")
	}
	data, err := os.ReadFile(stderr) // #nosec G703 -- caller supplies AFStartWorkerWithBinary's private fixture log.
	fmt.Fprintf(&evidence, "joined worker stderr (read_error=%v):\n%s", err, data)
	output := evidence.String()
	for token := range unexpected {
		output = strings.ReplaceAll(output, token, "[lease-redacted]")
	}
	t.Logf("worker concurrency failure diagnostics:\n%s", output)
}

type WorkerConcurrencyProvider struct {
	PID         int
	Dir, Stderr string
	Request     transport.Request
	Response    transport.Response
}

func WorkerConcurrencyRegistration(t *testing.T, spool, workerID string, joined bool) WorkerConcurrencyProvider {
	t.Helper()
	var selected WorkerConcurrencyProvider
	dirs, err := filepath.Glob(filepath.Join(spool, "pid-*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		requests := concurrencyFrames(t, filepath.Join(dir, "requests"), joined, false)
		var registers []transport.Request
		for _, raw := range requests {
			var req transport.Request
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Fatal(err)
			}
			if req.Type == transport.TypeRequest && req.Method == "worker_register" {
				registers = append(registers, req)
			}
		}
		if len(registers) == 0 {
			continue
		}
		if len(registers) != 1 {
			t.Fatal("registration boundary: provider registered more than once")
		}
		var p struct {
			Identity struct {
				WorkerID string `json:"worker_id"`
			} `json:"identity"`
		}
		if err := json.Unmarshal(registers[0].Params, &p); err != nil {
			t.Fatal(err)
		}
		if p.Identity.WorkerID != workerID {
			continue
		}
		if selected.PID != 0 {
			t.Fatal("registration boundary: multiple providers registered one worker")
		}
		var identity struct {
			PID int `json:"pid"`
		}
		data, err := os.ReadFile(filepath.Join(dir, "identity.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(data, &identity); err != nil {
			t.Fatal(err)
		}
		for _, raw := range concurrencyFrames(t, filepath.Join(dir, "responses"), joined, false) {
			var reply transport.Response
			if err := json.Unmarshal(raw, &reply); err != nil {
				t.Fatal(err)
			}
			if reply.Type == transport.TypeResponse && reply.RequestID == registers[0].RequestID {
				var accepted struct {
					Accepted bool   `json:"accepted"`
					WorkerID string `json:"worker_id"`
				}
				if err = json.Unmarshal(reply.Result, &accepted); err != nil {
					t.Fatal(err)
				}
				if reply.Error != nil || !accepted.Accepted || accepted.WorkerID != workerID {
					t.Fatalf("registration boundary: successful response missing: %s", raw)
				}
				selected = WorkerConcurrencyProvider{identity.PID, dir, filepath.Join(dir, "stderr"), registers[0], reply}
			}
		}
		if joined {
			if _, err := os.Stat(filepath.Join(dir, "joined")); err != nil {
				t.Fatal("provider capture: producers not joined")
			}
		}
	}
	return selected
}
func concurrencyFrames(t *testing.T, path string, joined, allowIncomplete bool) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if allowIncomplete {
			t.Logf("capture unavailable: %s: %v", filepath.Base(path), err)
			return nil
		}
		if !joined && os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	if !joined {
		last := strings.LastIndexByte(string(data), '\n')
		if last < 0 {
			return nil
		}
		data = data[:last+1]
	}
	reader := transport.NewReader(strings.NewReader(string(data)))
	var frames [][]byte
	for {
		frame, err := reader.ReadFrame()
		if err == io.EOF {
			return frames
		}
		if err != nil {
			if allowIncomplete {
				t.Logf("capture incomplete: %s (complete frames=%d)", filepath.Base(path), len(frames))
				return frames
			}
			t.Fatalf("capture frame: %v", err)
		}
		frames = append(frames, frame)
	}
}

type WorkerConcurrencyReader struct {
	t         *testing.T
	Transport *plugin.StdioTransport
	mu        sync.Mutex
	serial    int
	Journal   []string
}

func NewWorkerConcurrencyReader(t *testing.T, env *LocalWorkerEnv) *WorkerConcurrencyReader {
	t.Helper()
	runtime := filepath.Join(env.Home, ".weft", "plugins", "weft-local", "bin", "weft-local")
	if _, err := os.Stat(runtime); os.IsNotExist(err) {
		matches, err := filepath.Glob(filepath.Join(env.Home, ".weft", "cache", "bundled-plugins-v2", "weft-local", "*", "bin", "weft-local"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("reader selected runtime: %v %v", matches, err)
		}
		runtime = matches[0]
	}
	tr := plugin.NewStdioTransportNamed(runtime, "weft-local")
	for _, pair := range BuildTestEnv(env.Home, env.DBPath, "WEFT_PROJECT_ROOT="+env.Root, "WEFT_LOG_LEVEL=INFO", "WEFT_BUNDLED_PLUGIN_CACHE=", "PATH="+env.PathEnv) {
		key, value, ok := strings.Cut(pair, "=")
		if ok {
			tr.SetEnv(key, value)
		}
	}
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := plugin.ExchangeHandshake(tr, slog.Default(), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	reader := &WorkerConcurrencyReader{t: t, Transport: tr}
	t.Cleanup(func() {
		_ = tr.Close()
		if t.Failed() {
			for _, event := range reader.Journal {
				t.Log(event)
			}
		}
	})
	return reader
}
func (r *WorkerConcurrencyReader) Call(component, method string, params, out any) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serial++
	raw, err := json.Marshal(params)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	reply, err := r.Transport.Send(ctx, &plugin.Request{Type: transport.TypeRequest, Component: component, Method: method, Params: raw, RequestID: fmt.Sprintf("read-%d", r.serial)})
	r.Journal = append(r.Journal, fmt.Sprintf("%s.%s params=%s reply=%+v error=%v", component, method, raw, reply, err))
	if err != nil {
		r.t.Fatal(err)
	}
	if reply.Error != nil {
		r.t.Fatal(reply.Error)
	}
	if out != nil {
		if err = json.Unmarshal(reply.Result, out); err != nil {
			r.t.Fatalf("reader decode: %v full=%s", err, reply.Result)
		}
	}
}

func CloseWorkerConcurrencyMCP(t *testing.T, session *MCPSession) {
	t.Helper()
	_ = session.Stdin.Close()
	if err := session.reap(5 * time.Second); err != nil {
		t.Fatalf("MCP producer join: %v", err)
	}
}
