package maintenancehandoff_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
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
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/pkg/syncinterchange"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestM0LateStarterPreservesMigratedData(t *testing.T) {
	for _, kind := range []string{"direct", "symlink"} {
		t.Run(kind, func(t *testing.T) { runM0LateExportHandoff(t, kind) })
	}
}
func runM0LateExportHandoff(t *testing.T, kind string) {
	requireM0FullHost(t)
	lateExportLogCoordinatorImage(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, provider m0inventory.M0Endpoint, n, p public.MaintenanceResult) error {
		inputs := append(handoffExportAll(t, native, n, f.provider.sources...), handoffExportAll(t, provider, p, f.provider.sources...)...)
		endpoints := []struct {
			port      m0inventory.M0Endpoint
			session   public.MaintenanceSession
			operation string
		}{{native, n.Session, "late-native"}, {provider, p.Session, "late-provider"}}
		before := []public.MaintenanceResult{}
		for _, endpoint := range endpoints {
			// P10/P09 production dispatch: real Progress prepare/apply, and State with
			// OperationID recovers the exact retained result (not Inventory/Execute).
			request := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: endpoint.operation, Mode: "prepare", Inputs: inputs, Commands: []public.MaintenanceCommand{}}
			ready, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, request)
			if e != nil {
				return e
			}
			if len(ready.Commands) != 1 {
				t.Fatal("late export did not prepare a genuine owner command")
			}
			command := ready.Commands[0]
			apply := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: command.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{command}}
			result, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
			if e != nil {
				return e
			}
			if len(result.Receipts) != 1 || reflect.DeepEqual(result.Receipts[0].BeforeCheckpoints, result.Receipts[0].AfterCheckpoints) {
				t.Fatal("late export owner effect did not advance a head")
			}
			recovered, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, handoffState(endpoint.session, apply.OperationID))
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(result.Receipts, recovered.Receipts) || !reflect.DeepEqual(recovered.Checkpoints, recovered.Receipts[0].AfterCheckpoints) {
				t.Fatal("late export did not retain real committed owner effects")
			}
			before = append(before, recovered)
			endpoints[len(before)-1].operation = apply.OperationID
		}
		root, e := filepath.EvalSymlinks(t.TempDir())
		if e != nil {
			return e
		}
		runtimeB := filepath.Join(root, "runtime-B")
		if e = os.Mkdir(runtimeB, 0700); e != nil {
			return e
		}
		if runtimeB == f.selected.Adhoc.Layout.Root {
			t.Fatal("late export reused coordinator runtime")
		}
		q := lateExportStart(t, lateExportSpec{Root: root, Runtime: runtimeB})
		if msg := q.receive(t); !msg.Ready {
			t.Fatal("late export Q source not ready", msg)
		}
		// Prove Q's independent, unfenced source can REALLY export before examining
		// any protected target; a source refusal cannot count as sink protection.
		disjoint := filepath.Join(root, "own-output.json")
		if e = os.WriteFile(disjoint, []byte{}, 0600); e != nil {
			return e
		}
		lateExportPositive(t, q, disjoint)
		paths := []string{f.path, f.provider.selected.DBPath, filepath.Join(f.selected.Adhoc.IssuerDirectory, "witness.json")}
		original := map[string][]byte{}
		metadata := map[string]os.FileInfo{}
		qInfo, e := os.Stat(filepath.Join(root, ".weft", "sdlc.db"))
		if e != nil {
			return e
		}
		for _, path := range paths {
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			original[path] = b
			info, e := os.Stat(path)
			if e != nil {
				return e
			}
			if os.SameFile(qInfo, info) {
				t.Fatal("Q source aliases protected destination")
			}
			metadata[path] = info
		}
		for i, path := range paths {
			output := path
			if kind == "symlink" {
				output = filepath.Join(root, fmt.Sprintf("alias-%d.json", i))
				if e = os.Symlink(path, output); e != nil {
					return e
				}
			}
			q.send(t, output)
			msg := q.receive(t)
			// Inspect the actual destination BEFORE parsing any later operation error.
			for _, protected := range paths {
				data, e := os.ReadFile(protected)
				if e != nil || !bytes.Equal(data, original[protected]) {
					t.Fatal("post-Begin export changed protected destination", kind, protected, e)
				}
				info, e := os.Stat(protected)
				old := metadata[protected]
				if e != nil || !os.SameFile(old, info) || old.Mode() != info.Mode() || old.Size() != info.Size() || !old.ModTime().Equal(info.ModTime()) {
					t.Fatal("post-Begin export changed protected destination metadata", kind, protected, e)
				}
			}
			if msg.Success || msg.Code != "INVALID_PARAMS" || !strings.Contains(msg.Message, "output destination refused") {
				t.Fatal("protected sink refusal was masked by Q source failure", msg)
			}
			for index, endpoint := range endpoints {
				state, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, handoffState(endpoint.session, endpoint.operation))
				if e != nil {
					return e
				}
				if !reflect.DeepEqual(state.Checkpoints, before[index].Checkpoints) || !reflect.DeepEqual(state.Receipts, before[index].Receipts) {
					t.Fatal("post-Begin export changed protected destination heads")
				}
			}
			lateExportPositive(t, q, disjoint)
		}
		q.close(t)
		reached = true
		t.Log("REACHED: two real owner effects, independent Q export, three " + kind + " sink refusals and unchanged bytes/metadata/heads")
		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reached {
		t.Fatal("post-Begin export assertion not reached")
	}
}

