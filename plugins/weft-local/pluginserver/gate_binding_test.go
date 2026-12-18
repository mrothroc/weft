package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func bindingRegistry(t *testing.T) (*Registry, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix executable permissions")
	}
	project, root := t.TempDir(), t.TempDir()
	project, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(gateScriptRootEnv, root)
	p, err := weftlocal.New("", weftlocal.WithProjectRoot(project))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r := NewRegistry()
	RegisterGateHandlers(r, p)
	return r, project, filepath.Join(root, "check")
}

func validateFixture(ctx context.Context, r *Registry, options string) error {
	raw, err := r.HandleRequest(ctx, "probe", "gates", "validate_binding", json.RawMessage(`{"gate_name":"script_runner","options":`+options+"}"))
	if err != nil {
		return err
	}
	var reply struct {
		Gate  string `json:"gate_name"`
		Valid bool
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Gate != "script_runner" || !reply.Valid {
		return fmt.Errorf("bad reply %s", raw)
	}
	return nil
}

func boundEvaluate(ctx context.Context, r *Registry, project string) (json.RawMessage, error) {
	evidence := fmt.Sprintf(`{"root":%q,"task_id":"t","binding":{"index":3,"from":"a","to":"b","gate":"script_runner","options":{"script_path":"check","args":["","a b","$x"]}}}`, project)
	params, _ := json.Marshal(gateEvaluateParams{GateName: "script_runner", EvidenceJSON: evidence})
	return r.HandleRequest(ctx, "probe", "gates", "evaluate", params)
}

func TestValidateBindingStdio(t *testing.T) {
	r, _, path := bindingRegistry(t)
	if err := execproc.WriteExecutable(path, []byte("#!/bin/sh\ntouch ran\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"check", path} {
		if err := validateFixture(t.Context(), r, fmt.Sprintf(`{"script_path":%q,"args":["","one argument"]}`, p)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "ran")); !os.IsNotExist(err) {
		t.Fatal("validation launched script")
	}
	if err := os.Symlink(path, path+"-link"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`"args":[]`,
		`"protocol":"reviewer-v1"`,
		`"script_path":"check","protocol":"jsonl"`,
		`"script_path":"check","args":null`,
		`"script_path":"check","args":[null]`,
		`"script_path":"check","args":[1]`,
		`"script_path":"check","args":["\u0000"]`,
		`"script_path":null`,
		`"script_path":" "`,
		`"script_path":"check-link"`,
		`"script_path":"."`,
		`"script_path":"missing"`,
		`"script_path":"../check"`,
		`"script_path":"/bin/sh"`,
		`"script_path":"check","script_path":"check"`,
	} {
		err := validateFixture(t.Context(), r, "{"+bad+"}")
		if err == nil || strings.Contains(bad, "protocol") && !strings.Contains(err.Error(), `unknown binding option "protocol"`) {
			t.Errorf("options %s: %v", bad, err)
		}
	}
	for _, mode := range []os.FileMode{0600, 0777, 0601} {
		if mode == 0601 && os.Getuid() == 0 {
			continue
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if err := validateFixture(t.Context(), r, `{"script_path":"check"}`); err == nil {
			t.Errorf("accepted %o", mode)
		}
	}
	t.Setenv(gateScriptRootEnv, "")
	if err := validateFixture(t.Context(), r, `{"script_path":"check"}`); err == nil || !strings.Contains(err.Error(), gateScriptRootEnv) {
		t.Fatal(err)
	}
}

func TestBoundScriptLaunchRechecks(t *testing.T) {
	r, project, path := bindingRegistry(t)
	if err := execproc.WriteExecutable(path, []byte("#!/bin/sh\ntouch ran\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := validateFixture(t.Context(), r, `{"script_path":"check"}`); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := boundEvaluate(t.Context(), r, project); err == nil || !strings.Contains(err.Error(), "gate_bindings[3]") || !strings.Contains(err.Error(), "not executable") {
		t.Fatalf("launch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "ran")); !os.IsNotExist(err) {
		t.Fatal("script ran")
	}
}

func TestBoundScriptJSONLines(t *testing.T) {
	r, project, path := bindingRegistry(t)
	t.Setenv("WEFT_PRIVATE_SENTINEL", "hidden")
	for _, key := range coreplugin.LeaseRootEnvKeys {
		t.Setenv(key, "secret")
	}
	for _, bad := range []string{
		`{"root":"/ws","binding":null}`,
		`{"root":"/ws","binding":{"from":"a","to":"b","gate":"script_runner","options":{"script_path":"check"}}}`,
		`{"root":"/ws","binding":{"index":1,"from":"a","to":"b","gate":"other","options":{"script_path":"check"}}}`,
		`{"root":"/ws","binding":{"index":1,"from":"a","to":"b","gate":"script_runner","options":null}}`,
		`{"root":"/ws","script_path":"check","binding":{"index":1,"from":"a","to":"b","gate":"script_runner","options":{"script_path":"check"}}}`,
	} {
		if err := validateGateEvidence("script_runner", []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	lines, err := parseScriptFindings([]byte(`{"severity":"HIGH","message":"a \"quote\"\nnext"}`), true)
	if err != nil || len(lines) != 1 || lines[0].Description != "a \"quote\"\nnext" {
		t.Fatalf("escaping: %+v %v", lines, err)
	}

	for _, tc := range []struct{ body, kind string }{
		{`exit 0`, ""}, {`echo '{"severity":"HIGH","message":"unchecked error"}'; exit 1`, "script_finding"},
		{`echo '{"severity":"HIGH","type":"full","description":"issue"}'`, "full"},
		{`echo '{"severity":"HIGH","message":" "}'`, "script_output_invalid"},
		{`echo '{"severity":"HIGH","message":"x","type":"full"}'`, "script_output_invalid"},
		{`echo '{"severity":"BAD","message":"x"}'`, "script_output_invalid"},
		{`echo '{"severity":"HIGH","message":"x","Message":"y"}'`, "script_output_invalid"},
		{`head -c 1100000 /dev/zero`, "script_output_truncated"}, {`exit 2`, "script_failure"},
	} {
		body := fmt.Sprintf(`#!/bin/sh
set -eu
test "$WEFT_GATE_WORKSPACE" = %q
test "$#" = 3 && test -z "$1" && test "$2" = 'a b' && test "$3" = '$x' || exit 9
if env | grep -Eq '^(WEFT_PRIVATE_SENTINEL|WEFT_LEASE_ROOT_)'; then exit 8; fi
%s
`, project, tc.body)
		if err := execproc.WriteExecutable(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		raw, err := boundEvaluate(t.Context(), r, project)
		var reply struct {
			Passed     bool
			Violations []struct{ Type, Severity, Description string }
		}
		if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Passed != (tc.kind == "") || tc.kind != "" && (len(reply.Violations) != 1 || reply.Violations[0].Type != tc.kind) {
			t.Fatalf("%s: %s %v", tc.body, raw, err)
		}
		if tc.kind == "script_finding" && (reply.Violations[0].Severity != "HIGH" || reply.Violations[0].Description != "unchecked error") {
			t.Fatal(string(raw))
		}
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if result, err := boundEvaluate(cancelled, r, project); err == nil && !strings.Contains(string(result), `"severity":"CRITICAL"`) {
		t.Fatalf("cancelled evaluation succeeded: %s", result)
	}
	if _, err := boundEvaluate(t.Context(), r, t.TempDir()); err == nil {
		t.Fatal("admitted foreign workspace")
	}
}

// The first two checks succeed. A script-created marker withdraws authority
// so even a successful exit cannot be reported as a pass.
type bindingAuthority struct {
	marker string
	done   chan struct{}
}

func (a bindingAuthority) LeaseRootValidity() (time.Duration, <-chan struct{}, error) {
	if _, err := os.Stat(a.marker); err == nil {
		return 0, a.done, coreplugin.ErrLeaseRootRevoked
	}
	return time.Minute, a.done, nil
}

func TestBoundScriptPermitLoss(t *testing.T) {
	registry, err := plugin.NewLeaseRootRegistry()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(registry.Close)
	boot, err := registry.Bootstrap("fixture")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range boot.Environment() {
		t.Setenv(k, v)
	}
	r, _, path := bindingRegistry(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	authority := bindingAuthority{filepath.Join(root, "revoked"), make(chan struct{})}
	value, release, err := registry.RegisterLeaseRoot(t.Context(), root, authority, coreplugin.LeaseRootCorrelation{RunID: "run", ExecutionID: "exec", TaskID: "t"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	value.Audience = boot.Audience
	ctx := coreplugin.WithLeaseRootContext(t.Context(), &value)
	if err := execproc.WriteExecutable(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if raw, err := boundEvaluate(ctx, r, root); err != nil || !strings.Contains(string(raw), `"passed":true`) {
		t.Fatalf("positive control %s %v", raw, err)
	}
	if err := execproc.WriteExecutable(path, []byte("#!/bin/sh\ntouch \"$WEFT_GATE_WORKSPACE/revoked\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if raw, err := boundEvaluate(ctx, r, root); err == nil || !strings.Contains(err.Error(), "gate_bindings[3]") {
		t.Fatalf("lost permit: %s %v", raw, err)
	}
	if _, err := os.Stat(authority.marker); err != nil {
		t.Fatal(err)
	}
}

func TestValidateVerificationBudgetAtLoad(t *testing.T) {
	r, root, _ := bindingRegistry(t)
	dir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"21m", "15m"} {
		if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(`process: {name: fixture}
initial: ready
states:
  - {name: ready}
  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: ready, to: [done]}
`+"verification: {test_timeout: "+d+"}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		reply, err := r.HandleRequest(t.Context(), "probe", "gates", "validate_binding", json.RawMessage(`{"gate_name":"verification","evaluation_timeout":"75m"}`))
		if d == "21m" {
			if err == nil || !strings.Contains(err.Error(), "21m") || !strings.Contains(err.Error(), "20m") {
				t.Fatalf("refusal: %v", err)
			}
		} else if err != nil || !strings.Contains(string(reply), `"valid":true`) {
			t.Fatalf("preflight: %s %v", reply, err)
		}
	}
}
