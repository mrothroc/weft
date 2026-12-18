package processtest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// These providers speak the real stdio protocol and intentionally return equal
// counts. Only the identifying key set establishes which provider answered.
const precedenceFixtureSource = `package main
import ("bufio"; "encoding/json"; "os"; "path/filepath"; "fmt")
func main() {
 name := filepath.Base(os.Args[0]); dir := filepath.Dir(os.Args[0])
 record := func(s string) { f,e:=os.OpenFile(filepath.Join(dir,name+".calls"),os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600); if e!=nil {panic(e)}; defer f.Close(); fmt.Fprintln(f,s) }
 record("boot")
 scanner:=bufio.NewScanner(os.Stdin); enc:=json.NewEncoder(os.Stdout)
 for scanner.Scan() {
 var m map[string]any; if json.Unmarshal(scanner.Bytes(),&m)!=nil {continue}
 switch m["type"] {
 case "init":
 enc.Encode(map[string]any{"type":"init_response","name":name,"version":"1.0.0","protocol_version":"1.0","components":[]string{"storage","tools"}})
 case "shutdown": return
 case "request":
 record(fmt.Sprintf("%s/%s",m["component"],m["method"]))
 var result any = map[string]any{}
 if m["component"]=="tools" {
 record("call")
 var params struct{ Arguments struct{ Refusal string } }
 raw,_:=json.Marshal(m["params"]); json.Unmarshal(raw,&params)
 if code:=params.Arguments.Refusal; code!="" {
 enc.Encode(map[string]any{"type":"response","request_id":m["request_id"],"error":map[string]any{"code":code,"message":"fixture refusal"}})
 continue
 }
 if name=="project-provider" {result=map[string]any{"action":"search_decisions","count":0}} else {result=map[string]any{"items":[]any{},"total_count":0,"query":"x"}}
 }
 enc.Encode(map[string]any{"type":"response","request_id":m["request_id"],"result":result})
 }
 }
}
`

func TestPluginFailureDiagnosticPrecedesPrimaryError(t *testing.T) {
	f := newPrecedenceFixture(t)
	writePrecedenceFile(t, filepath.Join(f.root, ".weft", "project-root"), "")
	writePrecedenceFile(t, f.schema, `{"type":"object","properties":{"action":{"const":"search_decisions"},"refusal":{"type":"string"}}}`)
	for _, tc := range []struct {
		code, diagnostic string
	}{
		{"UNKNOWN_METHOD", "To disable automatic failure diagnostics explicitly"},
		{"REVIEW_ROOT_REMOTE_UNREACHABLE", "plugin build-version check: skipped"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			out, stderr, err := f.cli(t, "probe", "search_decisions", "--refusal="+tc.code)
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || out != "" {
				t.Fatalf("exit = %v, stdout = %q, stderr = %q", err, out, stderr)
			}
			primary := "Error: " + tc.code + ": fixture refusal\n"
			if !strings.HasSuffix(stderr, primary) {
				t.Fatalf("primary error must be the last stderr line; got:\n%s", stderr)
			}
			if !strings.Contains(stderr, tc.diagnostic) {
				t.Fatalf("missing diagnostic %q in stderr:\n%s", tc.diagnostic, stderr)
			}
		})
	}
}

const precedenceFixtureSchema = `{"type":"object","properties":{"action":{"type":"string","enum":["search_decisions"]}}}`

type precedenceFixture struct {
	root, home, bin, providerDir, schema string
	env                                  []string
}

