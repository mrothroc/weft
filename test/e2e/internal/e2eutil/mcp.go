package e2eutil

import (
	"bufio"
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
)

// jsonRPCRequest is a JSON-RPC 2.0 request.
type JSONRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// jsonRPCResponse is a JSON-RPC 2.0 response (partial, for test assertions).
type JSONRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// mcpSession manages an MCP subprocess for testing.
type MCPSession struct {
	Cmd    *exec.Cmd
	Stdin  io.WriteCloser
	Reader *bufio.Reader
	T      *testing.T
	NextID int

	// StderrPath is the per-session file receiving the child's stderr. A join
	// error carries its tail, so a child that panics during teardown names its
	// own cause instead of leaving only an exit status.
	StderrPath string
	stderrFile *os.File
	stderrOnce sync.Once

	// reapOnce/reapErr/reapDone make reap idempotent: the test may tear the
	// session down itself and t.Cleanup will still call reap afterwards.
	reapOnce sync.Once
	reapErr  error
	reapDone chan struct{}
}

// mcpSessionLaunch is a fully-computed MCP launch: everything the shared
// lifecycle needs, with no ambient lookup left to do at start time. Each public
// entry point computes one of these and hands it to startMCPSession, so the
// launch/teardown exists once and the entry points differ only in their inputs.
type mcpSessionLaunch struct {
	binary         string
	dir            string
	env            []string
	outsideProject bool
}

// newMCPLaunch computes the launch StartMCP uses: a fresh temp dir holding the
// ungated process file, the assembled test binary, and the standard test env.
func newMCPLaunch(t *testing.T, dbPath string) mcpSessionLaunch {
	t.Helper()
	dir := t.TempDir()
	WriteUngatedProcess(t, dir)
	return mcpLaunchInDir(HeadBinary(t, "StartMCP"), dbPath, dir)
}

// mcpLaunchInDir computes a launch with CWD set to the caller's dir.
func mcpLaunchInDir(binary, dbPath, dir string) mcpSessionLaunch {
	return mcpSessionLaunch{binary: binary, dir: dir, env: BuildTestEnv(dir, dbPath)}
}

// mcpLaunchWithBinary computes a launch for an explicit binary and extra env.
func mcpLaunchWithBinary(binary, dbPath, dir string, envPairs ...string) mcpSessionLaunch {
	return mcpSessionLaunch{binary: binary, dir: dir, env: BuildTestEnv(dir, dbPath, envPairs...)}
}

// startMCPSession is the ONE MCP launch/teardown implementation. It starts the
// given launch, wires the pipes, captures the child's stderr in a per-session
// file under the test's temp dir (so a teardown panic is recoverable), registers
// teardown, and initializes the protocol session.
func startMCPSession(t *testing.T, spec mcpSessionLaunch) *MCPSession {
	t.Helper()
	if !spec.outsideProject {
		MarkProjectInitialized(t, spec.dir)
	}

	// #nosec G702 -- test-selected assembled binary in an isolated root.
	cmd := exec.Command(spec.binary, "mcp")
	cmd.Dir = spec.dir
	cmd.Env = spec.env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}

	// Keep child stderr in a per-session file. Log output belongs on stderr,
	// and a panic trace there is the only evidence of why a child exited 2.
	stderrPath := filepath.Join(t.TempDir(), "mcp-stderr.log")
	stderrFile, err := os.Create(stderrPath) // #nosec G304 -- path is rooted in t.TempDir().
	if err != nil {
		t.Fatalf("create MCP stderr capture: %v", err)
	}
	cmd.Stderr = stderrFile
	// This cleanup is registered before the session's cleanup below, so the
	// session's reap (which closes the file) runs first. It still guarantees
	// the file is closed before t.TempDir removes the directory if Start fails.
	t.Cleanup(func() { _ = stderrFile.Close() })

	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	s := &MCPSession{
		Cmd:        cmd,
		Stdin:      stdin,
		Reader:     bufio.NewReader(stdout),
		T:          t,
		NextID:     1,
		StderrPath: stderrPath,
		stderrFile: stderrFile,
		reapDone:   make(chan struct{}),
	}

	t.Cleanup(func() {
		_ = stdin.Close()
		_ = s.reap(5 * time.Second)
	})

	// Initialize the MCP session.
	s.Initialize()

	return s
}

