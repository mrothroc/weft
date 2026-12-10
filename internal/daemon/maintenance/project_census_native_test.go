package maintenance_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/profiletest"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type projectNativeObserver struct{ leader execproc.ProcessIdentity }

func (*projectNativeObserver) BeforeStart(context.Context, string) error { return nil }
func (o *projectNativeObserver) Started(_ context.Context, id execproc.ProcessIdentity) error {
	o.leader = id
	return nil
}
func (*projectNativeObserver) Finished(context.Context, execproc.ProcessEvidence) error { return nil }

func TestM0ProjectCensusNativeChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "m0-native-child" {
		return
	}
	if _, err := io.WriteString(os.Stdout, "ready\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func TestM0ProjectCensusAcrossRuntimeRootsNative(t *testing.T) {
	nativeModes(t, func(t *testing.T, fullHost bool) {
		// Prove native inspection is available before launching anything. A restricted
		// host refuses; it cannot certify the fixture from an empty/scoped roster.
		host, err := procidentity.ProcessHostIdentity(t.Context())
		if err != nil {
			t.Fatal("native host observation unavailable", err)
		}
		rootA, rootB := filepath.Join(t.TempDir(), "runtime-a"), filepath.Join(t.TempDir(), "runtime-b")
		for _, root := range []string{rootA, rootB} {
			if err = os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		self := ownerNativeSelf(t)
		project, home := filepath.Join(t.TempDir(), "project"), filepath.Join(t.TempDir(), "home")
		for _, path := range []string{filepath.Join(project, ".weft"), filepath.Join(home, ".weft")} {
			if err = os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		inventory, err := plugin.ObserveExecutableInventory(t.Context(), self.Identity.Exe, filepath.Join(t.TempDir(), "cache"))
		if err != nil {
			t.Fatal(err)
		}
		request := maintenance.ProjectCensusRequest{SourceIdentity: "source", ProjectRoot: project, Host: host, Coordinator: self, Executables: inventory}
		nativeClearControls(t, fullHost, request)
		// Same construction as projectCensusChildForRoot/projectCensusNativeChild.
		child := exec.CommandContext(t.Context(), exe, "-test.run=^TestM0ProjectCensusNativeChild$", "--", "m0-native-child")
		execproc.ConfigureCommand(child)
		child.Dir = rootB
		child.Env = append(child.Environ(), runtimepath.Env+"="+rootB)
		var stderr bytes.Buffer
		child.Stderr = &stderr
		input, err := child.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output, err := child.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		observer := &projectNativeObserver{}
		ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), procidentity.ExecutionProbe{})
		if err = execproc.StartObserved(ctx, child); err != nil {
			_ = input.Close()
			t.Fatal(err)
		}
		joined := false
		defer func() {
			if joined {
				return
			}
			if e := input.Close(); e != nil {
				t.Error(e)
			}
			if e := execproc.WaitObserved(ctx, child); e != nil {
				t.Errorf("child wait: %v; stderr: %s", e, stderr.String())
			}
		}()
		if line, e := bufio.NewReader(output).ReadString('\n'); e != nil || line != "ready\n" {
			_ = input.Close()
			waitErr := execproc.WaitObserved(ctx, child)
			joined = true
			t.Fatalf("child readiness %q: %v; wait: %v; stderr: %s", line, e, waitErr, stderr.String())
		}
		table, err := procidentity.CaptureIndependentTable(t.Context())
		if err != nil {
			t.Fatal("independent native table unavailable", err)
		}
		var required procidentity.NativeProcess
		found := false
		for _, row := range table.Processes {
			if row.Process.PID == observer.leader.PID && row.Process.Birth == observer.leader.Birth {
				found = true
				required = row
			}
		}
		if !found {
			t.Fatal("independent OS table missed the live child under the other runtime root")
		}
		err = nativeCheck(t.Context(), fullHost, request, []procidentity.NativeProcess{required})
		requireOwnChildRefusal(t, err, required.Process.PID)
		// The final census is independent of the root-A index and has no root-B index
		// input at all. The observer's native identity proves which child was visible.
	})
}

