package pluginserver_e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

var binaryPath string

type pluginProcess struct {
	writer       *transport.Writer
	reader       *transport.Reader
	cmd          *exec.Cmd
	initResponse transport.InitResponse
}

func TestMain(m *testing.M) {
	tmpDir, err := os.MkdirTemp("", "weft-local-e2e-*")
	if err != nil {
		panic("failed to create temp dir: " + err.Error())
	}

	binName := "weft-local"
	if runtime.GOOS == "windows" {
		binName = "weft-local.exe"
	}
	binaryPath = filepath.Join(tmpDir, binName)

	cmd := exec.Command("go", "build", "-o", binaryPath, "./cmd/weft-local")
	cmd.Dir = findRepoRoot()
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		panic("failed to build weft-local binary: " + err.Error())
	}

	code := m.Run()
	_ = os.RemoveAll(tmpDir)
	os.Exit(code)
}

func spawnPlugin(t *testing.T) *pluginProcess {
	t.Helper()

	homeDir := t.TempDir()
	dbDir := t.TempDir()

	cmd := exec.Command(binaryPath)
	cmd.Dir = homeDir
	cmd.Env = pluginEnv(homeDir, filepath.Join(dbDir, "weft.db"))
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start weft-local plugin: %v", err)
	}

	writer := transport.NewWriter(stdin)
	reader := transport.NewReader(stdout)

	if err := writer.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("WriteFrame init: %v", err)
	}

	frame, err := reader.ReadFrame()
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("ReadFrame init response: %v", err)
	}
	var initResp transport.InitResponse
	if err := json.Unmarshal(frame, &initResp); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("Unmarshal InitResponse: %v", err)
	}
	if initResp.Type != transport.TypeInitResponse {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("init response type = %q, want %q", initResp.Type, transport.TypeInitResponse)
	}

	p := &pluginProcess{
		writer:       writer,
		reader:       reader,
		cmd:          cmd,
		initResponse: initResp,
	}

	t.Cleanup(func() {
		if cmd.ProcessState != nil {
			return
		}
		_ = writer.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown})
		if err := waitForExit(cmd, transport.DefaultShutdownTimeout); err != nil {
			t.Logf("wait for plugin shutdown: %v", err)
		}
	})

	return p
}

func pluginEnv(homeDir, dbPath string) []string {
	envMap := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		envMap[key] = value
	}

	envMap["HOME"] = homeDir
	if runtime.GOOS == "windows" {
		envMap["USERPROFILE"] = homeDir
		envMap["HOMEDRIVE"] = filepath.VolumeName(homeDir)
		envMap["HOMEPATH"] = strings.TrimPrefix(homeDir, filepath.VolumeName(homeDir))
	}
	envMap["WEFT_DB"] = dbPath
	envMap["WEFT_NO_KEYCHAIN"] = "1"
	// Use a per-test unique cache dir (based on homeDir which is already a
	// t.TempDir()) to avoid collisions when tests run in parallel.
	envMap["WEFT_BUNDLED_PLUGIN_CACHE"] = filepath.Join(homeDir, ".weft-cache")
	envMap["WEFT_API_URL"] = ""
	envMap["WEFT_API_TOKEN"] = ""
	envMap["WEFT_AUTH_TOKEN"] = ""

	env := make([]string, 0, len(envMap))
	for key, value := range envMap {
		env = append(env, key+"="+value)
	}
	return env
}

func doRequest(t *testing.T, writer *transport.Writer, reader *transport.Reader, component, method string, params any) transport.Response {
	t.Helper()

	paramsBytes, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	reqID := component + "." + method + "-" + t.Name()
	if err := writer.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: component,
		Method:    method,
		Params:    json.RawMessage(paramsBytes),
		RequestID: reqID,
	}); err != nil {
		t.Fatalf("WriteFrame request: %v", err)
	}

	frame, err := reader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame response: %v", err)
	}
	var resp transport.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal Response: %v", err)
	}
	if resp.RequestID != reqID {
		t.Fatalf("RequestID mismatch: got %q want %q", resp.RequestID, reqID)
	}
	return resp
}

func TestE2E_Startup_Handshake(t *testing.T) {
	p := spawnPlugin(t)
	initResp := p.initResponse

	if initResp.Type != transport.TypeInitResponse {
		t.Fatalf("Type = %q, want %q", initResp.Type, transport.TypeInitResponse)
	}
	if initResp.Name != "weft-local" {
		t.Fatalf("Name = %q, want %q", initResp.Name, "weft-local")
	}
	if initResp.ProtocolVersion != transport.ProtocolVersion {
		t.Fatalf("ProtocolVersion = %q, want %q", initResp.ProtocolVersion, transport.ProtocolVersion)
	}
	if len(initResp.Components) == 0 {
		t.Fatal("Components is empty")
	}
	if !contains(initResp.Components, "projects") {
		t.Fatalf("Components missing projects: %v", initResp.Components)
	}
	t.Logf("weft-local child pid=%d", p.cmd.Process.Pid)
}