// StartMCP launches the weft binary in MCP mode with the given database path.
func StartMCP(t *testing.T, dbPath string) *MCPSession {
	t.Helper()
	return startMCPSession(t, newMCPLaunch(t, dbPath))
}

// reaped reports whether a Wait outcome has already been recorded, i.e. whether
// reap has run to completion. Until then the child's exit has not been collected.
func (s *MCPSession) reaped() bool {
	select {
	case <-s.reapDone:
		return true
	default:
		return false
	}
}

// reap waits up to timeout for the child to exit, killing it on expiry and then
// waiting again so a killed child is still collected. The second wait is bounded
// and returns a non-nil error when even the kill does not reap the child, so a
// stuck child cannot wedge teardown. reap is idempotent: cmd.Wait is called at
// most once and later calls (notably the one from t.Cleanup after a test has
// already torn the session down) observe the first result.
func (s *MCPSession) reap(timeout time.Duration) error {
	s.reapOnce.Do(func() {
		defer close(s.reapDone)
		err := s.waitForExit(timeout)
		if err != nil {
			if tail := s.stderrTail(); tail != "" {
				err = fmt.Errorf("%w\n--- child stderr (%s) ---\n%s", err, s.StderrPath, tail)
			}
		}
		s.reapErr = err
	})
	return s.reapErr
}

// stderrTail closes the capture file (the child has exited by now, so no more
// writes can arrive) and returns its trailing contents. It is bounded so a
// noisy child cannot flood the failure message.
func (s *MCPSession) stderrTail() string {
	if s.StderrPath == "" {
		return ""
	}
	s.stderrOnce.Do(func() {
		if s.stderrFile != nil {
			_ = s.stderrFile.Close()
		}
	})
	data, err := os.ReadFile(s.StderrPath) // #nosec G304 -- path is rooted in t.TempDir().
	if err != nil {
		return fmt.Sprintf("(could not read stderr capture: %v)", err)
	}
	const maxTail = 4096
	if len(data) > maxTail {
		data = data[len(data)-maxTail:]
	}
	return strings.TrimSpace(string(data))
}

func (s *MCPSession) waitForExit(timeout time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- s.Cmd.Wait() }()

	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
	}

	// Clean exit did not arrive in time; kill and collect the corpse. The
	// second wait is bounded so an unkillable child still returns an error
	// rather than hanging teardown forever.
	if s.Cmd.Process != nil {
		_ = s.Cmd.Process.Kill()
		select {
		case err := <-done:
			return err
		case <-time.After(timeout):
			return fmt.Errorf("mcp child %d did not exit within %s of Kill", s.Cmd.Process.Pid, timeout)
		}
	}
	return fmt.Errorf("mcp child did not exit within %s and has no process handle", timeout)
}

// initialize sends the MCP initialize request and reads the response.
func (s *MCPSession) Initialize() {
	s.T.Helper()
	resp := s.Send("initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "test-client",
			"version": "1.0.0",
		},
	})

	// Verify server info is present.
	var result map[string]any
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		s.T.Fatalf("unmarshal initialize result: %v", err)
	}

	// Send initialized notification (no ID, no response expected).
	notification := map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}
	data, _ := json.Marshal(notification)
	_, _ = s.Stdin.Write(data)
	_, _ = s.Stdin.Write([]byte("\n"))
}

// send sends a JSON-RPC request and reads the response.
func (s *MCPSession) Send(method string, params any) JSONRPCResponse {
	s.T.Helper()

	id := s.NextID
	s.NextID++

	req := JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	data, err := json.Marshal(req)
	if err != nil {
		s.T.Fatalf("marshal request: %v", err)
	}

	if _, err := s.Stdin.Write(data); err != nil {
		s.T.Fatalf("write request: %v", err)
	}
	if _, err := s.Stdin.Write([]byte("\n")); err != nil {
		s.T.Fatalf("write newline: %v", err)
	}

	// Read response line. Skip any notifications (lines without an "id" matching ours).
	for {
		line, err := s.Reader.ReadString('\n')
		if err != nil {
			s.T.Fatalf("read response: %v", err)
		}

		var resp JSONRPCResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			s.T.Fatalf("unmarshal response %q: %v", line, err)
		}

		if resp.ID == id {
			return resp
		}
		// Otherwise it's a notification; skip it.
	}
}