func TestNativeFullHostEnvGate(t *testing.T) {
	for _, value := range []string{"", "0", "true", "1"} {
		spy := &nativeActionSpy{}
		body := 0
		if nativeProceed(spy, nativeFullHostGate(value)) {
			body++
		}
		if value == "1" {
			if spy.skipped != "" || spy.failed != nil || body != 1 {
				t.Fatal("full-host census env gate inverted")
			}
		} else if spy.skipped != fullHostDisabled || spy.failed != nil || body != 0 {
			t.Fatal("full-host census env gate inverted")
		}
	}
}
func TestNativeCensusSkipReasons(t *testing.T) {
	root := t.TempDir()
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	other, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                               string
		available, unavailable, unexpected nativePrerequisite
	}{
		{"case-location", nativeCase(info, info, nil, nil), nativeCase(info, other, nil, nil), nativeCase(info, nil, nil, syscall.EIO)},
		{"case-location-absent", nativeCase(info, info, nil, nil), nativeCase(info, nil, nil, os.ErrNotExist), nativeCase(info, nil, nil, syscall.EIO)},
		{"EACCES", nativeDenied(syscall.EACCES), nativeDenied(nil), nativeDenied(os.ErrNotExist)},
		{"bind platform", nativePlatform("linux"), nativePlatform("darwin"), nativePrerequisite{err: syscall.EIO}},
		{"bind token", nativeToken("mnt:[1]", "mnt:[1]", nil), nativeToken("", "", nil), nativeToken("mnt:[1]", "", syscall.EIO)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, c := range []struct {
				kind string
				q    nativePrerequisite
			}{{"available", tc.available}, {"unavailable", tc.unavailable}, {"error", tc.unexpected}} {
				spy := &nativeActionSpy{}
				body := 0
				if nativeProceed(spy, c.q) {
					body++
				}
				switch c.kind {
				case "available":
					if spy.skipped != "" || spy.failed != nil || body != 1 {
						t.Fatalf("available %s qualification skipped", tc.name)
					}
				case "unavailable":
					if spy.skipped != c.q.reason || spy.skipped == "" || spy.failed != nil || body != 0 {
						t.Fatalf("%s prerequisite did not skip", tc.name)
					}
				case "error":
					if spy.failed == nil || spy.skipped != "" || body != 0 {
						t.Fatalf("unexpected %s setup error skipped", tc.name)
					}
				}
			}
		})
	}
}

const fullHostDisabled = profiletest.FullHostDisabled
const caseUnavailable = "census case-location: insensitive filesystem prerequisite unavailable"
const deniedUnavailable = "census EACCES: denied traversal prerequisite unavailable"
const platformUnavailable = "census bind-subtree: Linux namespace prerequisite unavailable"
const tokenUnavailable = "census bind-subtree: private namespace token unavailable"
const mountUnavailable = "census bind-subtree: private mount prerequisite unavailable"

type nativePrerequisite struct {
	reason string
	err    error
}
type nativeActions interface {
	Skip(...any)
	Fatal(...any)
}
type nativeActionSpy struct {
	skipped string
	failed  error
}

