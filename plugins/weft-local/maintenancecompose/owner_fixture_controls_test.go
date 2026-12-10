package maintenancecompose_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func fixtureRequest(t *testing.T) fixtureBootstrapRequest {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	return fixtureBootstrapRequest{Version: 1, DBPath: filepath.Join(root, "provider", "sdlc.db"), ProjectRoot: root, WorkerID: "fixture"}
}
func TestM0OwnerFixtureGate(t *testing.T) {
	for _, v := range []struct {
		args   []string
		marker string
		want   bool
	}{
		{[]string{"test", "-test.run=" + fixtureSelector}, "1", true},
		{[]string{"test", "-test.run=" + fixtureSelector}, "", false},
		{[]string{"test", "-test.run=" + fixtureSelector}, "0", false},
		{[]string{"test", "-test.run=Other"}, "1", false},
		{[]string{"test", fixtureSelector}, "1", false},
	} {
		if fixtureEnabled(v.args, v.marker) != v.want {
			t.Fatal("owner helper mode gate bypass", v)
		}
	}
}
func TestM0OwnerFixtureBootstrap(t *testing.T) {
	q := fixtureRequest(t)
	result, err := fixtureBootstrap(t.Context(), q)
	if err != nil {
		t.Fatal("owner bootstrap failed", err)
	}
	if result.Version != 1 || !result.TerminalClosed || result.Namespace == "" || result.BuildProbe != fixtureBuildProbe || result.BuildSettings["GoVersion"] == "" {
		t.Fatal("owner bootstrap terminal acknowledgement invalid", result)
	}
	plugin, err := weftlocal.New(q.DBPath, weftlocal.WithProjectRoot(q.ProjectRoot))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := plugin.Close(); e != nil {
			t.Error(e)
		}
	}()
	leaser, err := plugin.DaemonCapabilities().NewTaskLeaser(q.WorkerID, q.ProjectRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	namespace, err := leaser.DedupNamespaceID(t.Context())
	if err != nil || namespace != result.Namespace {
		t.Fatal("owner bootstrap lineage changed", namespace, result.Namespace, err)
	}
}
func TestM0OwnerFixtureMissingProjectMetadata(t *testing.T) {
	q := fixtureRequest(t)
	if err := os.Remove(filepath.Join(q.ProjectRoot, ".weft")); err != nil {
		t.Fatal(err)
	}
	_, err := fixtureBootstrap(t.Context(), q)
	if err == nil || !strings.Contains(err.Error(), "owner fixture project metadata missing") {
		t.Fatal("missing project metadata admitted", err)
	}
	for _, p := range []string{q.DBPath, filepath.Join(q.ProjectRoot, ".weft")} {
		if _, e := os.Stat(p); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("missing project metadata created state", p, e)
		}
	}
}
func TestM0OwnerFixtureServeRejectsBootstrap(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	q := fixtureRequest(t)
	result, err := fixtureBootstrap(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := sqliteguard.FileIdentity(q.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(map[string]any{"version": 2, "purpose": "ownership-transfer", "migration_id": "query-fixture", "source_fingerprint": "", "mapping_digest": "", "mappings": []any{map[string]any{"source_identity": identity, "source_root": q.ProjectRoot, "destination_namespace": result.Namespace, "destination_root": q.ProjectRoot, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}}})
	if err != nil {
		t.Fatal(err)
	}
	payload := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: plan, Digest: public.MaintenanceBytesDigest(plan)}
	cfg := fixtureConfig{Version: 1, Mode: "serve", DBPath: q.DBPath, ProjectRoot: q.ProjectRoot, Namespace: result.Namespace, Plan: payload}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	input, write := io.Pipe()
	read, output := io.Pipe()
	done := make(chan error, 1)
	go func() {
		e := fixtureRun(ctx, input, output, string(raw))
		_ = output.CloseWithError(e)
		_ = input.Close()
		done <- e
	}()
	defer func() {
		_ = write.Close()
		if e := <-done; e != nil {
			t.Error("owner helper server did not join", e)
		}
		_ = read.Close()
		cancel()
	}()
	writer := transport.NewWriter(write)
	reader := transport.NewReader(read)
	if err = writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion, Capabilities: map[string]bool{}}); err != nil {
		t.Fatal(err)
	}
	frame, err := reader.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var ready transport.InitResponse
	if err = json.Unmarshal(frame, &ready); err != nil || ready.Type != transport.TypeInitResponse {
		t.Fatal("owner helper readiness changed", ready, err)
	}
	for _, method := range []string{"bootstrap", "unknown"} {
		request := transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: method, RequestID: method, Params: json.RawMessage(`{"version":-1}`)}
		if err = writer.WriteFrame(request); err != nil {
			t.Fatal(err)
		}
		frame, err = reader.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		var response transport.Response
		if err = json.Unmarshal(frame, &response); err != nil {
			t.Fatal(err)
		}
		if response.Type != transport.TypeResponse || response.RequestID != method || response.Error == nil || response.Error.Code != "NOT_FOUND" || response.Error.Details["error_kind"] != "method_not_found" || response.Error.Details["method"] != method || response.Error.Details["component"] != "fixture" {
			t.Fatal("serve mode must reject bootstrap as unknown method", response)
		}
	}
	request := public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "provider", StoreID: result.Namespace, Root: q.ProjectRoot}, Plan: public.MaintenancePlanRef{PlanID: "query-fixture", Digest: payload.Digest, ManifestDigest: public.MaintenanceBytesDigest(nil)}, SessionID: "query-fixture", Epoch: "0", PrincipalID: fmt.Sprintf("uid:%d", os.Geteuid())}, Payload: payload, Prepare: true, Limit: 64, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	params, err := public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, request)
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: public.MethodMaintenanceSessionState, Params: params, RequestID: "real-owner"}); err != nil {
		t.Fatal(err)
	}
	frame, err = reader.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	if response.RequestID != "real-owner" || response.Error != nil {
		t.Fatal("serve mode did not reach real owner", response.Error)
	}
	prepared, err := public.DecodeMaintenanceResponse(public.MethodMaintenanceSessionState, request, response.Result)
	if err != nil || len(prepared.Sources) != 1 {
		t.Fatal("serve mode did not reach real owner", prepared, err)
	}

}
func TestM0OwnerFixtureBootstrapProtocol(t *testing.T) {
	q := fixtureRequest(t)
	raw, err := json.Marshal(fixtureConfig{Version: 1, Mode: "bootstrap"})
	if err != nil {
		t.Fatal(err)
	}
	params, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var input, output bytes.Buffer
	if err = transport.NewWriter(&input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: "bootstrap-control", Params: params}); err != nil {
		t.Fatal(err)
	}
	if err = fixtureRun(t.Context(), &input, &output, string(raw)); err != nil {
		t.Fatal("owner bootstrap protocol failed", err)
	}
	frame, err := transport.NewReader(&output).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	var result fixtureBootstrapResult
	if err = json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if response.RequestID != "bootstrap-control" || response.Error != nil || !result.TerminalClosed || result.Namespace == "" {
		t.Fatal("owner bootstrap frame binding changed", response, result)
	}
}

