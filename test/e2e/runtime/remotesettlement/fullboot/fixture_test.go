//go:build unix

package fullboot

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func write(t testing.TB, path, text string, mode os.FileMode) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, []byte(text), mode)) // #nosec G703 -- All callers supply paths in this fixture's owned temporary roots.
}
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

const workflow = `process: {name: receipt-resume}
initial: bootstrap
states:
 - name: bootstrap
   executor_action: execute
   prompt_template: BOOTSTRAP_ENTRY
 - name: perform
   executor_action: execute
   prompt_template: PERFORM_ENTRY
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: bootstrap, to: [perform]}
 - {from: perform, to: [delivered]}
`

type fixture struct {
	root, home, runtime, bin, evidence, winner, decoy, marker string
	env                                                       []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{root: t.TempDir(), home: t.TempDir(), runtime: t.TempDir(), bin: t.TempDir(), evidence: t.TempDir()}
	var err error
	f.root, err = filepath.EvalSymlinks(f.root)
	must(t, err)
	f.runtime, err = filepath.EvalSymlinks(f.runtime)
	must(t, err)
	must(t, os.Chmod(f.runtime, 0700))
	write(t, filepath.Join(f.root, ".weft/config.json"), `{"process":"receipt-resume","plugins_disabled":["weft-local"]}`, 0600)
	write(t, filepath.Join(f.root, ".weft/process.yaml"), workflow, 0600)
	// Reuse the harness's registered adapter recipe without naming an installed
	// product. The alias is deliberately different from the executable command.
	var config daemon.Config
	must(t, yaml.Unmarshal([]byte(e2eutil.WorkerConfigYAML()), &config))
	adapter := config.Executors[0].Adapter
	daemonYAML := strings.Replace(e2eutil.WorkerConfigYAML(), "name: "+config.Executors[0].Name, "name: receipt-engine", 1)
	write(t, filepath.Join(f.root, ".weft/daemon.yaml"), daemonYAML, 0600)
	executortest.WriteFakeEngine(t, filepath.Join(f.bin, adapter), `#!/bin/sh
set -eu
FULLBOOT_EVIDENCE=`+quote(f.evidence)+`
printf '%s\n' "$$" >> "$FULLBOOT_EVIDENCE/starts"
cat > "$FULLBOOT_EVIDENCE/stdin-$$"
printf '%s\n' "$@" > "$FULLBOOT_EVIDENCE/argv-$$"
thread="receipt-session"
message="fixture success"
`+e2eutil.NativeCodexStream("message", "thread")+`
printf '%s\n' "$$" >> "$FULLBOOT_EVIDENCE/completions"
`)
	for _, name := range []string{"osascript", "notify-send"} {
		e2eutil.WriteNotifyShim(t, filepath.Join(f.bin, name), filepath.Join(f.evidence, "notifier"))
	}
	f.env = e2eutil.BuildTestEnv(f.home, "", "WEFT_DB=", "WEFT_HOME="+filepath.Join(f.home, ".weft"), "WEFT_RUNTIME_DIR="+f.runtime, "PATH="+f.bin+string(os.PathListSeparator)+os.Getenv("PATH"), "WEFT_LOG_LEVEL=INFO", "WEFT_E2E_HOST_MANIFEST=", "WEFT_WORKER_CREDENTIAL=", "WEFT_REFRESH_TOKEN=", "WEFT_API_KEY=", "WEFT_TENANT_ID=")
	// The normal provisioner needs a genuine clean repository. Git writes occur
	// only inside the test-owned project, never the checkout.
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "fixture root"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = f.root
		cmd.Env = f.env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture repository: %v: %s", err, out)
		}
	}
	return f
}

func (f *fixture) install(t *testing.T, socket string) {
	t.Helper()
	binary, err := os.Executable()
	must(t, err)
	f.marker = filepath.Join(f.evidence, "decoy-refusal")
	f.decoy = filepath.Join(f.home, ".weft/plugins/receipt-decoy")
	f.winner = filepath.Join(f.root, ".weft/plugins/receipt-settlement")
	write(t, filepath.Join(f.decoy, "entry"), "#!/bin/sh\nprintf 'refused\\n' >> "+quote(f.marker)+"\nexit 2\n", 0700)
	write(t, filepath.Join(f.winner, "entry"), "#!/bin/sh\nexport WEFT_FULLBOOT_SOCKET="+quote(socket)+"\nexec "+quote(binary)+"\n", 0700)
	for _, decoy := range []bool{true, false} {
		name, dir, tool, trust := "receipt-settlement", f.winner, "settlement_fixture", "cloud"
		dependency := "dependencies: [{name: receipt-decoy, version: '>=1.0.0'}]\n"
		if decoy {
			name, dir, tool, trust = "receipt-decoy", f.decoy, "settlement_decoy", "local"
			dependency = ""
		}
		manifest := fmt.Sprintf(`name: %s
version: 1.0.0
description: Native settlement fixture
transport: stdio
binary: entry
consumes_local_store: false
%scomponents:
  storage: {enabled: true}
  patterns: {enabled: true}
  daemon:
    enabled: true
    capabilities:
      - {name: 'execution:process-drain-recovery-v1', category: execution, trust: %s, label: Process recovery}
      - {name: 'daemon:worker-lifecycle', category: processing, trust: %s, label: Fixture lifecycle}
      - {name: 'fixture:settlement', category: processing, trust: %s, label: Fixture inspection}
bundle:
  tools:
    - {name: %s, description: Native fixture control, component: daemon, schema_path: schema.json}
  metadata:
    action_capabilities:
      %s.create: 'fixture:settlement'
      %s.inspect: 'fixture:settlement'
      %s.rotate_reopen: 'fixture:settlement'
      %s.deliver: 'fixture:settlement'
      %s.barrier: 'fixture:settlement'
`, name, dependency, trust, trust, trust, tool, tool, tool, tool, tool, tool)
		write(t, filepath.Join(dir, "plugin.yaml"), manifest, 0600)
		write(t, filepath.Join(dir, "schema.json"), `{"type":"object","required":["action"],"properties":{"action":{"type":"string","enum":["create","inspect","rotate_reopen","deliver","barrier"]},"nonce":{"type":"string"}}}`, 0600)
	}
}