// Passing provider names builds just the recording providers for another CLI fixture.
func newPrecedenceFixture(t *testing.T, providerOnly ...string) *precedenceFixture {
	t.Helper()
	f := &precedenceFixture{providerDir: t.TempDir()}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	names := providerOnly
	if len(names) == 0 {
		names = []string{"project-provider", "user-provider"}
	}
	src := filepath.Join(f.providerDir, "main.go")
	writePrecedenceFile(t, src, precedenceFixtureSource)
	for _, name := range names {
		build := cliartifact.OwnedGoCommand(t, ctx, "build", "-o", filepath.Join(f.providerDir, name), src)
		if out, err := cliartifact.RunSharedCompile(ctx, build); err != nil {
			t.Fatalf("build provider: %v\n%s", err, out)
		}
	}
	if len(providerOnly) != 0 {
		return f
	}
	f.root, f.home = t.TempDir(), t.TempDir()
	f.bin = filepath.Join(t.TempDir(), "weft")
	build := cliartifact.OwnedGoCommand(t, ctx, "build", "-o", f.bin, cliartifact.RepositoryPath("cmd/weft"))
	if out, err := cliartifact.RunSharedCompile(ctx, build); err != nil {
		t.Fatalf("build host: %v\n%s", err, out)
	}
	// Strip inherited application configuration; preserve the ambient Go environment.
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "WEFT_") && !strings.HasPrefix(entry, "HOME=") {
			f.env = append(f.env, entry)
		}
	}
	f.env = append(f.env, "HOME="+f.home, "WEFT_API_URL=", "WEFT_BUNDLED_PLUGIN_CACHE="+t.TempDir())
	writePrecedenceFile(t, filepath.Join(f.root, ".weft", "config.json"), `{"plugins_disabled":["weft-local","weft-platform","weft-sdlc"]}`)
	for _, p := range []struct{ name, root, component string }{{"project-provider", f.root, "storage"}, {"user-provider", f.home, "tools"}} {
		dir := filepath.Join(p.root, ".weft", "plugins", p.name)
		manifest := fmt.Sprintf("name: %s\nversion: 1.0.0\ntransport: stdio\nbinary: %s\ncomponents:\n  %s:\n    enabled: true\nbundle:\n  tools:\n    - name: probe\n      schema_path: schemas/probe.json\n", p.name, filepath.Join(f.providerDir, p.name), p.component)
		if p.name == "user-provider" {
			manifest += "    - name: unaffected\n      schema: {type: object}\n"
		}
		writePrecedenceFile(t, filepath.Join(dir, "plugin.yaml"), manifest)
		schema := filepath.Join(dir, "schemas", "probe.json")
		writePrecedenceFile(t, schema, precedenceFixtureSchema)
		if p.name == "project-provider" {
			f.schema = schema
		}
	}
	return f
}

func writePrecedenceFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *precedenceFixture) cli(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.bin, args...)
	cmd.Dir = f.root
	cmd.Env = f.env
	var out, errout bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errout
	err := cmd.Run()
	return out.String(), errout.String(), err
}

func (f *precedenceFixture) recorded(t *testing.T, name, kind string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.providerDir, name+".calls"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, s := range strings.Fields(string(data)) {
		if s == kind {
			n++
		}
	}
	return n
}

func assertPrecedenceShape(t *testing.T, body string, project bool) {
	t.Helper()
	var shape map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &shape); err != nil {
		t.Fatalf("response is not provider JSON: %v: %s", err, body)
	}
	keys, forbidden := []string{"items", "total_count", "query"}, []string{"action", "count"}
	if project {
		keys, forbidden = forbidden, keys
	}
	for _, key := range keys {
		if _, ok := shape[key]; !ok {
			t.Fatalf("wrong provider shape: missing %s: %s", key, body)
		}
	}
	for _, key := range forbidden {
		if _, ok := shape[key]; ok {
			t.Fatalf("wrong provider shape: unexpected %s: %s", key, body)
		}
	}
	if project && (string(shape["action"]) != `"search_decisions"` || string(shape["count"]) != "0") {
		t.Fatalf("wrong project response: %s", body)
	}
	if !project && (string(shape["total_count"]) != "0" || string(shape["items"]) != "[]" || string(shape["query"]) != `"x"`) {
		t.Fatalf("wrong fallback response: %s", body)
	}
}

func assertPrecedenceError(t *testing.T, body string) {
	t.Helper()
	for _, part := range []string{"PLUGIN_TOOL_PRECEDENCE_INVERSION", "probe", "project-provider", "rank 4", "user-provider", "rank 3", "schemas/probe.json", "Repair"} {
		if !strings.Contains(body, part) {
			t.Fatalf("refusal missing %q: %s", part, body)
		}
	}
	for _, key := range []string{`"items"`, `"total_count"`, `"query"`, `"action":"search_decisions"`, `"count"`} {
		if strings.Contains(body, key) {
			t.Fatalf("blocked response contains success shape: %s", body)
		}
	}
}