func TestM0OwnerFixtureChildEntryOrder(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("helper source unavailable")
	}
	source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(file), "owner_fixture_test.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "TestMain" {
			continue
		}
		first, ok := fn.Body.List[0].(*ast.IfStmt)
		if !ok {
			t.Fatal("owner helper child detection must precede setup")
		}
		call, ok := first.Cond.(*ast.CallExpr)
		if !ok {
			t.Fatal("owner helper child detection must precede setup")
		}
		name, ok := call.Fun.(*ast.Ident)
		if !ok || name.Name != "fixtureEnabled" {
			t.Fatal("owner helper child detection must precede setup")
		}
		return
	}
	t.Fatal("owner helper child detection must precede setup")
}
func TestM0OwnerFixtureChildRoundTrip(t *testing.T) {
	q := fixtureRequest(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(fixtureConfig{Version: 1, Mode: "bootstrap"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run="+fixtureSelector)
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), fixtureMarker+"=1", fixtureConfigEnv+"="+string(raw))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		t.Fatal(err)
	}
	cleanup := sync.OnceValue(func() error { _ = input.Close(); return cmd.Wait() })
	t.Cleanup(func() {
		cancel()
		if e := cleanup(); e != nil {
			t.Error("owner helper child failed to join", e, stderr.String())
		}
	})
	params, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	if err = transport.NewWriter(input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: "child", Params: params}); err != nil {
		t.Fatal(err)
	}
	frame, err := transport.NewReader(output).ReadFrame()
	if err != nil {
		t.Fatal("owner helper child frame unavailable", err)
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	var result fixtureBootstrapResult
	if err = json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if response.RequestID != "child" || response.Type != transport.TypeResponse || response.Error != nil || !result.TerminalClosed || result.Namespace == "" {
		t.Fatal("owner helper child protocol invalid", response, result)
	}
	if err = cleanup(); err != nil {
		t.Fatal("owner helper child failed to join", err, stderr.String())
	}
	if cmd.ProcessState == nil || !cmd.ProcessState.Success() {
		t.Fatal("owner helper child was not reaped")
	}
}