type capture struct {
	mu sync.Mutex
	b  strings.Builder
}

func (c *capture) Write(p []byte) (int, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.b.Write(p) }
func (c *capture) String() string              { c.mu.Lock(); defer c.mu.Unlock(); return c.b.String() }

type foreground struct {
	cmd  *exec.Cmd
	done <-chan struct{}
	wait func() error
	logs *capture
	once sync.Once
}

func launch(t *testing.T, f *fixture, args ...string) *foreground {
	t.Helper()
	cmd := exec.Command(e2eutil.HeadBinary(t, "fullboot.launch"), args...)
	cmd.Dir = f.root
	cmd.Env = f.env
	logs := new(capture)
	cmd.Stderr = logs
	done, wait, err := e2eutil.StartInProcessGroup(cmd)
	must(t, err)
	p := &foreground{cmd: cmd, done: done, wait: wait, logs: logs}
	t.Cleanup(func() {
		p.stop(t)
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	return p
}
func (p *foreground) stop(t *testing.T) {
	t.Helper()
	p.once.Do(func() { e2eutil.StopProcessGroup(t, p.cmd, p.done) })
}

type session struct {
	p     *foreground
	in    io.WriteCloser
	lines chan []byte
	next  int
}

func startMCP(t *testing.T, f *fixture) *session {
	t.Helper()
	cmd := exec.Command(e2eutil.HeadBinary(t, "fullboot.startMCP"), "mcp")
	cmd.Dir = f.root
	cmd.Env = f.env
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	logs := new(capture)
	cmd.Stderr = logs
	done, wait, err := e2eutil.StartInProcessGroup(cmd)
	must(t, err)
	p := &foreground{cmd: cmd, done: done, wait: wait, logs: logs}
	s := &session{p: p, in: in, lines: make(chan []byte, 16)}
	go func() {
		defer close(s.lines)
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 4096), 4*1024*1024)
		for scanner.Scan() {
			s.lines <- append([]byte(nil), scanner.Bytes()...)
		}
	}()
	t.Cleanup(func() {
		s.close(t)
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	s.send(t, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "fixture", "version": "1"}})
	_, err = io.WriteString(in, "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n")
	must(t, err)
	return s
}
func (s *session) close(t *testing.T) { t.Helper(); _ = s.in.Close(); s.p.stop(t) }
func (s *session) send(t *testing.T, method string, params any) json.RawMessage {
	t.Helper()
	s.next++
	id := s.next
	must(t, json.NewEncoder(s.in).Encode(e2eutil.JSONRPCRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}))
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-s.lines:
			if !ok {
				t.Fatalf("MCP EOF: %s", s.p.logs.String())
			}
			var v struct {
				ID     int
				Result json.RawMessage
				Error  json.RawMessage
			}
			must(t, json.Unmarshal(line, &v))
			if v.ID == id {
				if len(v.Error) > 0 {
					t.Fatalf("MCP error: %s", v.Error)
				}
				return v.Result
			}
		case <-timer.C:
			t.Fatalf("MCP %s timed out: %s", method, s.p.logs.String())
		}
	}
}
func (s *session) call(t *testing.T, name string, args map[string]any) (e2eutil.ToolResult, map[string]any) {
	t.Helper()
	raw := s.send(t, "tools/call", map[string]any{"name": name, "arguments": args})
	result := e2eutil.ParseToolResult(t, raw)
	fields := map[string]any{}
	if len(result.Content) > 0 {
		if err := json.Unmarshal([]byte(result.Content[0].Text), &fields); err != nil {
			if !result.IsError {
				t.Fatalf("non-JSON tool response: %s", result.Content[0].Text)
			}
			fields["error_text"] = result.Content[0].Text
		}
	}
	return result, fields
}
func (s *session) fixture(t *testing.T, action, nonce string) map[string]any {
	t.Helper()
	result, fields := s.call(t, "settlement_fixture", map[string]any{"action": action, "nonce": nonce})
	if result.IsError {
		t.Fatalf("fixture %s: %+v", action, result)
	}
	return fields
}
func await(t *testing.T, what string, predicate func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if predicate() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out: %s", what)
		case <-ticker.C:
		}
	}
}