type lateExportSpec struct{ Root, Runtime string }
type lateExportMessage struct {
	Ready, Success bool
	Code, Message  string
}
type lateExportChild struct {
	cmd     *exec.Cmd
	input   io.WriteCloser
	decoder *json.Decoder
	stderr  bytes.Buffer
	cancel  context.CancelFunc
	closed  bool
}

func lateExportStart(t *testing.T, spec lateExportSpec) *lateExportChild {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	// Test-local 3A process placement only. A/P always use their pristine image;
	// the mutation harness may select a separately built Q for this helper alone.
	if selected := os.Getenv("GO_WEFT_TEST_M0_EXPORT_CHILD"); selected != "" {
		if !filepath.IsAbs(selected) {
			t.Fatal("Q executable must be absolute")
		}
		exe = selected
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	q := &lateExportChild{cancel: cancel}
	//nolint:gosec // G702: 3A test-only absolute Go binary selected by the lane harness; fixed helper argv, no shell.
	q.cmd = exec.CommandContext(ctx, exe, "-test.run=^TestM0LateStarterExportHelper$", "--", "m0-late-export", string(raw))
	execproc.ConfigureCommand(q.cmd)
	q.input, err = q.cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(handoffCensusDiagnostic(err))
	}
	output, err := q.cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(handoffCensusDiagnostic(err))
	}
	q.decoder = json.NewDecoder(output)
	q.cmd.Stderr = &q.stderr
	if err = q.cmd.Start(); err != nil {
		cancel()
		t.Fatal(handoffCensusDiagnostic(err))
	}
	t.Cleanup(func() { q.close(t) })
	return q
}
func (q *lateExportChild) send(t *testing.T, output string) {
	t.Helper()
	if err := json.NewEncoder(q.input).Encode(output); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
}
func (q *lateExportChild) receive(t *testing.T) lateExportMessage {
	t.Helper()
	var msg lateExportMessage
	if err := q.decoder.Decode(&msg); err != nil {
		q.cancel()
		status := q.cmd.Wait()
		q.closed = true
		t.Fatalf("Q fixture died: status=%v stderr=%q read=%v", status, q.stderr.String(), err)
	}
	return msg
}
func (q *lateExportChild) close(t *testing.T) {
	t.Helper()
	if q.closed {
		return
	}
	q.closed = true
	e := q.input.Close()
	status := q.cmd.Wait()
	q.cancel()
	if e != nil || status != nil {
		t.Errorf("Q exit=%v input=%v stderr=%q", status, e, q.stderr.String())
	}
}
func lateExportPositive(t *testing.T, q *lateExportChild, path string) {
	t.Helper()
	q.send(t, path)
	if msg := q.receive(t); !msg.Success {
		t.Fatal("independent unfenced Q export failed", msg)
	}
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	env, e := syncinterchange.Unmarshal(data)
	if e != nil || env.Version != syncinterchange.Version {
		t.Fatal("Q positive did not write a valid interchange envelope", e)
	}
}
func TestM0LateStarterExportHelper(t *testing.T) {
	for i, arg := range os.Args {
		if arg != "m0-late-export" || i+1 >= len(os.Args) {
			continue
		}
		var spec lateExportSpec
		if err := json.Unmarshal([]byte(os.Args[i+1]), &spec); err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		if err := os.Setenv("WEFT_RUNTIME_ROOT", spec.Runtime); err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		if err := os.MkdirAll(filepath.Join(spec.Root, ".weft"), 0700); err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		p, err := weftlocal.New(filepath.Join(spec.Root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(spec.Root))
		if err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		defer func() {
			if e := p.Close(); e != nil {
				t.Error(e)
			}
		}()
		leaser, err := p.DaemonCapabilities().NewTaskLeaser("late-Q", spec.Root, nil)
		if err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		if _, err = leaser.DedupNamespaceID(t.Context()); err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		emit := func(msg lateExportMessage) {
			if err := json.NewEncoder(os.Stdout).Encode(msg); err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
		}
		emit(lateExportMessage{Ready: true})
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var output string
			if err = json.Unmarshal(scanner.Bytes(), &output); err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
			// The public operator dispatch is the real production caller of
			// handleExportInterchange, including destination admission and VerifyFile.
			raw, e := json.Marshal(map[string]any{"action": "export", "output": output})
			if e != nil {
				t.Fatal(e)
			}
			_, e = p.HandleRequest(t.Context(), "export", raw)
			msg := lateExportMessage{Success: e == nil}
			if e != nil {
				msg.Message = e.Error()
				var refusal *weftlocal.ProtocolError
				if errors.As(e, &refusal) {
					msg.Code = refusal.Code
				}
			}
			emit(msg)
		}
		if err = scanner.Err(); err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		return
	}
}
func TestM0LateExportUnfencedSource(t *testing.T) {
	root := t.TempDir()
	runtimeB := filepath.Join(root, "runtime-B")
	if e := os.Mkdir(runtimeB, 0700); e != nil {
		t.Fatal(e)
	}
	q := lateExportStart(t, lateExportSpec{Root: root, Runtime: runtimeB})
	if msg := q.receive(t); !msg.Ready {
		t.Fatal(msg)
	}
	lateExportPositive(t, q, filepath.Join(root, "own.json"))
	q.close(t)
	t.Log("REACHED: independent Q uses the actual public export handler and writes a valid envelope")
}
func TestM0LateExportComposition(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("T10 source unavailable")
	}
	body, e := os.ReadFile(here)
	if e != nil {
		t.Fatal(e)
	}
	if e = lateExportComposition(body); e != nil {
		t.Fatal(e)
	}
	old := []byte("\n\trequireM0FullHost(t)\n")
	if bytes.Count(body, old) != 1 {
		t.Fatal("T10 gate site not unique")
	}
	if lateExportComposition(bytes.Replace(body, old, []byte("\n"), 1)) == nil {
		t.Fatal("T10 full-host gate bypass")
	}
}
func lateExportComposition(body []byte) error {
	f, e := parser.ParseFile(token.NewFileSet(), "late.go", body, 0)
	if e != nil {
		return e
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runM0LateExportHandoff" {
			continue
		}
		if len(fn.Body.List) > 0 {
			if s, ok := fn.Body.List[0].(*ast.ExprStmt); ok {
				if c, ok := s.X.(*ast.CallExpr); ok {
					if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "requireM0FullHost" {
						return nil
					}
				}
			}
		}
	}
	return errors.New("T10 full-host gate bypass")
}

func lateExportLogCoordinatorImage(t *testing.T) {
	t.Helper()
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(exe)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("A_IMAGE_SHA256=%x", sha256.Sum256(raw))
}