// callTool invokes tools/call with the given tool name and arguments.
func (s *MCPSession) CallTool(name string, args map[string]any) json.RawMessage {
	s.T.Helper()
	resp := s.Send("tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if resp.Error != nil {
		s.T.Fatalf("tools/call %s returned error: %s", name, string(resp.Error))
	}
	return resp.Result
}

// toolResult represents the result from a tools/call response.
type ToolResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError,omitempty"`
}

// parseToolResult parses a tools/call result into a toolResult.
func ParseToolResult(t *testing.T, raw json.RawMessage) ToolResult {
	t.Helper()
	var result ToolResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("unmarshal tool result: %v", err)
	}
	return result
}

// tryCallTool invokes tools/call and returns the full response including any
// JSON-RPC level error (e.g., "tool not found"). Unlike callTool, this does NOT
// fatal on JSON-RPC errors, allowing tests to assert on tool-not-found scenarios.
func (s *MCPSession) TryCallTool(name string, args map[string]any) JSONRPCResponse {
	s.T.Helper()
	return s.Send("tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
}

// toolText returns the text content from a successful tool result. If the
// tool returned an error (isError=true) the test fails immediately with the
// error text: letting error prose flow into json.Unmarshal produces
// misleading downstream failures (nil maps, "invalid character" errors,
// nil-interface panics) instead of the actual tool error. Tests that EXPECT
// an error must use parseToolResult and assert on IsError directly.
func ToolText(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	result := ParseToolResult(t, raw)
	if len(result.Content) == 0 {
		t.Fatal("tool result has no content")
	}
	if result.IsError {
		t.Fatalf("tool returned error: %s", result.Content[0].Text)
	}
	return result.Content[0].Text
}

// toolObject parses a successful tool response's payload as a JSON object,
// failing the test with the raw payload on mismatch.
func ToolObject(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	text := ToolText(t, raw)
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("tool response is not a JSON object: %v\npayload: %s", err, text)
	}
	return m
}

// toolArray parses a successful tool response's payload as a JSON array of
// objects, failing the test with the raw payload on mismatch.
func ToolArray(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	text := ToolText(t, raw)
	var items []map[string]any
	if err := json.Unmarshal([]byte(text), &items); err != nil {
		t.Fatalf("tool response is not a JSON array: %v\npayload: %s", err, text)
	}
	return items
}

// stringField returns m[key] as a string, failing the test with the full map
// for context when the field is missing or not a string. This replaces the
// unchecked m[key].(string) pattern that panicked the whole test binary with
// "interface conversion: interface {} is nil" when a response was malformed.
func StringField(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key].(string)
	if !ok {
		t.Fatalf("field %q is not a string (got %T) in response: %v", key, m[key], m)
	}
	return v
}

func MCPDB(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "mcp-test.db")
}

// extractItems unwraps a paginated response object and returns the "items" array.
// The MCP list operations return: {"items": [...], "total": N, "offset": 0, "limit": 50}
func ExtractItems(t *testing.T, jsonStr string) []map[string]any {
	t.Helper()
	var wrapper map[string]any
	if err := json.Unmarshal([]byte(jsonStr), &wrapper); err != nil {
		t.Fatalf("unmarshal paginated response: %v", err)
	}
	items, ok := wrapper["items"].([]any)
	if !ok {
		t.Fatalf("response missing 'items' array, got: %s", jsonStr)
	}
	result := make([]map[string]any, len(items))
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("items[%d] is not an object (got %T) in response: %s", i, item, jsonStr)
		}
		result[i] = obj
	}
	return result
}

// CloseAndReap closes the protocol input and collects the host's exit before a
// caller takes a final filesystem snapshot. Cleanup remains idempotent.
func (s *MCPSession) CloseAndReap(timeout time.Duration) error {
	_ = s.Stdin.Close()
	return s.reap(timeout)
}