func (s *nativeActionSpy) Skip(args ...any)  { s.skipped = fmt.Sprint(args...) }
func (s *nativeActionSpy) Fatal(args ...any) { s.failed = errors.New(fmt.Sprint(args...)) }
func nativeProceed(t nativeActions, q nativePrerequisite) bool {
	if q.err != nil {
		t.Fatal(q.err)
		return false
	}
	if q.reason != "" {
		t.Skip(q.reason)
		return false
	}
	return true
}
func nativeFullHostGate(value string) nativePrerequisite {
	if !profiletest.FullHostEnabled(value) {
		return nativePrerequisite{reason: fullHostDisabled}
	}
	return nativePrerequisite{}
}
func nativeModes(t *testing.T, body func(*testing.T, bool)) {
	t.Helper()
	profiletest.NativeModes(t, body)
}
func nativeCase(root, variant os.FileInfo, rootErr, variantErr error) nativePrerequisite {
	if rootErr != nil {
		return nativePrerequisite{err: rootErr}
	}
	if root == nil || !root.IsDir() {
		return nativePrerequisite{err: errors.New("invalid case fixture root")}
	}
	if errors.Is(variantErr, os.ErrNotExist) {
		return nativePrerequisite{reason: caseUnavailable}
	}
	if variantErr != nil {
		return nativePrerequisite{err: variantErr}
	}
	if variant == nil || !variant.IsDir() {
		return nativePrerequisite{err: errors.New("invalid case fixture variant")}
	}
	if !os.SameFile(root, variant) {
		return nativePrerequisite{reason: caseUnavailable}
	}
	return nativePrerequisite{}
}
func nativeDenied(proof error) nativePrerequisite {
	if proof == nil {
		return nativePrerequisite{reason: deniedUnavailable}
	}
	if !errors.Is(proof, os.ErrPermission) {
		return nativePrerequisite{err: proof}
	}
	return nativePrerequisite{}
}
func nativePlatform(goos string) nativePrerequisite {
	if goos != "linux" {
		return nativePrerequisite{reason: platformUnavailable}
	}
	return nativePrerequisite{}
}
func nativeToken(token, observed string, err error) nativePrerequisite {
	if token == "" {
		return nativePrerequisite{reason: tokenUnavailable}
	}
	if err != nil {
		for _, known := range []error{syscall.ENOENT, syscall.ENOSYS, syscall.EOPNOTSUPP, syscall.EACCES, syscall.EPERM} {
			if errors.Is(err, known) {
				return nativePrerequisite{reason: tokenUnavailable}
			}
		}
		return nativePrerequisite{err: err}
	}
	if observed == "" {
		return nativePrerequisite{err: errors.New("empty native namespace identity")}
	}
	if observed != token {
		return nativePrerequisite{reason: tokenUnavailable}
	}
	return nativePrerequisite{}
}
func nativeCheck(ctx context.Context, fullHost bool, r maintenance.ProjectCensusRequest, required []procidentity.NativeProcess) error {
	if fullHost {
		return maintenance.CheckProjectQuiescence(ctx, r)
	}
	return maintenance.CheckScopedProjectQuiescenceForTest(ctx, r, procidentity.CaptureIndependentTable, required)
}
func nativeClearControls(t *testing.T, fullHost bool, r maintenance.ProjectCensusRequest) {
	t.Helper()
	if !fullHost {
		return
	}
	if err := maintenance.CheckProjectQuiescence(t.Context(), r); err != nil {
		t.Fatal("full-host before-child clear refused", err, "census cause:", censusCauseText(err))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := maintenance.CheckProjectQuiescence(ctx, r); err != nil {
			t.Error("full-host after-child clear refused", err, "census cause:", censusCauseText(err))
		}
	})
}
func requireOwnChildRefusal(t *testing.T, err error, pid int) {
	t.Helper()
	if !ownChildRefusal(err, pid) {
		t.Fatal("own-child PID refusal missing", pid, err)
	}
}