func TestE2E_CatalogDiscovery(t *testing.T) {
	p := spawnPlugin(t)

	resp := doRequest(t, p.writer, p.reader, "plugin", transport.MethodPing, map[string]any{})
	requireNoError(t, resp)

	var result struct {
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal ping result: %v", err)
	}
	if _, err := time.Parse(time.RFC3339Nano, result.Timestamp); err != nil {
		t.Fatalf("invalid timestamp %q: %v", result.Timestamp, err)
	}
}

func TestE2E_WriteAndRead_Project(t *testing.T) {
	p := spawnPlugin(t)

	createResp := doRequest(t, p.writer, p.reader, "projects", "create", map[string]any{
		"name":        "e2e-write-project",
		"description": "e2e test",
	})
	created := resultObject(t, createResp)
	projectID := stringField(t, created, "id")
	if projectID == "" {
		t.Fatal("created project id is empty")
	}

	listResp := doRequest(t, p.writer, p.reader, "projects", "list", map[string]any{})
	requireNoError(t, listResp)

	// projects.list returns the paginated envelope {"items":[...],"pagination":{...}}
	// (local stdio list responses were aligned with the BFF/MCP paginated shape).
	var listResult struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listResp.Result, &listResult); err != nil {
		t.Fatalf("Unmarshal projects list: %v", err)
	}
	if len(listResult.Items) == 0 {
		t.Fatalf("projects list is empty; result=%s", listResp.Result)
	}
	for _, project := range listResult.Items {
		if project.ID == projectID {
			return
		}
	}
	t.Fatalf("created project id %q not found in list result=%s", projectID, listResp.Result)
}

func TestE2E_Shutdown(t *testing.T) {
	p := spawnPlugin(t)

	if err := p.writer.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown}); err != nil {
		t.Fatalf("WriteFrame shutdown: %v", err)
	}
	if err := waitForExit(p.cmd, 5*time.Second); err != nil {
		t.Fatalf("plugin did not exit cleanly: %v", err)
	}
	if code := p.cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}

func TestE2E_SignalShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGTERM/SIGINT process semantics differ on windows")
	}

	tests := []struct {
		name   string
		signal syscall.Signal
	}{
		{name: "SIGTERM", signal: syscall.SIGTERM},
		{name: "SIGINT", signal: syscall.SIGINT},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := spawnPlugin(t)

			if err := p.cmd.Process.Signal(tc.signal); err != nil {
				t.Fatalf("Signal(%s): %v", tc.name, err)
			}

			done := make(chan error, 1)
			go func() {
				done <- p.cmd.Wait()
			}()

			var waitErr error
			select {
			case waitErr = <-done:
			case <-time.After(5 * time.Second):
				_ = p.cmd.Process.Kill()
				<-done
				t.Fatal("process did not exit after signal — NotifyContext not wired")
			}
			if waitErr != nil {
				t.Logf("process exited after %s with expected non-zero wait result: %v", tc.name, waitErr)
			}

			state := p.cmd.ProcessState
			if state == nil {
				t.Fatalf("process state is nil after Wait returned")
			}
			ws, ok := state.Sys().(syscall.WaitStatus)
			if !ok {
				t.Fatalf("process state Sys() = %T, want syscall.WaitStatus", state.Sys())
			}
			if ws.Signaled() {
				if ws.Signal() == tc.signal {
					t.Fatalf("process terminated by %s default disposition; NotifyContext not wired", tc.name)
				}
				t.Fatalf("process terminated by signal %s after sending %s; want application-controlled exit", ws.Signal(), tc.name)
			}
			if !ws.Exited() {
				t.Fatalf("process did not report exited after %s; wait status=%v", tc.name, ws)
			}
		})
	}
}

func requireNoError(t *testing.T, resp transport.Response) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected error: %s: %s", resp.Error.Code, resp.Error.Message)
	}
}

func resultObject(t *testing.T, resp transport.Response) map[string]json.RawMessage {
	t.Helper()
	requireNoError(t, resp)

	var result map[string]json.RawMessage
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result object: %v; result=%s", err, resp.Result)
	}
	return result
}

func stringField(t *testing.T, result map[string]json.RawMessage, name string) string {
	t.Helper()

	raw, ok := result[name]
	if !ok {
		t.Fatalf("result missing %q field: %v", name, result)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("unmarshal %q as string: %v", name, err)
	}
	return value
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func waitForExit(cmd *exec.Cmd, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return os.ErrDeadlineExceeded
	}
}

func findRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		panic("failed to get working directory: " + err.Error())
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("could not find repository root (no go.mod found)")
		}
		dir = parent
	}
}
