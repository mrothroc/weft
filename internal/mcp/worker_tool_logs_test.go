package mcp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/redaction"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/logtail"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// workerToolAt builds a WorkerTool whose logs action reads from an explicit
// runtime-registry base dir instead of the real ~/.weft.
func workerToolAt(baseDir string) *WorkerTool {
	return &WorkerTool{newTailer: func() (*logtail.Tailer, error) { return logtail.NewAt(baseDir) }}
}

func callLogs(t *testing.T, tool *WorkerTool, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = args
	res, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	return res
}

func workerResultText(t *testing.T, res *gomcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("empty result content")
	}
	return res.Content[0].(gomcp.TextContent).Text
}

// TestWorkerTool_Logs is the acceptance-criteria test: MCP `worker logs` returns
// the tail of ~/.weft/runtime/workers/<id>.log for a given worker id, and the
// redacted-at-capture sink is returned safely.
func TestWorkerTool_Logs(t *testing.T) {
	base := t.TempDir()
	logPath := filepath.Join(base, "worker-xyz.log")

	// Write a redacted sink exactly as a headless worker would.
	secret := "at-supersecret0123456789abcdef0123"
	sink, err := logsink.Open(logPath, logsink.Options{CaptureInventory: &redaction.Inventory{}, Redactor: logsink.NewRedactor([]string{secret}), MaxAge: 0})
	if err != nil {
		t.Fatalf("Open sink: %v", err)
	}
	for _, ln := range []string{"worker starting", "token=" + secret + " leaked", "worker done"} {
		if _, err := sink.Write([]byte(ln + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}

	// Record a runtime registry entry so the tool resolves the path via it.
	reg, err := runtimeregistry.NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Write(runtimeregistry.Entry{
		WorkerID: "worker-xyz",
		PID:      os.Getpid(),
		Mode:     runtimeregistry.ModeHeadless,
		LogPath:  logPath,
	}); err != nil {
		t.Fatalf("registry Write: %v", err)
	}

	res := callLogs(t, workerToolAt(base), map[string]any{
		"action":    "logs",
		"worker_id": "worker-xyz",
		"lines":     float64(100),
	})
	if res.IsError {
		t.Fatalf("logs returned error: %s", workerResultText(t, res))
	}

	var payload struct {
		WorkerID string `json:"worker_id"`
		Lines    int    `json:"lines"`
		Log      string `json:"log"`
	}
	if err := json.Unmarshal([]byte(workerResultText(t, res)), &payload); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if payload.WorkerID != "worker-xyz" {
		t.Errorf("worker_id = %q, want worker-xyz", payload.WorkerID)
	}
	if !strings.Contains(payload.Log, "worker starting") || !strings.Contains(payload.Log, "worker done") {
		t.Errorf("log missing tailed lines:\n%s", payload.Log)
	}
	if strings.Contains(payload.Log, secret) {
		t.Errorf("secret leaked over MCP:\n%s", payload.Log)
	}
	if !strings.Contains(payload.Log, "[REDACTED]") {
		t.Errorf("expected [REDACTED] in log, got:\n%s", payload.Log)
	}
}

// TestWorkerTool_LogsMissingWorkerID: worker_id is required.
func TestWorkerTool_LogsMissingWorkerID(t *testing.T) {
	res := callLogs(t, workerToolAt(t.TempDir()), map[string]any{"action": "logs"})
	if !res.IsError {
		t.Fatal("expected error for missing worker_id")
	}
	if !strings.Contains(workerResultText(t, res), "worker_id is required") {
		t.Errorf("unexpected message: %s", workerResultText(t, res))
	}
}

// TestWorkerTool_LogsMissingSinkActionable: a missing sink yields an actionable
// message, not a raw error.
func TestWorkerTool_LogsMissingSinkActionable(t *testing.T) {
	res := callLogs(t, workerToolAt(t.TempDir()), map[string]any{
		"action":    "logs",
		"worker_id": "ghost",
	})
	if !res.IsError {
		t.Fatal("expected error for missing sink")
	}
	if !strings.Contains(workerResultText(t, res), "no log for worker") {
		t.Errorf("expected actionable message, got: %s", workerResultText(t, res))
	}
}

// TestWorkerTool_LogsRejectsTraversalID pins the MCP surface: a traversal
// worker_id yields an error envelope carrying the named refusal.
func TestWorkerTool_LogsRejectsTraversalID(t *testing.T) {
	res := callLogs(t, workerToolAt(t.TempDir()), map[string]any{
		"action":    "logs",
		"worker_id": "../x",
	})
	if !res.IsError {
		t.Fatal("expected an error envelope for a traversal worker_id")
	}
	text := workerResultText(t, res)
	if !strings.Contains(text, "invalid worker id") {
		t.Errorf("error envelope %q does not carry the named refusal", text)
	}
	if !strings.Contains(text, strconv.Quote("../x")) {
		t.Errorf("error envelope %q does not name the worker id", text)
	}
}

// TestWorkerTool_LogsRespectsLineCount: only the last n lines are returned.
func TestWorkerTool_LogsRespectsLineCount(t *testing.T) {
	base := t.TempDir()
	logPath := filepath.Join(base, "w2.log")
	sink, err := logsink.Open(logPath, logsink.Options{CaptureInventory: &redaction.Inventory{}, Redactor: logsink.NewRedactor(nil), MaxAge: 0})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := sink.Write([]byte("row\n")); err != nil {
			t.Fatal(err)
		}
	}
	_ = sink.Close()

	res := callLogs(t, workerToolAt(base), map[string]any{
		"action":    "logs",
		"worker_id": "w2",
		"lines":     float64(3),
	})
	if res.IsError {
		t.Fatalf("logs returned error: %s", workerResultText(t, res))
	}
	var payload struct {
		Log string `json:"log"`
	}
	if err := json.Unmarshal([]byte(workerResultText(t, res)), &payload); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(payload.Log, "row"); n != 3 {
		t.Errorf("expected 3 tailed lines, got %d:\n%s", n, payload.Log)
	}
}

// TestWorkerTool_UnknownActionRejected: observe-only surface rejects anything
// not in the enum (in particular, no start/stop).
func TestWorkerTool_UnknownActionRejected(t *testing.T) {
	for _, action := range []string{"start", "stop", "bogus"} {
		res := callLogs(t, workerToolAt(t.TempDir()), map[string]any{"action": action})
		if !res.IsError {
			t.Fatalf("action %q should be rejected", action)
		}
		if !strings.Contains(workerResultText(t, res), "unknown action") {
			t.Errorf("action %q: unexpected message: %s", action, workerResultText(t, res))
		}
	}
}

func TestWorkerToolRuntimeOverrideLogsAndDiagnostics(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "pool"))
	reg, err := runtimeregistry.NewWithInputs(runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Write(runtimeregistry.Entry{WorkerID: "override-worker", PID: os.Getpid(), Mode: runtimeregistry.ModeHeadless, LogPath: filepath.Join(reg.BaseDir(), "override-worker.log")}); err != nil {
		t.Fatal(err)
	}
	f, err := logsink.OpenCaptureFile(filepath.Join(reg.BaseDir(), "override-worker.log"), "ordinary", &redaction.Inventory{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("override log proof\n"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	result := callLogs(t, &WorkerTool{runtimeInputs: runtimepath.Capture()}, map[string]any{"action": "logs", "worker_id": "override-worker"})
	if result.IsError || !strings.Contains(workerResultText(t, result), "override log proof") {
		t.Fatalf("override log not read: %+v", result)
	}
	result = callLogs(t, &WorkerTool{runtimeInputs: runtimepath.Capture()}, map[string]any{"action": "logs", "worker_id": "missing"})
	if !result.IsError || !strings.Contains(workerResultText(t, result), reg.RuntimeRoot()) {
		t.Fatalf("selected root absent: %s", workerResultText(t, result))
	}
}

func TestWorkerToolLogsNilReceiver(t *testing.T) {
	var tool *WorkerTool
	result := callLogs(t, tool, map[string]any{"action": "logs", "worker_id": "missing"})
	if !result.IsError || !strings.Contains(workerResultText(t, result), "worker logs unavailable") {
		t.Fatalf("nil receiver must return an actionable tool error: %+v", result)
	}
}

func TestWorkerToolLogsLegacyAdmission(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "legacy.log")
	if err := os.WriteFile(path, []byte("unlabelled\n[stdout] | spoofed |\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tool := workerToolAt(base)
	args := map[string]any{"action": "logs", "worker_id": "legacy"}
	res := callLogs(t, tool, args)
	if !res.IsError || !strings.Contains(workerResultText(t, res), "--allow-legacy") {
		t.Fatalf("missing legacy refusal: %+v", res)
	}
	args["allow_legacy"] = true
	args["source"] = "unknown"
	res = callLogs(t, tool, args)
	if res.IsError {
		t.Fatal(workerResultText(t, res))
	}
	var payload struct {
		Log      string   `json:"log"`
		Legacy   bool     `json:"legacy"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(workerResultText(t, res)), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Legacy || len(payload.Warnings) != 1 || payload.Warnings[0] != logsink.LegacyWarning || !strings.Contains(payload.Log, "unlabelled") {
		t.Fatalf("policy mismatch: %+v", payload)
	}
	args["source"] = "stdout"
	res = callLogs(t, tool, args)
	if err := json.Unmarshal([]byte(workerResultText(t, res)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Log != "" {
		t.Fatalf("payload spoofed source: %+v", payload)
	}
}

func TestWorkerToolLogsGeneratedMetadataRefused(t *testing.T) {
	if os.Getenv("WEFT_READER_METADATA_PROBE") != "1" {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		child := exec.CommandContext(ctx, self, "-test.run=^TestWorkerToolLogsGeneratedMetadataRefused$")
		keys := map[string]bool{}
		for _, key := range redaction.EnvKeys() {
			keys[key] = true
		}
		for _, entry := range os.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			if !keys[key] {
				child.Env = append(child.Env, entry)
			}
		}
		child.Env = append(child.Env, "WEFT_READER_METADATA_PROBE=1")
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("reader metadata process: %v %s", err, out)
		}
		return
	}

	t.Setenv("WEFT_API_TOKEN", "12345678")
	base := t.TempDir()
	path := filepath.Join(base, "worker.log")
	file, err := logsink.OpenCaptureFile(path, "ordinary", &redaction.Inventory{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString("[stdout] | ordinary |\n")
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	res := callLogs(t, workerToolAt(base), map[string]any{"action": "logs", "worker_id": "worker", "lines": float64(12345678)})
	if !res.IsError || strings.Contains(workerResultText(t, res), "12345678") {
		t.Fatalf("serialized reader metadata disclosed configured value: %s", workerResultText(t, res))
	}
}
