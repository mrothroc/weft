package plugin

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestStdioTransport_EchoPlugin(t *testing.T) {
	pluginSrc := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg map[string]interface{}
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		msgType, _ := msg["type"].(string)
		if msgType == "shutdown" {
			os.Exit(0)
		}
		if msgType == "request" {
			reqID, _ := msg["request_id"].(string)
			resp := map[string]interface{}{
				"type":       "response",
				"request_id": reqID,
				"result":     msg["params"],
			}
			data, _ := json.Marshal(resp)
			fmt.Fprintln(os.Stdout, string(data))
		}
	}
}
`
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "main.go")
	if err := os.WriteFile(srcFile, []byte(pluginSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	binFile := filepath.Join(dir, "echo-plugin")

	buildCmd := exec.CommandContext(context.Background(), "go", "build", "-o", binFile, srcFile)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("building test plugin: %v\n%s", err, out)
	}

	transport := NewStdioTransport(binFile)
	if err := transport.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	transport.StartReadLoop()
	defer transport.Close()

	params, _ := json.Marshal(map[string]string{"key": "value"})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	resp, err := transport.Send(ctx, &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    params,
		RequestID: "req_001",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	var result map[string]string
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if result["key"] != "value" {
		t.Errorf("result[key] = %q, want %q", result["key"], "value")
	}
}

func TestStdioTransport_ContextCancellation(t *testing.T) {
	pluginSrc := `package main

import "time"

func main() {
	time.Sleep(1 * time.Hour)
}
`
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "main.go")
	if err := os.WriteFile(srcFile, []byte(pluginSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	binFile := filepath.Join(dir, "sleep-plugin")

	buildCmd := exec.CommandContext(context.Background(), "go", "build", "-o", binFile, srcFile)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("building test plugin: %v\n%s", err, out)
	}

	transport := NewStdioTransport(binFile)
	if err := transport.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	transport.StartReadLoop()
	defer func() {
		if transport.cmd.Process != nil {
			transport.cmd.Process.Kill()
		}
		transport.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	params, _ := json.Marshal(map[string]string{})
	_, err := transport.Send(ctx, &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		Params:    params,
		RequestID: "req_timeout",
	})
	if err == nil {
		t.Fatal("expected error from context cancellation")
	}
}

func TestRemoveEnvKey(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"WEFT_API_TOKEN=secret",
		"HOME=/home/me",
		"WEFT_API_TOKEN=duplicate-should-also-go",
	}
	got := removeEnvKey(in, "WEFT_API_TOKEN")
	for _, kv := range got {
		if len(kv) >= len("WEFT_API_TOKEN=") && kv[:len("WEFT_API_TOKEN=")] == "WEFT_API_TOKEN=" {
			t.Fatalf("removeEnvKey did not strip WEFT_API_TOKEN: %v", got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 entries left, got %d: %v", len(got), got)
	}

	// Removing a key that does not exist is a no-op.
	out := removeEnvKey([]string{"PATH=/usr/bin"}, "MISSING")
	if len(out) != 1 || out[0] != "PATH=/usr/bin" {
		t.Errorf("removeEnvKey(missing) altered list: %v", out)
	}

	// Empty key is a no-op.
	out = removeEnvKey([]string{"PATH=/usr/bin"}, "")
	if len(out) != 1 || out[0] != "PATH=/usr/bin" {
		t.Errorf("removeEnvKey(\"\") altered list: %v", out)
	}
}

// TestStdioTransport_UnsetEnv_StripsCredentialFromChildEnv proves the actual
// child process environment does not contain a credential variable when
// UnsetEnv is called, even when the parent process has it set in os.Environ().
// This is the load-bearing assertion that closes the os.Environ()-inheritance
// leak: a non-consuming plugin must not see the operator's WEFT_API_TOKEN.
func TestStdioTransport_UnsetEnv_StripsCredentialFromChildEnv(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "operator-secret")

	transport := NewStdioTransport("/bin/true")
	transport.UnsetEnv("WEFT_API_TOKEN")

	if transport.cmd.Env == nil {
		t.Fatal("cmd.Env is nil; UnsetEnv must initialise it from os.Environ()")
	}
	for _, kv := range transport.cmd.Env {
		if len(kv) >= len("WEFT_API_TOKEN=") && kv[:len("WEFT_API_TOKEN=")] == "WEFT_API_TOKEN=" {
			t.Fatalf("WEFT_API_TOKEN leaked into child env: %s", kv)
		}
	}

	// Sanity: Unrelated env vars are still present (HOME or PATH should be).
	hasOther := false
	for _, kv := range transport.cmd.Env {
		if len(kv) > 0 && kv != "WEFT_API_TOKEN=operator-secret" {
			hasOther = true
			break
		}
	}
	if !hasOther {
		t.Error("child env was emptied; UnsetEnv should only strip the named key")
	}
}

// TestStdioTransport_UnsetEnv_AfterSetEnv proves that UnsetEnv removes a key
// even when SetEnv had previously added it. Order matters: this is the path
// the recoverable transport takes when both SetEnv and UnsetEnv are queued.
func TestStdioTransport_UnsetEnv_AfterSetEnv(t *testing.T) {
	transport := NewStdioTransport("/bin/true")
	transport.SetEnv("WEFT_API_TOKEN", "should-be-stripped")
	transport.UnsetEnv("WEFT_API_TOKEN")

	for _, kv := range transport.cmd.Env {
		if len(kv) >= len("WEFT_API_TOKEN=") && kv[:len("WEFT_API_TOKEN=")] == "WEFT_API_TOKEN=" {
			t.Fatalf("WEFT_API_TOKEN was not stripped after SetEnv+UnsetEnv: %s", kv)
		}
	}
}