func TestM0OwnerFixtureChildIsolation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run="+fixtureSelector)
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), fixtureMarker+"=1", "GO_WEFT_TEST_ISOLATED=0", "HOME="+filepath.Join(t.TempDir(), "absent"))
	out, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 1 || !strings.Contains(string(out), "owner helper requires isolated parent") {
		t.Fatal("unisolated owner helper admitted", err, string(out))
	}
}

func TestM0OwnerFixtureObservationComposition(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("helper source unavailable")
	}
	source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(file), "owner_fixture_test.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	observed := false
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Name.Name == "HandleRequest" {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						calls[sel.Sel.Name]++
					}
				}
				return true
			})
		}
		if fn.Name.Name == "fixtureRun" {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.CompositeLit); ok {
					if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "fixtureObservedDispatcher" {
						observed = true
					}
				}
				return true
			})
		}
	}
	if !observed || calls["HandleRequest"] != 1 || calls["DecodeMaintenanceParams"] != 1 || calls["DecodeMaintenanceResponse"] != 1 {
		t.Fatal("owner helper persistence observation bypassed real dispatch")
	}
}

func TestM0OwnerFixtureAckLifecycle(t *testing.T) {
	const bootstrapID = "ack"
	for _, fault := range []string{"", "withhold-init-ack", "withhold-bootstrap-ack", "malformed-init-ack", "malformed-bootstrap-ack"} {
		t.Run(fault, func(t *testing.T) {
			q := fixtureRequest(t)
			mode := "bootstrap"
			if strings.Contains(fault, "init") {
				mode = "serve"
			}
			config := map[string]any{"version": 1, "mode": mode}
			if fault != "" {
				config["fault"] = fault
			}
			cfg, err := json.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			var input, output, diagnostic bytes.Buffer
			prior := fixtureFaultOutput
			fixtureFaultOutput = &diagnostic
			defer func() { fixtureFaultOutput = prior }()
			params, err := json.Marshal(q)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "serve" {
				err = transport.NewWriter(&input).WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion})
			} else {
				err = transport.NewWriter(&input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: bootstrapID, Params: params})
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if strings.HasPrefix(fault, "withhold") {
				cancel()
			}
			err = fixtureRun(ctx, &input, &output, string(cfg))
			if strings.HasPrefix(fault, "withhold") {
				if !errors.Is(err, context.Canceled) || !strings.Contains(diagnostic.String(), "OWNER_FIXTURE_FAULT_READY fault="+fault) {
					t.Fatal("owner helper fault acknowledgement bypassed", err, diagnostic.String())
				}
				return
			}
			if err != nil {
				t.Fatal("owner helper fault acknowledgement bypassed", err)
			}
			frame, err := transport.NewReader(&output).ReadFrame()
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Type      string `json:"type"`
				RequestID string `json:"request_id"`
			}
			if err = json.Unmarshal(frame, &envelope); err != nil {
				t.Fatal(err)
			}
			if mode == "bootstrap" && envelope.RequestID != bootstrapID {
				t.Fatal("bootstrap acknowledgement lost request correlation", envelope)
			}
			if fault == "" {
				if envelope.Type != transport.TypeResponse {
					t.Fatal("owner helper available acknowledgement failed")
				}
			} else if envelope.Type != "malformed-ack" {
				t.Fatal("owner helper malformed acknowledgement admitted", envelope)
			}
		})
	}
}
