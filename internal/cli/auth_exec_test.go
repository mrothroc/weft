package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

type executionCredentialTestRouter struct {
	err      error
	response *plugin.Response
	calls    int
}

func (r *executionCredentialTestRouter) RouteComponent(ctx context.Context, component string, req *plugin.Request) (*plugin.Response, error) {
	r.calls++
	if component != "storage" || req.Method != coreplugin.ExecutionCredentialMethod {
		return nil, errors.New("wrong route")
	}
	if _, err := coreplugin.DecodeExecutionCredentialRequest(req.Params); err != nil {
		return nil, err
	}
	return r.response, r.err
}

func TestExecutionCredentialRefusals(t *testing.T) {
	t.Parallel()
	// The operation below consumes only its explicit request/router or environment slice. No HOME/runtime read occurs.
	req := coreplugin.ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	binding := plugin.ComponentBinding{Owner: "fixture", Component: "storage", TransportKind: "stdio", Capabilities: []plugin.CapabilityDecl{{Name: coreplugin.ExecutionCredentialCapability}}}
	for _, tc := range []struct {
		name    string
		cause   *plugin.ProtocolError
		missing bool
	}{
		{"legacy", &plugin.ProtocolError{Code: "METHOD_NOT_FOUND"}, true},
		{"dispatcher", &plugin.ProtocolError{Code: "NOT_FOUND", Details: map[string]any{"error_kind": "method_not_found"}}, true},
		{"resource", &plugin.ProtocolError{Code: "NOT_FOUND", Details: map[string]any{"error_kind": "scope_missing"}}, false},
		{"plain", &plugin.ProtocolError{Code: "NOT_FOUND"}, false},
		{"unauthorized", &plugin.ProtocolError{Code: "UNAUTHORIZED"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := &executionCredentialTestRouter{err: tc.cause}
			_, err := requestExecutionCredential(context.Background(), router, binding, req)
			var pe *plugin.ProtocolError
			if !errors.As(err, &pe) {
				t.Fatalf("untyped refusal %v", err)
			}
			if tc.missing {
				if pe.Code != "CAPABILITY_UNAVAILABLE" || pe.Details["missing_capability"] != coreplugin.ExecutionCredentialCapability {
					t.Fatal(pe)
				}
			} else if pe.Code != tc.cause.Code {
				t.Fatal(pe)
			}
		})
	}
	for _, b := range []plugin.ComponentBinding{{}, {Owner: "fixture", TransportKind: "stdio"}, {Owner: "fixture", TransportKind: "http", Capabilities: binding.Capabilities}} {
		router := &executionCredentialTestRouter{}
		if _, err := requestExecutionCredential(context.Background(), router, b, req); err == nil || router.calls != 0 {
			t.Fatalf("must refuse before dispatch: %v", err)
		}
	}
}

func TestExecutionCredentialChildEnvironment(t *testing.T) {
	t.Parallel()
	// The operation below consumes only its explicit request/router or environment slice. No HOME/runtime read occurs.
	env := executionCredentialChildEnv([]string{"PATH=/bin", "WEFT_API_TOKEN=operator-secret", "WEFT_TASK_TOKEN=old-task-token", "WEFT_WORKER_CREDENTIAL=worker-secret", "OTHER=ok"}, "new-task-token")
	joined := strings.Join(env, "\n")
	for _, secret := range []string{"operator-secret", "old-task-token", "worker-secret"} {
		if strings.Contains(joined, secret) {
			t.Fatal("inherited credential retained")
		}
	}
	if strings.Count(joined, "WEFT_TASK_TOKEN=") != 1 || !strings.Contains(joined, "WEFT_TASK_TOKEN=new-task-token") {
		t.Fatal("task environment incorrect")
	}
}

func TestExecutionCredentialWithoutProjectLeavesStoresAbsent(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "bundles"))
	setExecutionCredentialRuntime(t)
	t.Chdir(cwd)
	inputs := newInvocation().inputs
	inputs.WorkingDirErr = errors.New("project location unavailable")
	req := coreplugin.ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	_, err := issueExecutionCredential(t.Context(), req, inputs)
	var refusal *plugin.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "CAPABILITY_UNAVAILABLE" {
		t.Fatalf("expected the missing capability refusal, got %v", err)
	}
	for _, path := range []string{filepath.Join(home, ".weft"), filepath.Join(cwd, ".weft"), filepath.Join(home, "bundles")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected projectless path %s: %v", path, err)
		}
	}
}

func TestAuthExecOutputAndChild(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setExecutionCredentialRuntime(t)
	req := coreplugin.ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	grant := coreplugin.ExecutionCredentialResponse{Version: 1, ScopeID: "scope", SubjectID: "subject", Token: "synthetic-issued-token", ExpiresAt: time.Now().UTC().Add(time.Hour)}
	var out, stderr bytes.Buffer
	command := newAuthExecCommand(func(context.Context, coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
		return grant, nil
	}, newInvocation().inputs)
	command.SetOut(&out)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--scope-id", req.ScopeID, "--subject-id", req.SubjectID, "--", "/bin/sh", "-c", `test -n "$WEFT_TASK_TOKEN" && printf child-ok`})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "child-ok" || stderr.Len() != 0 {
		t.Fatalf("unexpected output: %q %q", out.String(), stderr.String())
	}
	command = newAuthExecCommand(func(context.Context, coreplugin.ExecutionCredentialRequest) (coreplugin.ExecutionCredentialResponse, error) {
		return coreplugin.ExecutionCredentialResponse{}, plugin.MissingCapability(coreplugin.ExecutionCredentialCapability, "not provided")
	}, newInvocation().inputs)
	stderr.Reset()
	command.SetErr(&stderr)
	command.SetArgs([]string{"--scope-id", "scope", "--subject-id", "subject", "--", "/bin/false"})
	err := command.Execute()
	var pe *plugin.ProtocolError
	if !errors.As(err, &pe) || commandExitCode(err) != 1 {
		t.Fatalf("expected typed refusal %v", err)
	}
	var envelope plugin.ProtocolError
	if json.Unmarshal(stderr.Bytes(), &envelope) != nil || envelope.Code != "CAPABILITY_UNAVAILABLE" {
		t.Fatalf("missing envelope %s", stderr.String())
	}
}
