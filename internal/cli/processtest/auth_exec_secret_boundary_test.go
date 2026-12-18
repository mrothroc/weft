package processtest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// Capture the entire host log stream externally: root's sink remains stderr.

func TestAuthExecProcessSecretBoundaries(t *testing.T) {
	cliartifact.ParallelProcess(t)
	inputs := captureFixtureInputs()

	isolateExecutionCredentialBuildExplicit(t, &inputs)
	checkout, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	fixture := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./plugins/weft-local/testdata/execution-credential")
	host := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./cmd/weft")
	for _, backend := range []string{"stdio", "http"} {
		for _, mode := range []string{"errors", "readiness", "handshake", "plain"} {
			if backend == "http" && mode == "handshake" {
				continue
			}
			for _, verb := range []string{"claim", "exec"} {
				t.Run(backend+"-"+mode+"-"+verb, func(t *testing.T) {
					inputs := inputs.Clone()

					root, home := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
					inputs = fixtureEnvironment(inputs, "WEFT_API_TOKEN", executionCredentialCanary)
					// An executor claim receives a task credential. The coordinator requests
					// issuance using an operator credential; HTTP task-token use is separate.
					if backend == "stdio" && verb == "claim" {
						inputs = fixtureEnvironment(inputs, "WEFT_TASK_TOKEN", executionCredentialCanary)
					}
					manifestPath := filepath.Join(root, ".weft", "plugins", "credential-fixture", "plugin.yaml")
					manifest, err := os.ReadFile(manifestPath)
					if err != nil {
						t.Fatal(err)
					}
					text := strings.Replace(string(manifest), "  tools:\n    enabled: true", "  tools:\n    enabled: true\n  meta:\n    enabled: true", 1)
					var served atomic.Int32
					if backend == "http" {
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							served.Add(1)
							message := "plain control"
							if mode != "plain" {
								message = "fixture-refusal " + executionCredentialCanary
							}
							w.WriteHeader(http.StatusForbidden)
							_ = json.NewEncoder(w).Encode(map[string]any{"code": "FORBIDDEN", "message": message, "details": map[string]any{"nested": []string{message}}})
						}))
						defer server.Close()
						text = strings.Replace(text, "transport: stdio", "transport: http\nendpoint: "+server.URL+"\nauth:\n  type: bearer\n  token_env: WEFT_API_TOKEN", 1)
					} else {
						mustAuthWrite(t, filepath.Join(root, "boundary-mode"), mode)
					}
					mustAuthWrite(t, manifestPath, text)
					args := []string{"tasks", "claim", "--task-id", "scope", "--agent-id", "subject"}
					if verb == "exec" {
						args = []string{"auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", fixture, "child-check"}
					}
					out, stderr, log, result := runBoundaryHostExplicit(t, inputs, host, root, args...)
					if result == nil {
						t.Fatalf("echo-error fixture unexpectedly succeeded: %s %s", out, stderr)
					}
					assertExecutionSecretAbsentExplicit(t, inputs, root, out, stderr, log)
					assertExecutionSecretAbsentExplicit(t, inputs, home)
					if backend == "stdio" {
						markers, err := os.ReadFile(filepath.Join(root, "boundary-methods"))
						if err != nil {
							t.Fatal(err)
						}
						required := "tools/handle"
						if verb == "exec" {
							required = "storage/execution_credential_v1"
						}
						if mode == "readiness" && verb == "claim" {
							required = "storage/ping"
						}
						if mode == "handshake" {
							required = "handshake"
						}
						if !strings.Contains(string(markers), required+"\n") {
							t.Fatalf("intended method not reached: %s", required)
						}
						if verb == "exec" && strings.Contains(string(markers), "storage/ping\n") {
							t.Fatal("credential request performed storage readiness")
						}
					}
					if mode == "plain" {
						if strings.Contains(stderr, "[REDACTED]") {
							t.Fatal("nonsecret diagnostic was rewritten")
						}
					} else if !strings.Contains(stderr, "[REDACTED]") {
						t.Fatal("echo fixture did not exercise a secret-bearing diagnostic")
					}
					if backend == "http" && served.Load() == 0 {
						t.Fatal("real HTTP fixture was not exercised")
					}
					if backend == "stdio" && mode == "errors" && verb == "claim" {
						if !strings.Contains(stderr, `"message":"fixture-refusal [REDACTED]"`) || !strings.Contains(stderr, `"nested"`) {
							t.Fatal("direct claim did not render the sanitized error message and details")
						}
						if !strings.Contains(log, "meta/workflow request failed") {
							t.Fatal("meta bootstrap path was not exercised")
						}
					}
				})
			}
		}
	}
	t.Run("http-task-token-no-fallback", func(t *testing.T) {
		inputs := inputs.Clone()

		root, home := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
		inputs = fixtureEnvironment(inputs, "WEFT_API_TOKEN", "synthetic-broader-operator")
		inputs = fixtureEnvironment(inputs, "WEFT_TASK_TOKEN", executionCredentialCanary)
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(http.StatusForbidden) }))
		defer server.Close()
		path := filepath.Join(root, ".weft", "plugins", "credential-fixture", "plugin.yaml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		manifest := strings.Replace(string(data), "transport: stdio", "transport: http\nendpoint: "+server.URL+"\nauth:\n  type: bearer\n  token_env: WEFT_API_TOKEN", 1)
		mustAuthWrite(t, path, manifest)
		for _, args := range [][]string{{"tasks", "claim", "--task-id", "scope", "--agent-id", "subject"}, {"auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", fixture, "child-check"}} {
			out, stderr, log, result := runBoundaryHostExplicit(t, inputs, host, root, args...)
			if result == nil || !strings.Contains(stderr, `"error_kind":"task_token_transport_unsupported"`) {
				t.Fatal("HTTP selected owner did not refuse task token")
			}
			assertExecutionSecretAbsentExplicit(t, inputs, root, out, stderr, log)
			assertExecutionSecretAbsentExplicit(t, inputs, home)
		}
		if requests.Load() != 0 {
			t.Fatal("HTTP selected owner sent a broader credential")
		}
	})
	t.Run("mcp-error-details", func(t *testing.T) {
		inputs := inputs.Clone()

		root, home := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
		inputs = fixtureEnvironment(inputs, "WEFT_TASK_TOKEN", executionCredentialCanary)
		inputs = fixtureEnvironment(inputs, "WEFT_MCP_DISABLE_STALENESS_CHECK", "1")
		mustAuthWrite(t, filepath.Join(root, "boundary-mode"), "errors")
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, host, "mcp")
		command.Dir, command.Env = root, inputs.Environ()
		session := &precedenceMCP{cmd: command, frames: make(chan []byte, 64)}
		var err error
		session.input, err = command.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output, err := command.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		state, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = state.Close() }()
		log, err := state.OpenFile("host.log", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = log.Close() }()
		var stdout, stderr bytes.Buffer
		command.Stderr = io.MultiWriter(&stderr, log)
		session.captureStderr()
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer close(session.frames)
			scanner := bufio.NewScanner(io.TeeReader(output, &stdout))
			scanner.Buffer(make([]byte, 4096), 1024*1024)
			for scanner.Scan() {
				session.frames <- append([]byte(nil), scanner.Bytes()...)
			}
		}()
		t.Cleanup(func() { _ = session.input.Close(); cancel(); _ = command.Wait(); <-done })
		session.rpc(t, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "secret-boundary", "version": "1"}})
		if err := json.NewEncoder(session.input).Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
			t.Fatal(err)
		}
		reply := session.rpc(t, "tools/call", map[string]any{"name": "tasks", "arguments": map[string]any{"action": "claim", "task_id": "scope", "agent_id": "subject"}})
		if !strings.Contains(string(reply), "fixture-refusal [REDACTED]") || !strings.Contains(string(reply), "nested") {
			t.Fatal("MCP did not expose sanitized message and details")
		}
		if err := session.input.Close(); err != nil {
			t.Fatal(err)
		}
		<-done
		if err := command.Wait(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(root, "host.log"))
		if err != nil {
			t.Fatal(err)
		}
		assertExecutionSecretAbsentExplicit(t, inputs, root, stdout.String(), stderr.String(), string(data))
		assertExecutionSecretAbsentExplicit(t, inputs, home)
	})
	t.Run("root-log-backstop", func(t *testing.T) {
		inputs := inputs.Clone()

		root, home := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
		inputs = fixtureEnvironment(inputs, "WEFT_API_TOKEN", executionCredentialCanary)
		inputs = fixtureEnvironment(inputs, "WEFT_TEST_ROOT_LOG_BOUNDARY", "1")
		self, err := cliartifact.CLIExecutable()
		if err != nil {
			t.Fatal(err)
		}
		out, stderr, log, result := runBoundaryHostExplicit(t, inputs, self, root, "-test.run=^TestAuthExecRootLogBoundaryChild$")
		if result != nil {
			t.Fatal(result)
		}
		assertExecutionSecretAbsentExplicit(t, inputs, root, out, stderr, log)
		assertExecutionSecretAbsentExplicit(t, inputs, home)
		if !strings.Contains(log, "[REDACTED]") {
			t.Fatal("root backstop was not exercised")
		}
	})
}