func TestM0ScopedQuiescenceComposition(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("composition source unavailable")
	}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(here), "internal/profiletest/native.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ports, constructor := false, false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Name.Name == "newNativeFixtureIn" {
			ast.Inspect(fn, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "OpenM0Owner" {
						constructor = true
					}
				}
				return true
			})
		}
		if fn.Name.Name != "Ports" {
			continue
		}
		ports = true
		// A present but ignored call is not propagation. Inspect the actual
		// Quiescence callback: only its non-Begin guard may return literal nil.
		ast.Inspect(fn, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			id, ok := kv.Key.(*ast.Ident)
			if !ok || id.Name != "Quiescence" {
				return true
			}
			callback, ok := kv.Value.(*ast.FuncLit)
			if !ok {
				t.Fatal("scoped census error propagation lost")
			}
			nils, scoped := 0, false
			ast.Inspect(callback.Body, func(n ast.Node) bool {
				ret, ok := n.(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					return true
				}
				if id, ok := ret.Results[0].(*ast.Ident); ok && id.Name == "nil" {
					nils++
				}
				if call, ok := ret.Results[0].(*ast.CallExpr); ok {
					if profileNodeText(t, call.Fun) == "CheckScopedProjectQuiescenceForTest" {
						scoped = true
					}
				}
				return true
			})
			if nils != 1 || !scoped {
				t.Fatal("scoped census error propagation lost")
			}
			return false
		})
		seen := map[string]bool{}
		ast.Inspect(fn, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := profileNodeText(t, call.Fun)
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				name = sel.Sel.Name
			}
			seen[name] = true
			if name == "CheckScopedProjectQuiescenceForTest" {
				if len(call.Args) != 4 {
					t.Fatal("scoped census capture binding lost")
				}
				raw, ok := call.Args[2].(*ast.SelectorExpr)
				if !ok || raw.Sel.Name != "CaptureIndependentTable" {
					t.Fatal("scoped census capture binding lost")
				}
			}
			return true
		})
		for _, name := range []string{"PreparedObservationMatches", "CaptureIndependentTable", "ConfigureProjectCensus", "CheckScopedProjectQuiescenceForTest", "ProjectQuiescencePrecondition"} {
			if !seen[name] {
				t.Fatal("M0 real quiescence composition lost", name)
			}
		}
	}
	if !ports || !constructor {
		t.Fatal("M0 owner assembly missing")
	}
	fixture := filepath.Join(filepath.Dir(here), "internal/profiletest/native.go")
	checkProfileAdapterReturn(t, fixture, "CheckScopedProjectQuiescenceForTest",
		"projectcensustest.CheckScopedProjectQuiescenceForTest(ctx, request, capture, required)")
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(here), "internal/profiletest/native.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "m0Repository(t)") {
		t.Fatal("moved fixture depends on scanner locator")
	}
	facade := filepath.Join(filepath.Dir(here), "project_census.go")
	fixed := false
	ast.Inspect(profileFunction(t, facade, "CheckProjectQuiescence").Body, func(n ast.Node) bool {
		if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
			if call, ok := r.Results[0].(*ast.CallExpr); ok && profileNodeText(t, call.Fun) == "projectcensus.CheckWithCapture" && len(call.Args) == 3 {
				fixed = profileNodeText(t, call.Args[2]) == "procidentity.CaptureIndependentTable"
			}
		}
		return true
	})
	if !fixed {
		t.Fatal("full-host facade lost fixed native capture")
	}
	// Bind the shared driver itself, not a string in this assertion.
	own, e := parser.ParseFile(token.NewFileSet(), here, nil, 0)
	if e != nil {
		t.Fatal(e)
	}
	bound := false
	for _, decl := range own.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "nativeCheck" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "CheckScopedProjectQuiescenceForTest" {
				return true
			}
			if len(call.Args) == 4 {
				capture, ok := call.Args[2].(*ast.SelectorExpr)
				if ok {
					owner, ok := capture.X.(*ast.Ident)
					bound = ok && owner.Name == "procidentity" && capture.Sel.Name == "CaptureIndependentTable"
				}
			}
			return true
		})
	}
	if !bound {
		t.Fatal("native census capture binding lost")
	}
}

func checkProfileAdapterReturn(t *testing.T, file, function, want string) {
	t.Helper()
	body := profileFunction(t, file, function).Body.List
	last := body[len(body)-1]
	result, ok := last.(*ast.ReturnStmt)
	if !ok || len(result.Results) != 1 || profileNodeText(t, result.Results[0]) != want {
		t.Fatal("scoped census result did not reach its caller")
	}
}

func ownChildRefusal(err error, pid int) bool {
	var refused *transport.ProtocolError
	return errors.As(err, &refused) && refused.Code == "CONFLICT" && refused.ErrorKind() == "maintenance_quiescence_unproven" && refused.Message == "maintenance_quiescence_unproven pid="+fmt.Sprint(pid)
}
func TestNativeOwnChildRefusal(t *testing.T) {
	err := public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", public.MethodMaintenanceSessionBegin, "", "")
	err.Message += " pid=912"
	if !ownChildRefusal(err, 912) || ownChildRefusal(err, 913) {
		t.Fatal("own-child PID refusal missing")
	}
	err.Message = "maintenance_quiescence_unproven"
	if ownChildRefusal(err, 912) {
		t.Fatal("own-child PID refusal missing")
	}
}

func TestNativeCensusQualificationBindings(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("qualification source unavailable")
	}
	for _, tc := range []struct{ file, fn, call string }{
		{"project_census_owner_test.go", "TestProjectCensusDeletedNativeEvidence", "nativeCase(a, b, e1, e2)"},
		{"project_census_owner_test.go", "TestProjectCensusDeletedNativeEvidence", "nativePlatform(runtime.GOOS)"},
		{"project_census_owner_test.go", "TestProjectCensusMatcherEACCESNative", "nativeDenied(err)"},
		{"project_census_owner_test.go", "ownedBind", "nativeToken(token, ns, err)"},
		{"project_census_owner_test.go", "ownedBind", "qualifyBindAttempt(r)"},
		{"project_census_owner_test.go", "ownedBind", `exec.CommandContext(t.Context(), helper, "--bind", source, alias)`},
	} {
		file, e := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(here), tc.file), nil, 0)
		if e != nil {
			t.Fatal(e)
		}
		found := false
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != tc.fn {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if ok {
					var b bytes.Buffer
					if e := format.Node(&b, token.NewFileSet(), call); e != nil {
						t.Fatal(e)
					}
					if b.String() == tc.call {
						found = true
					}
				}
				return true
			})
		}
		if !found {
			t.Fatal("native qualification binding lost", tc.fn, tc.call)
		}
	}
}