func TestPrecedenceInversion_RealCLIAndLongLivedMCP(t *testing.T) {
	cliartifact.ParallelProcess(t)
	t.Run("unmarked", func(t *testing.T) {
		f := newPrecedenceFixture(t)
		assertMarkerFreeAncestry(t, filepath.Dir(f.root))
		const guidance = "Run `weft init` in the directory that owns the project-local plugins before using its commands or starting MCP there."
		out, stderr, err := f.cli(t, "probe", "search_decisions")
		if err == nil || out != "" || !strings.Contains(stderr, "NO_PROJECT_STORE") || !strings.Contains(stderr, guidance) {
			t.Fatalf("expected project-local command refusal: %v stdout=%s stderr=%s", err, out, stderr)
		}
		session := startPrecedenceMCP(t, f)
		result := string(session.rpc(t, "tools/call", map[string]any{
			"name": "probe", "arguments": map[string]string{"action": "search_decisions"},
		}))
		if !strings.Contains(result, `"isError":true`) || !strings.Contains(result, "NO_PROJECT_STORE") || !strings.Contains(result, guidance) {
			t.Fatalf("expected project-local MCP refusal: %s", result)
		}
		if f.recorded(t, "project-provider", "boot") != 0 || f.recorded(t, "user-provider", "call") != 0 {
			t.Fatal("refused project-local route reached a provider")
		}
	})
	t.Run("marked-precedence", checkMarkedProjectPrecedence)
}

func checkMarkedProjectPrecedence(t *testing.T) {
	f := newPrecedenceFixture(t)
	writePrecedenceFile(t, filepath.Join(f.root, ".weft", "project-root"), "")
	out, stderr, err := f.cli(t, "probe", "search_decisions")
	if err != nil {
		t.Fatalf("healthy CLI: %v %s", err, stderr)
	}
	assertPrecedenceShape(t, out, true)
	if f.recorded(t, "project-provider", "call") != 1 {
		t.Fatal("healthy CLI did not reach project transport")
	}
	if err := os.Remove(f.schema); err != nil {
		t.Fatal(err)
	}
	out, stderr, err = f.cli(t, "probe", "search_decisions")
	if err == nil || out != "" {
		t.Fatalf("expected CLI refusal envelope: err=%v stdout=%s stderr=%s", err, out, stderr)
	}
	assertPrecedenceError(t, stderr)
	envelopeFound := false
	for _, line := range strings.Split(stderr, "\n") {
		var envelope struct {
			Code, Message string
			Details       map[string]any
		}
		if json.Unmarshal([]byte(line), &envelope) == nil && envelope.Code == "PLUGIN_TOOL_PRECEDENCE_INVERSION" && envelope.Details["next_action"] != nil {
			assertPrecedenceError(t, envelope.Message)
			envelopeFound = true
		}
	}
	if !envelopeFound {
		t.Fatalf("CLI missing structured error envelope: %s", stderr)
	}
	if f.recorded(t, "project-provider", "call") != 1 || f.recorded(t, "user-provider", "call") != 0 {
		t.Fatal("blocked CLI reached provider")
	}
	out, stderr, err = f.cli(t, "unaffected")
	if err != nil {
		t.Fatalf("unrelated CLI: %v %s", err, stderr)
	}
	assertPrecedenceShape(t, out, false)
	if f.recorded(t, "user-provider", "call") != 1 {
		t.Fatal("unrelated CLI did not reach transport")
	}
	if f.recorded(t, "project-provider", "boot") != 3 {
		t.Fatal("CLI invocations did not spawn fresh providers")
	}

	session := startPrecedenceMCP(t, f)
	session.listProbe(t, true)
	session.callProbe(t, true, false)
	writePrecedenceFile(t, f.schema, precedenceFixtureSchema)
	session.listProbe(t, true) // disk repair alone leaves published catalog unchanged
	session.callProbe(t, true, false)
	out, stderr, err = f.cli(t, "probe", "search_decisions")
	if err != nil {
		t.Fatalf("repaired CLI: %v %s", err, stderr)
	}
	assertPrecedenceShape(t, out, true)
	before := f.recorded(t, "project-provider", "call")
	session.reload(t)
	session.listProbe(t, false)
	session.callProbe(t, false, true)
	if f.recorded(t, "project-provider", "call") != before+1 {
		t.Fatal("refreshed MCP did not reach project transport")
	}
	if f.recorded(t, "user-provider", "call") != 1 {
		t.Fatal("blocked MCP reached lower provider")
	}
	// The same live process also changes from healthy to blocked on explicit reload.
	if err := os.Remove(f.schema); err != nil {
		t.Fatal(err)
	}
	session.callProbe(t, false, true) // no implicit file watcher
	before = f.recorded(t, "project-provider", "call")
	session.reload(t)
	session.listProbe(t, true)
	session.callProbe(t, true, false)
	if f.recorded(t, "project-provider", "call") != before {
		t.Fatal("MCP reblock reached transport")
	}
}

