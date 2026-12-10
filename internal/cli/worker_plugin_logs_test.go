package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
)

const workerPluginSecret = "distinctLEFT-halfRIGHT-distinct"

func TestWorkerPluginDiagnosticChild(t *testing.T) {
	mode := os.Getenv("WEFT_TEST_PLUGIN_DIAGNOSTIC")
	if mode == "" {
		return
	}
	if mode == "plugin" {
		r, w := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
		for {
			raw, err := r.ReadFrame()
			if err != nil {
				return
			}
			var req plugin.Request
			if json.Unmarshal(raw, &req) != nil {
				os.Exit(2)
			}
			if req.Type == plugin.TypeShutdown {
				return
			}
			for _, msg := range []string{"ordinary before", workerPluginSecret[:13], workerPluginSecret[13:], "ordinary after"} {
				if err := w.WriteFrame(wire.Progress{Type: plugin.TypeProgress, RequestID: req.RequestID, Message: msg}); err != nil {
					os.Exit(2)
				}
				if _, err := fmt.Fprintln(os.Stderr, msg); err != nil {
					os.Exit(2)
				}
			}
			if err := w.WriteFrame(plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(`{}`)}); err != nil {
				os.Exit(2)
			}
		}
	}
	t.Setenv("WEFT_API_TOKEN", workerPluginSecret)
	capture, err := startCapture(os.Getenv("WEFT_TEST_PLUGIN_LOG"))
	if err != nil {
		t.Fatal(err)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(capture.writer, &slog.HandlerOptions{Level: slog.LevelDebug})))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransportNamed(self, "worker-plugin-fixture", "-test.run=^TestWorkerPluginDiagnosticChild$")
	tr.SetEnv("WEFT_TEST_PLUGIN_DIAGNOSTIC", "plugin")
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := tr.Send(ctx, &plugin.Request{Type: plugin.TypeRequest, RequestID: "worker-plugin-request"}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := capture.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerPluginLogs(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The reader has no configured secret; it cannot conceal a write-time failure.
	for _, key := range []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID", "WEFT_TASK_TOKEN", "WEFT_WORKER_CREDENTIAL", "WEFT_LEASE_ROOT_AUTH"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	base := runtimeLayoutForTest(t, home).Workers()
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "plugin-worker.log")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^TestWorkerPluginDiagnosticChild$")
	child.Env = append(os.Environ(), "WEFT_TEST_PLUGIN_DIAGNOSTIC=worker", "WEFT_TEST_PLUGIN_LOG="+path)
	if out, err := child.CombinedOutput(); err != nil {
		data, _ := os.ReadFile(path)
		t.Fatalf("capture fixture: %v: %s; log=%s", err, out, data)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	previous := workerLogsCmd.OutOrStdout()
	workerLogsCmd.SetOut(&out)
	defer workerLogsCmd.SetOut(previous)
	if err := runWorkerLogs(workerLogsCmd, "plugin-worker", 100, testRuntimeInputs()); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{string(data), out.String()} {
		for _, part := range []string{workerPluginSecret[:13], workerPluginSecret[13:]} {
			if strings.Contains(output, part) {
				t.Errorf("plugin secret fragment persisted: %q", output)
			}
		}
		if !strings.Contains(output, "ordinary before") || !strings.Contains(output, "ordinary after") {
			t.Errorf("ordinary progress lost: %q", output)
		}
	}
}