func TestCensusChildReadyProtocol(t *testing.T) {
	for _, input := range []string{"ready\n", "", "wrong\n"} {
		err := censusReadChildReady(strings.NewReader(input))
		if (err == nil) != (input == "ready\n") {
			t.Fatal("child ready acknowledgement not enforced", input, err)
		}
	}
	text := censusChildExitText("signal: killed", errors.New("wait evidence"), "fixture stderr")
	for _, part := range []string{"signal: killed", "wait evidence", "fixture stderr"} {
		if !strings.Contains(text, part) {
			t.Fatal("child exit evidence lost", text)
		}
	}
}

type censusChild struct {
	command *exec.Cmd
	input   io.WriteCloser
	cancel  context.CancelFunc
	stderr  bytes.Buffer
	waited  bool
	waitErr error
}

func censusReadChildReady(reader io.Reader) error {
	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil || line != "ready\n" {
		return fmt.Errorf("child ready acknowledgement missing: got %q error=%v", line, err)
	}
	return nil
}
func censusChildExitText(state string, waitErr error, stderr string) string {
	return fmt.Sprintf("exit=%s wait=%v stderr=%q", state, waitErr, stderr)
}
func (c *censusChild) exitEvidence() string {
	if !c.waited {
		c.waitErr = c.command.Wait()
		c.waited = true
	}
	state := "unavailable"
	if c.command.ProcessState != nil {
		state = c.command.ProcessState.String()
	}
	return censusChildExitText(state, c.waitErr, c.stderr.String())
}
func (c *censusChild) stop() { _ = c.input.Close(); c.cancel(); _ = c.exitEvidence() }
func startCensusChild(t *testing.T, command *exec.Cmd, cancel context.CancelFunc) *censusChild {
	t.Helper()
	c := &censusChild{command: command, cancel: cancel}
	var err error
	c.input, err = command.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal("native child stdin setup", err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		_ = c.input.Close()
		cancel()
		t.Fatal("native child stdout setup", err)
	}
	command.Stderr = &c.stderr
	if err = command.Start(); err != nil {
		_ = c.input.Close()
		_ = output.Close()
		cancel()
		t.Fatal("native child start", err)
	}
	t.Cleanup(c.stop)
	pipe, ok := output.(*os.File)
	if !ok {
		c.stop()
		t.Fatal("native child stdout is not an owned pipe")
	}
	if err = pipe.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		c.stop()
		t.Fatal("native child ready deadline", err)
	}
	if err = censusReadChildReady(pipe); err != nil {
		c.stop()
		t.Fatalf("native child readiness failed: %v; %s", err, c.exitEvidence())
	}
	if err = pipe.SetReadDeadline(time.Time{}); err != nil {
		c.stop()
		t.Fatal("native child ready deadline reset", err)
	}
	return c
}
func TestCensusChildReadyLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	command := exec.CommandContext(ctx, exe, "-test.run=^TestM0ProjectCensusNativeChild$", "--", "m0-native-child")
	execproc.ConfigureCommand(command)
	child := startCensusChild(t, command, cancel)
	if err = child.input.Close(); err != nil {
		t.Fatal(err)
	}
	evidence := child.exitEvidence()
	if child.waitErr != nil || !command.ProcessState.Success() || child.stderr.Len() != 0 {
		t.Fatal("ready child stdin lifetime failed", evidence)
	}
}

func TestCensusChildProtocolComposition(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("protocol source unavailable")
	}
	for _, tc := range []struct{ file, fn, required string }{
		{"project_census_native_test.go", "startCensusChild", "censusReadChildReady"},
		{"project_census_owner_test.go", "ownerDistinctChild", "startCensusChild"},
		{"project_census_owner_test.go", "TestProjectCensusNativePublicPreconditionPID", "startCensusChild"},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(here), tc.file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != tc.fn {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if ok {
					id, ok := call.Fun.(*ast.Ident)
					if ok && id.Name == tc.required {
						found = true
					}
				}
				return true
			})
		}
		if !found {
			t.Fatal("child ready protocol wiring lost", tc.fn)
		}
	}
}