type precedenceMCP struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	frames chan []byte
	id     int
	stderr *mcpStderrCapture
	// dumped records that a timeout already collected a SIGQUIT dump, so a
	// cleanup that would otherwise report the fatal exit status stays quiet.
	dumped bool
}

func startPrecedenceMCP(t *testing.T, f *precedenceFixture) *precedenceMCP {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	s := &precedenceMCP{cmd: exec.CommandContext(ctx, f.bin, "mcp"), frames: make(chan []byte, 64)}
	s.cmd.Dir = f.root
	// This precedence fixture boots a development host with no stampable provenance.
	// This path no longer exercises the freshness guard.
	s.cmd.Env = append(append([]string(nil), f.env...), "WEFT_MCP_DISABLE_STALENESS_CHECK=1")
	var err error
	s.input, err = s.cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := s.cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	log, err := os.CreateTemp(t.TempDir(), "mcp-stderr")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	s.cmd.Stderr = log
	s.captureStderr()
	if err = s.cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.input.Close()
		cancel()
		_ = s.cmd.Wait()
		_ = log.Close()
		if t.Failed() {
			data, _ := os.ReadFile(log.Name())
			t.Logf("MCP stderr: %s", data)
		}
	})
	go func() {
		defer close(s.frames)
		scanner := bufio.NewScanner(output)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			s.frames <- append([]byte(nil), scanner.Bytes()...)
		}
	}()
	s.rpc(t, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "precedence-test", "version": "1"}})
	if err := json.NewEncoder(s.input).Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *precedenceMCP) rpc(t *testing.T, method string, params any) json.RawMessage {
	t.Helper()
	s.id++
	if err := json.NewEncoder(s.input).Encode(map[string]any{"jsonrpc": "2.0", "id": s.id, "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		select {
		case line, ok := <-s.frames:
			if !ok {
				t.Fatal("MCP exited before response")
			}
			var response struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  json.RawMessage `json:"error"`
			}
			if err := json.Unmarshal(line, &response); err != nil {
				t.Fatalf("non-JSON MCP stdout: %s", line)
			}
			if response.ID != s.id {
				continue
			}
			if len(response.Error) > 0 {
				t.Fatalf("MCP protocol error: %s", line)
			}
			return response.Result
		case <-timer.C:
			s.dumped = true
			diagnostics := mcpTimeoutDiagnostics(s.cmd, s.stderr)
			t.Fatalf("MCP timeout: %s\n%s", method, diagnostics)
		}
	}
}

func (s *precedenceMCP) listProbe(t *testing.T, blocked bool) {
	t.Helper()
	raw := s.rpc(t, "tools/list", map[string]any{})
	var list struct {
		Tools []struct{ Name, Description string }
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "probe" {
			if strings.Contains(tool.Description, "PLUGIN_TOOL_PRECEDENCE_INVERSION") != blocked {
				t.Fatalf("wrong published state: %s", raw)
			}
			return
		}
	}
	t.Fatalf("probe missing from catalog: %s", raw)
}

func (s *precedenceMCP) callProbe(t *testing.T, blocked, project bool) {
	t.Helper()
	raw := s.rpc(t, "tools/call", map[string]any{"name": "probe", "arguments": map[string]any{"action": "search_decisions"}})
	var result struct {
		IsError bool `json:"isError"`
		Content []struct{ Text string }
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result.IsError != blocked || len(result.Content) != 2 {
		t.Fatalf("wrong MCP error envelope: %s", raw)
	}
	var envelope struct {
		DaemonFreshness struct {
			Freshness string `json:"freshness"`
		} `json:"daemon_freshness"`
	}
	last := result.Content[len(result.Content)-1].Text
	if err := json.Unmarshal([]byte(last), &envelope); err != nil {
		t.Fatalf("invalid MCP freshness envelope: %v: %s", err, last)
	}
	if envelope.DaemonFreshness.Freshness != "disabled" {
		t.Fatalf("MCP freshness = %q, want disabled: %s", envelope.DaemonFreshness.Freshness, last)
	}
	if blocked {
		assertPrecedenceError(t, result.Content[0].Text)
	} else {
		assertPrecedenceShape(t, result.Content[0].Text, project)
	}
}

func (s *precedenceMCP) reload(t *testing.T) {
	t.Helper()
	raw := s.rpc(t, "tools/call", map[string]any{"name": "config", "arguments": map[string]any{"action": "reload_plugin", "name": "project-provider"}})
	var result struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.IsError {
		t.Fatalf("reload failed: %v %s", err, raw)
	}
}
