// A synthetic issuer and provider client for host contract tests.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

const token = "synthetic-issued-token-123"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "child-check":
			valid := os.Getenv("WEFT_TASK_TOKEN") == token
			for _, key := range append(coreplugin.CredentialEnvKeys(), "WEFT_WORKER_CREDENTIAL") {
				if key != "WEFT_TASK_TOKEN" && os.Getenv(key) != "" {
					valid = false
				}
			}
			for _, arg := range os.Args {
				if strings.Contains(arg, token) {
					valid = false
				}
			}
			if !valid {
				os.Exit(3)
			}
			fmt.Println("child-ok")
			return
		case "child-exit":
			os.Exit(23)
		case "child-signal":
			grandchild := exec.Command("/bin/sleep", "120")
			if grandchild.Start() != nil {
				os.Exit(4)
			}
			data, _ := json.Marshal([]int{os.Getpid(), grandchild.Process.Pid})
			if writeExecutionEvidence(".", "child-pids.json", data) != nil {
				os.Exit(5)
			}
			time.Sleep(120 * time.Second)
			return
		}
	}
	if serveBoundaryFixture() {
		return
	}
	registry := pluginserver.NewRegistry()
	registry.Register("storage", coreplugin.ExecutionCredentialMethod, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		req, err := coreplugin.DecodeExecutionCredentialRequest(raw)
		if err != nil {
			return nil, err
		}
		switch req.ScopeID {
		case "missing-method":
			return pluginserver.NewRegistry().HandleRequest(ctx, "fixture", "storage", coreplugin.ExecutionCredentialMethod, raw)
		case "legacy-missing":
			return nil, &coreplugin.ProtocolError{Code: "METHOD_NOT_FOUND", Message: "missing"}
		case "resource-missing":
			return nil, &coreplugin.ProtocolError{Code: "NOT_FOUND", Message: "scope unavailable", Details: map[string]any{"error_kind": "scope_missing"}}
		case "hold":
			if err := writeIssuanceReady(); err != nil {
				return nil, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(120 * time.Second):
				return nil, context.DeadlineExceeded
			}
		}
		return coreplugin.EncodeExecutionCredentialResponse(coreplugin.ExecutionCredentialResponse{Version: 1, ScopeID: req.ScopeID, SubjectID: req.SubjectID, ExpiresAt: time.Now().UTC().Add(time.Duration(req.TTLSeconds) * time.Second).Truncate(time.Second), Token: token}, req, time.Now())
	})
	registry.Register("tools", "handle", func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		var params struct {
			Tool      string `json:"tool"`
			Arguments struct {
				Action string `json:"action"`
			} `json:"arguments"`
		}
		if json.Unmarshal(raw, &params) != nil || params.Tool != "tasks" || params.Arguments.Action != "claim" {
			return nil, &coreplugin.ProtocolError{Code: "INVALID_PARAMS", Message: "expected fixture claim"}
		}
		// Selecting a task token precedes all profile/session work. This fixture has
		// no profile loader; real providers prove that obligation in their own tests.
		inherited, present := os.LookupEnv(coreplugin.TaskTokenEnvKey)
		if present {
			if err := coreplugin.ValidateTaskToken(inherited, "environment"); err != nil {
				return nil, err
			}
			if inherited != token {
				return nil, &coreplugin.ProtocolError{Code: "UNAUTHORIZED", Message: "fixture credential refused"}
			}
		}
		return json.Marshal(map[string]any{"claimed": true, "token_present": present})
	})
	if err := pluginserver.NewServer("credential-fixture", "1.0.0", []string{"storage", "tools"}, registry).Serve(context.Background(), os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
}

func writeIssuanceReady() error {
	project := filepath.Clean(os.Getenv("WEFT_PROJECT_ROOT"))
	if !filepath.IsAbs(project) {
		return fmt.Errorf("fixture project root must be absolute")
	}
	return writeExecutionEvidence(project, "issuance-ready", []byte("ready"))
}

// The optional callback lets publication tests pause at the create/write boundary.
func writeExecutionEvidence(project, name string, data []byte, beforeWrite ...func()) error {
	file, err := os.CreateTemp(project, "."+name+"-*")
	if err != nil {
		return err
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	if len(beforeWrite) > 0 && beforeWrite[0] != nil {
		beforeWrite[0]()
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(project, name))
}
