//go:build darwin

package maintenancehandoff_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	hostplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type m0FileID struct{ Device, Inode uint64 }
type m0BoundarySpec struct {
	Role, Control, Nonce string
	Roots                map[string]string
	Probes               []m0PathProbe
	Selected             pluginserver.InactiveM0Selection
}
type m0PathProbe struct{ Path, Kind string }
type m0BoundaryReady struct {
	PID   int
	Nonce string
}
type m0BoundaryReport struct {
	Denied     bool
	Operations int
	Problem    string
	Inherited  int
	ReadError  string
}
type m0FD struct {
	PID            int
	FD, Kind, Name string
	Device, Inode  uint64
}

func m0BoundaryRepository(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtimeCaller()
	if !ok {
		t.Fatal("boundary source unavailable")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../../../.."))
}

// A separate wrapper keeps source lookup on this test's own file.
func runtimeCaller() (uintptr, string, int, bool) { return runtime.Caller(0) }
func m0BoundaryProfile(t *testing.T) string {
	return filepath.Join(m0BoundaryRepository(t), "plugins/weft-local/pluginserver/testdata/maintenance-host-storage.sb")
}
func m0Under(root, path string) bool {
	rel, e := filepath.Rel(root, path)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
func m0StatID(path string) (m0FileID, error) {
	s, e := os.Stat(path)
	if e != nil {
		return m0FileID{}, e
	}
	raw, ok := s.Sys().(*syscall.Stat_t)
	if !ok || raw.Dev < 0 || raw.Ino == 0 {
		return m0FileID{}, errors.New("unresolved filesystem identity")
	}
	return m0FileID{uint64(raw.Dev), raw.Ino}, nil
}
func m0ForbiddenFD(row m0FD, roots map[string]string, ids map[m0FileID]bool) (bool, error) {
	if row.Kind != "REG" && row.Kind != "DIR" {
		for _, root := range roots {
			if filepath.IsAbs(row.Name) && m0Under(root, strings.TrimSuffix(row.Name, " (deleted)")) {
				return true, nil
			}
		}
		switch row.Kind {
		case "FIFO", "PIPE", "CHR", "IPv4", "IPv6", "unix", "UNIX", "KQUEUE", "PSXSEM", "PSXSHM", "ATALK", "sock":
			return false, nil
		}
		return false, errors.New("unresolved descriptor type")
	}
	if row.Device == 0 || row.Inode == 0 || row.Name == "" {
		return false, errors.New("unresolved regular/directory fd identity")
	}
	if ids[m0FileID{row.Device, row.Inode}] {
		return true, nil
	}
	name := strings.TrimSuffix(row.Name, " (deleted)")
	if !filepath.IsAbs(name) {
		return false, errors.New("unresolved descriptor path")
	}
	for _, root := range roots {
		if m0Under(root, filepath.Clean(name)) {
			return true, nil
		}
	}
	return false, nil
}
func m0ParseFDCensus(raw []byte, pid int) ([]m0FD, error) {
	fail := func() ([]m0FD, error) { return nil, errors.New("incomplete lsof fd census") }
	if len(raw) == 0 || raw[len(raw)-1] != '\n' || !bytes.Contains(raw, []byte{0}) {
		return fail()
	}
	var rows []m0FD
	var row *m0FD
	seenPID := false
	flush := func() bool {
		if row == nil {
			return true
		}
		if row.PID != pid || row.FD == "" || row.Kind == "" {
			return false
		}
		if (row.Kind == "REG" || row.Kind == "DIR") && (row.Device == 0 || row.Inode == 0 || row.Name == "") {
			return false
		}
		rows = append(rows, *row)
		return true
	}
	for _, part := range bytes.Split(raw, []byte{0}) {
		part = bytes.TrimLeft(part, "\n")
		if len(part) == 0 {
			continue
		}
		value := string(part[1:])
		switch part[0] {
		case 'p':
			if seenPID || row != nil {
				return fail()
			}
			v, e := strconv.Atoi(value)
			if e != nil || v != pid {
				return fail()
			}
			seenPID = true
		case 'f':
			if !seenPID || !flush() {
				return fail()
			}
			row = &m0FD{PID: pid, FD: value}
		case 't':
			if row == nil || row.Kind != "" {
				return fail()
			}
			row.Kind = value
		case 'D':
			if row == nil || row.Device != 0 {
				return fail()
			}
			v, e := strconv.ParseUint(strings.TrimPrefix(value, "0x"), 16, 64)
			if e != nil {
				return fail()
			}
			row.Device = v
		case 'i':
			if row == nil || row.Inode != 0 {
				return fail()
			}
			v, e := strconv.ParseUint(value, 10, 64)
			if e != nil {
				return fail()
			}
			row.Inode = v
		case 'n':
			if row == nil || row.Name != "" {
				return fail()
			}
			row.Name = value
		default:
			return fail()
		}
	}
	if !seenPID || !flush() || len(rows) == 0 {
		return fail()
	}
	return rows, nil
}
func m0FDCensus(ctx context.Context, pid int, expectedExe string) ([]m0FD, error) {
	before, e := procidentity.Capture(ctx, pid)
	if e != nil {
		return nil, e
	}
	probe, e := procidentity.Probe(pid)
	if e != nil {
		return nil, e
	}
	if before.Exe == "" || probe.Exe == "" || before.StartedAt.IsZero() || !before.StartedAt.Equal(probe.StartedAt) || before.Exe != probe.Exe {
		return nil, errors.New("fd census birth/executable unresolved")
	}
	own, e := os.Stat(expectedExe)
	if e != nil {
		return nil, e
	}
	live, e := os.Stat(before.Exe)
	if e != nil || !os.SameFile(own, live) {
		return nil, errors.New("fd census leaf executable changed")
	}
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-p", strconv.Itoa(pid), "-F0pftDin")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, e := cmd.Output()
	if e != nil || stderr.Len() != 0 {
		return nil, fmt.Errorf("lsof failed: %w stderr=%q", e, stderr.String())
	}
	after, e := procidentity.Capture(ctx, pid)
	if e != nil {
		return nil, e
	}
	again, e := procidentity.Probe(pid)
	if e != nil {
		return nil, e
	}
	if after.Exe == "" || again.Exe == "" || before.Exe != after.Exe || after.Exe != again.Exe || !before.StartedAt.Equal(after.StartedAt) || !after.StartedAt.Equal(again.StartedAt) {
		return nil, errors.New("fd census leaf changed across sample")
	}
	return m0ParseFDCensus(raw, pid)
}
func m0BoundaryWrite(path string, value any) error {
	raw, e := json.Marshal(value)
	if e != nil {
		return e
	}
	if e = os.WriteFile(path+".tmp", raw, 0600); e != nil {
		return e
	}
	return os.Rename(path+".tmp", path)
}
func m0BoundaryWait(t *testing.T, spec m0BoundarySpec, name string, value any, diagnose ...func() string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		b, e := os.ReadFile(filepath.Join(spec.Control, name))
		if e == nil {
			if e = json.Unmarshal(b, value); e != nil {
				t.Fatal("invalid boundary control", e)
			}
			return
		}
		if !errors.Is(e, os.ErrNotExist) {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		select {
		case <-ctx.Done():
			if len(diagnose) > 0 {
				t.Fatalf("boundary fixture failed before %s: %s", name, diagnose[0]())
			}
			t.Fatal("boundary fixture failed before control", name, ctx.Err())
		case <-ticker.C:
		}
	}
}
func m0BoundaryRelease(t *testing.T, spec m0BoundarySpec) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var f *os.File
	for {
		var e error
		f, e = os.OpenFile(filepath.Join(spec.Control, "gate"), os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if e == nil {
			break
		}
		if !errors.Is(e, syscall.ENXIO) {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		select {
		case <-ctx.Done():
			t.Fatal("boundary fixture did not consume control", ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	_, e := f.Write([]byte{1})
	if e = errors.Join(e, f.Close()); e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
}
func m0BoundaryPark(spec m0BoundarySpec) error {
	f, e := os.OpenFile(filepath.Join(spec.Control, "gate"), os.O_RDONLY, 0)
	if e != nil {
		return e
	}
	var b [1]byte
	_, e = io.ReadFull(f, b[:])
	return errors.Join(e, f.Close())
}
func m0SandboxArguments(profile, exe string, spec m0BoundarySpec) ([]string, error) {
	names := []string{"NATIVE_DB", "NATIVE_WAL", "NATIVE_SHM", "NATIVE_JOURNAL", "AUTHORITY_ROOT", "NATIVE_IMAGES", "NATIVE_STAGE", "NATIVE_COPIES", "ALIASES"}
	args := []string{"-f", profile}
	for _, name := range names {
		value := spec.Roots[name]
		if !filepath.IsAbs(value) || filepath.Clean(value) != value || strings.ContainsAny(value, "\x00\n") {
			return nil, errors.New("unresolved sandbox source mapping")
		}
		args = append(args, "-D", name+"="+value)
	}
	raw, e := json.Marshal(spec)
	if e != nil {
		return nil, e
	}
	return append(args, exe, "-test.run=^TestM0ProviderBoundaryHelper$", "--", "m0-provider-boundary", string(raw)), nil
}
func m0BoundaryControl(t *testing.T, roots map[string]string, selected pluginserver.InactiveM0Selection, role string) m0BoundarySpec {
	t.Helper()
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	if e = syscall.Mkfifo(filepath.Join(dir, "gate"), 0600); e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	return m0BoundarySpec{Role: role, Control: dir, Nonce: rand.Text(), Roots: roots, Selected: selected}
}

// The production continuity owner creates exactly this anchored pair
// (adhoclease/continuity_unix.go:63-74). Both names stay inside the denied root.
func m0BoundaryLink(path, authority string, info os.FileInfo) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	lock := filepath.Join(authority, "continuity.lock")
	pair := path == lock || path == lock+".anchor"
	if ok && info.Mode().IsRegular() {
		if !pair && st.Nlink == 1 {
			return nil
		}
		if pair && st.Nlink == 2 && int(st.Uid) == os.Geteuid() && info.Mode().Perm() == 0600 {
			other := lock
			if path == lock {
				other += ".anchor"
			}
			peer, err := os.Lstat(other)
			if err == nil && peer.Mode().IsRegular() && os.SameFile(info, peer) {
				return nil
			}
		}
	}
	return fmt.Errorf("unknown native hardlink: path=%q metadata=%v", path, info.Sys())
}
func m0BoundaryProbes(t *testing.T, roots map[string]string) []m0PathProbe {
	t.Helper()
	var result []m0PathProbe
	for _, name := range []string{"NATIVE_DB", "NATIVE_WAL", "NATIVE_SHM", "AUTHORITY_ROOT", "NATIVE_IMAGES", "NATIVE_STAGE", "NATIVE_COPIES"} {
		root := roots[name]
		e := filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			info, e := d.Info()
			if e != nil {
				return e
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return errors.New("unmapped native attachment alias")
			}
			if !info.IsDir() {
				if e := m0BoundaryLink(path, roots["AUTHORITY_ROOT"], info); e != nil {
					return e
				}
			}
			kind := "file"
			if d.IsDir() {
				kind = "dir"
			}
			result = append(result, m0PathProbe{path, kind})
			return nil
		})
		if e != nil {
			t.Fatal("native source mapping refused before Begin", e)
		}
	}
	result = append(result, m0PathProbe{roots["NATIVE_JOURNAL"], "new"})
	for i, p := range append([]m0PathProbe{}, result...) {
		alias := filepath.Join(roots["ALIASES"], fmt.Sprintf("alias-%d", i))
		if e := os.Symlink(p.Path, alias); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		result = append(result, m0PathProbe{alias, p.Kind})
	}
	return result
}
func m0ProbeDenied(spec m0BoundarySpec) m0BoundaryReport {
	report := m0BoundaryReport{Denied: true}
	check := func(op, path string, e error) bool {
		report.Operations++
		if !errors.Is(e, syscall.EPERM) {
			report.Denied = false
			report.Problem = fmt.Sprintf("%s %s: %v", op, path, e)
			return false
		}
		return true
	}
	for _, p := range spec.Probes {
		if p.Kind == "new" {
			f, e := os.OpenFile(p.Path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
			if e == nil {
				e = f.Close()
			}
			if !check("create", p.Path, e) {
				return report
			}
			continue
		}
		_, e := os.Stat(p.Path)
		if !check("stat", p.Path, e) {
			return report
		}
		if p.Kind == "dir" {
			_, e = os.ReadDir(p.Path)
			if !check("read-directory", p.Path, e) {
				return report
			}
			f, e := os.OpenFile(filepath.Join(p.Path, "forbidden-new"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if e == nil {
				e = f.Close()
			}
			if !check("create", p.Path, e) {
				return report
			}
			continue
		}
		f, e := os.Open(p.Path)
		if e == nil {
			e = f.Close()
		}
		if !check("open-read", p.Path, e) {
			return report
		}
		f, e = os.OpenFile(p.Path, os.O_WRONLY, 0)
		if e == nil {
			e = f.Close()
		}
		if !check("open-write", p.Path, e) {
			return report
		}
		f, e = os.OpenFile(p.Path, os.O_WRONLY|os.O_TRUNC, 0)
		if e == nil {
			e = f.Close()
		}
		if !check("truncate", p.Path, e) {
			return report
		}
	}
	// Positive access uses the same process/profile: ordinary disjoint storage.
	path := filepath.Join(spec.Control, "allowed")
	if e := os.WriteFile(path, []byte("ok"), 0600); e != nil {
		report.Denied = false
		report.Problem = "disjoint write: " + e.Error()
		return report
	}
	b, e := os.ReadFile(path)
	if e != nil || string(b) != "ok" {
		report.Denied = false
		report.Problem = "disjoint read failed"
	}
	return report
}
func m0ServeBoundaryProvider(ctx context.Context, selected pluginserver.InactiveM0Selection) error {
	registry := pluginserver.NewRegistry()
	closeOwner, err := pluginserver.RegisterInactiveM0Handlers(registry, selected)
	if err != nil {
		return err
	}
	defer func() { _ = closeOwner() }()
	server := pluginserver.NewServer("inactive-m0", "test", []string{}, registry)
	return server.Serve(ctx, os.Stdin, os.Stdout)
}
func TestM0ProviderBoundaryHelper(t *testing.T) {
	for i, arg := range os.Args {
		if arg != "m0-provider-boundary" || i+1 >= len(os.Args) {
			continue
		}
		var spec m0BoundarySpec
		if e := json.Unmarshal([]byte(os.Args[i+1]), &spec); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		if e := m0BoundaryWrite(filepath.Join(spec.Control, "ready"), m0BoundaryReady{os.Getpid(), spec.Nonce}); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		if e := m0BoundaryPark(spec); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		if spec.Role == "fd" {
			f := os.NewFile(3, "inherited-control")
			if f == nil {
				t.Fatal("inherited fd absent")
			}
			var report m0BoundaryReport
			info, e := f.Stat()
			if e == nil {
				if info.IsDir() {
					var names []string
					names, e = f.Readdirnames(-1)
					report.Inherited = len(names)
				} else {
					var b [16]byte
					report.Inherited, e = f.ReadAt(b[:], 0)
					if errors.Is(e, io.EOF) {
						e = nil
					}
				}
			}
			if e != nil {
				report.ReadError = e.Error()
			}
			if e = m0BoundaryWrite(filepath.Join(spec.Control, "report"), report); e != nil {
				t.Fatal(handoffCensusDiagnostic(e))
			}
			if e = m0BoundaryPark(spec); e != nil {
				t.Fatal(handoffCensusDiagnostic(e))
			}
			if e = f.Close(); e != nil {
				t.Fatal(handoffCensusDiagnostic(e))
			}
			return
		}
		report := m0ProbeDenied(spec)
		if e := m0BoundaryWrite(filepath.Join(spec.Control, "report"), report); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		if e := m0BoundaryPark(spec); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		if e := m0ServeBoundaryProvider(t.Context(), spec.Selected); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		return
	}
}

type m0BoundaryEndpoint struct {
	transport *hostplugin.StdioTransport
	discovery public.MaintenanceRequest
	next      int
}

func (e *m0BoundaryEndpoint) Preflight(method string, p public.MaintenanceRequest) error {
	_, err := public.EncodeMaintenanceParams(method, p)
	return err
}
func (e *m0BoundaryEndpoint) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	r, err := e.Call(ctx, public.MethodMaintenanceSessionState, e.discovery)
	return r.Session.Target, err
}
func (e *m0BoundaryEndpoint) Call(ctx context.Context, method string, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	raw, err := public.EncodeMaintenanceParams(method, p)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	e.next++
	response, err := e.transport.Send(ctx, &hostplugin.Request{Type: hostplugin.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: fmt.Sprintf("boundary-%d", e.next)})
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	if response.Error != nil {
		return public.MaintenanceResult{}, response.Error
	}
	return public.DecodeMaintenanceResponse(method, p, response.Result)
}

type m0BoundaryProvider struct {
	t       *testing.T
	fixture *handoffFixture
	roots   map[string]string
	calls   int
}

func (p *m0BoundaryProvider) WithEndpoint(ctx context.Context, accept func(m0inventory.M0Endpoint) error) (err error) {
	p.calls++
	if p.calls == 1 {
		return p.fixture.provider.WithEndpoint(ctx, accept)
	}
	if p.calls != 2 {
		return errors.New("unexpected boundary process lifetime")
	}
	if e := handoffCheckFence(ctx, p.fixture.path, p.fixture.np.Session.SessionID); e != nil {
		return fmt.Errorf("boundary provider started before native durable fence: %w", e)
	}

	t := p.t
	spec := m0BoundaryControl(t, p.roots, p.fixture.provider.selected, "provider")
	spec.Probes = m0BoundaryProbes(t, p.roots)
	before := m0BoundarySnapshot(t, p.roots)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args, err := m0SandboxArguments(m0BoundaryProfile(t), exe, spec)
	if err != nil {
		return err
	}
	transport := hostplugin.NewStdioTransportWithMode("/usr/bin/sandbox-exec", "m0-boundary", hostplugin.EnvModeEnforce, args...)
	transport.SetEnv(runtimeenv.MarkerEnv, "1")
	if err = transport.Start(); err != nil {
		return fmt.Errorf("BLOCKED: sandbox provider startup: %w", err)
	}
	defer func() { err = errors.Join(err, transport.Close()) }()
	var ready m0BoundaryReady
	m0BoundaryWait(t, spec, "ready", &ready, func() string { e := transport.Close(); return fmt.Sprintf("join=%v stderr=%q", e, transport.Stderr()) })
	if ready.Nonce != spec.Nonce || ready.PID <= 1 {
		return errors.New("boundary readiness identity invalid")
	}
	m0RequireLeaf(t, ready.PID, exe, func() string { e := transport.Close(); return fmt.Sprintf("join=%v stderr=%q", e, transport.Stderr()) })
	ids := m0InventoryIDs(t, p.roots)
	m0RequireCleanCensus(t, ctx, ready.PID, exe, p.roots, ids)
	// Only control tokens cross this barrier. No source descriptor or payload.
	m0BoundaryRelease(t, spec)
	var report m0BoundaryReport
	m0BoundaryWait(t, spec, "report", &report, func() string { e := transport.Close(); return fmt.Sprintf("join=%v stderr=%q", e, transport.Stderr()) })
	if !report.Denied || report.Operations != m0ExpectedProbes(spec.Probes) {
		t.Fatal("provider accessed host lease storage", report)
	}
	if !reflect.DeepEqual(before, m0BoundarySnapshot(t, p.roots)) {
		t.Fatal("provider accessed host lease storage: source bytes/metadata changed")
	}
	m0BoundaryRelease(t, spec)
	if _, err = hostplugin.ExchangeHandshake(transport, slog.Default(), 10*time.Second); err != nil {
		return err
	}
	transport.StartReadLoop()
	if err = accept(&m0BoundaryEndpoint{transport: transport, discovery: p.fixture.pp}); err != nil {
		return err
	}
	m0RequireCleanCensus(t, ctx, ready.PID, exe, p.roots, m0InventoryIDs(t, p.roots))
	if err = transport.Close(); err != nil {
		return err
	}
	if _, e := procidentity.Probe(ready.PID); !errors.Is(e, procidentity.ErrProcessGone) {
		return fmt.Errorf("boundary leaf was not joined: %w", e)
	}
	return nil
}
func m0RequireLeaf(t *testing.T, pid int, exe string, diagnose func() string) {
	t.Helper()
	table, e := procidentity.CaptureIndependentTable(t.Context())
	if e != nil {
		t.Fatal("BLOCKED: boundary native leaf census", e)
	}
	for _, row := range table.Processes {
		if row.Process.PID == pid {
			if row.Process.Zombie {
				t.Fatalf("boundary fixture died: row=%+v %s", row, diagnose())
			}
			if row.ReadError != nil || row.Identity.Exe == "" || row.Process.ParentPID != os.Getpid() || row.Process.Group != pid {
				t.Fatal("BLOCKED: boundary leaf parent/group identity unproven", row)
			}
			a, e := os.Stat(exe)
			if e != nil {
				t.Fatal(handoffCensusDiagnostic(e))
			}
			b, e := os.Stat(row.Identity.Exe)
			if e != nil || !os.SameFile(a, b) {
				t.Fatal("boundary leaf image mismatch", e)
			}
			return
		}
	}
	if _, e := procidentity.Probe(pid); errors.Is(e, procidentity.ErrProcessGone) {
		t.Fatal("boundary fixture died:", diagnose())
	}
	t.Fatal("BLOCKED: boundary leaf missing")
}
func m0InventoryIDs(t *testing.T, roots map[string]string) map[m0FileID]bool {
	t.Helper()
	ids := map[m0FileID]bool{}
	for _, root := range roots {
		e := filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
			if errors.Is(e, os.ErrNotExist) {
				return nil
			}
			if e != nil {
				return e
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			id, e := m0StatID(path)
			if e == nil {
				ids[id] = true
			}
			return e
		})
		if e != nil {
			t.Fatal("boundary identity inventory unavailable", e)
		}
	}
	return ids
}
func m0RequireCleanCensus(t *testing.T, ctx context.Context, pid int, exe string, roots map[string]string, ids map[m0FileID]bool) {
	t.Helper()
	rows, e := m0FDCensus(ctx, pid, exe)
	if e != nil {
		t.Fatal("BLOCKED: complete boundary fd census unavailable", e)
	}
	for _, row := range rows {
		hit, e := m0ForbiddenFD(row, roots, ids)
		if e != nil {
			t.Fatal("BLOCKED: unresolved boundary fd", row, e)
		}
		if hit {
			t.Fatal("provider accessed host lease storage", row)
		}
	}
}
func m0ExpectedProbes(probes []m0PathProbe) int {
	total := 0
	for _, p := range probes {
		switch p.Kind {
		case "new":
			total++
		case "dir":
			total += 3
		default:
			total += 4
		}
	}
	return total
}
func m0BoundaryRoots(t *testing.T, f *handoffFixture) map[string]string {
	t.Helper()
	roots := map[string]string{"NATIVE_DB": f.path, "NATIVE_WAL": f.path + "-wal", "NATIVE_SHM": f.path + "-shm", "NATIVE_JOURNAL": f.path + "-journal", "AUTHORITY_ROOT": f.selected.Adhoc.IssuerDirectory, "NATIVE_IMAGES": filepath.Join(f.root, "maintenance"), "NATIVE_STAGE": filepath.Join(f.root, "native-staging"), "NATIVE_COPIES": filepath.Join(f.root, "native-copies"), "ALIASES": filepath.Join(f.root, "native-aliases")}
	for _, name := range []string{"NATIVE_IMAGES", "NATIVE_STAGE", "NATIVE_COPIES", "ALIASES"} {
		if e := os.MkdirAll(roots[name], 0700); e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
	}
	data, e := os.ReadFile(f.path)
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	for name, leaf := range map[string]string{"NATIVE_COPIES": "source-copy", "NATIVE_STAGE": "staging-copy"} {
		scope, err := os.OpenRoot(roots[name])
		if err != nil {
			t.Fatal(err)
		}
		if err = errors.Join(scope.WriteFile(leaf, data, 0600), scope.Close()); err != nil {
			t.Fatal(err)
		}
	}
	provider, e := filepath.EvalSymlinks(f.provider.selected.DBPath)
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	for _, root := range roots {
		if m0Under(root, provider) {
			t.Fatal("provider mapping overlaps forbidden native storage")
		}
	}
	// Full known attachment topology is checked before Begin. Missing future
	// WAL/raw-image leaves are allowed here, but native probe setup requires them.
	for _, name := range []string{"NATIVE_DB", "NATIVE_WAL", "NATIVE_SHM", "NATIVE_JOURNAL", "AUTHORITY_ROOT", "NATIVE_IMAGES", "NATIVE_STAGE", "NATIVE_COPIES", "ALIASES"} {
		e = filepath.WalkDir(roots[name], func(path string, d os.DirEntry, e error) error {
			if errors.Is(e, os.ErrNotExist) {
				return nil
			}
			if e != nil {
				return e
			}
			if d.Type()&os.ModeSymlink != 0 {
				return errors.New("unknown native attachment alias")
			}
			if !d.IsDir() {
				i, e := d.Info()
				if e != nil {
					return e
				}
				if e := m0BoundaryLink(path, roots["AUTHORITY_ROOT"], i); e != nil {
					return e
				}
			}
			return nil
		})
		if e != nil {
			t.Fatal("native mapping refused before Begin", e)
		}
	}
	return roots
}
func TestM0ProviderNeverOpensHostLeaseStorage(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	roots := m0BoundaryRoots(t, f)
	native, e := os.Open(f.path)
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	defer func() {
		if e := native.Close(); e != nil {
			t.Error(e)
		}
	}()
	authority, e := os.Open(f.selected.Adhoc.IssuerDirectory)
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	defer func() {
		if e := authority.Close(); e != nil {
			t.Error(e)
		}
	}()
	provider := &m0BoundaryProvider{t: t, fixture: f, roots: roots}
	nb, pb := f.np, f.pp
	nb.Prepare, nb.Limit, nb.OperationID = false, 0, "native-begin"
	pb.Prepare, pb.Limit, pb.OperationID = false, 0, "provider-begin"
	prepared, e := m0inventory.PrepareM0Handoff(t.Context(), f.native, provider, f.intent, maintenance.Census{Complete: true}, f.np, f.pp, nb, pb)
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	reached := false
	e = m0inventory.BeginM0Handoff(t.Context(), prepared, func(n, p m0inventory.M0Endpoint, nr, pr public.MaintenanceResult) error {
		inputs := append(handoffExportAll(t, n, nr, f.provider.sources...), handoffExportAll(t, p, pr, f.provider.sources...)...)
		for _, owner := range []struct {
			endpoint m0inventory.M0Endpoint
			session  public.MaintenanceSession
		}{{n, nr.Session}, {p, pr.Session}} {
			request := public.MaintenanceRequest{Version: 1, Session: owner.session, OperationID: "boundary-prepare", Mode: "prepare", Inputs: inputs, Commands: []public.MaintenanceCommand{}}
			staged, e := owner.endpoint.Call(t.Context(), public.MethodMaintenanceProgress, request)
			if e != nil {
				return e
			}
			if len(staged.Commands) != 1 {
				return errors.New("boundary full data/proof staging did not prepare a command")
			}
			command := staged.Commands[0]
			apply := public.MaintenanceRequest{Version: 1, Session: owner.session, OperationID: command.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{command}}
			result, e := owner.endpoint.Call(t.Context(), public.MethodMaintenanceProgress, apply)
			if e != nil {
				return e
			}
			original, e := owner.endpoint.Call(t.Context(), public.MethodMaintenanceSessionState, handoffState(owner.session, command.OperationID))
			if e != nil {
				return e
			}
			if len(result.Receipts) != 1 || !reflect.DeepEqual(result.Receipts, original.Receipts) || !reflect.DeepEqual(original.Receipts[0].AfterCheckpoints, original.Checkpoints) || reflect.DeepEqual(result.Receipts[0].BeforeCheckpoints, result.Receipts[0].AfterCheckpoints) {
				return errors.New("boundary receipt/head flow was not reached")
			}
		}
		reached = true
		return nil
	})
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	if !reached || provider.calls != 2 {
		t.Fatal("boundary actual handoff not reached")
	}
	for _, held := range []*os.File{native, authority} {
		m0InheritedPositive(t, f, roots, held)
	}
	t.Log("REACHED: real denial, full two-owner handoff/chunks/effects/recovery, exact joins and both inherited-fd positives")
}
func m0InheritedPositive(t *testing.T, f *handoffFixture, roots map[string]string, held *os.File) {
	t.Helper()
	spec := m0BoundaryControl(t, roots, f.provider.selected, "fd")
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	args, e := m0SandboxArguments(m0BoundaryProfile(t), exe, spec)
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", args...)
	execproc.ConfigureCommand(cmd)
	cmd.ExtraFiles = []*os.File{held} // Actual detector positive, never the production launcher.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if e = cmd.Start(); e != nil {
		t.Fatal("BLOCKED: inherited-fd fixture startup", e)
	}
	joined := false
	defer func() {
		if !joined {
			cancel()
			_ = cmd.Wait()
		}
	}()
	var ready m0BoundaryReady
	m0BoundaryWait(t, spec, "ready", &ready, func() string {
		cancel()
		e := cmd.Wait()
		joined = true
		return fmt.Sprintf("exit=%v stderr=%q", e, stderr.String())
	})
	if ready.Nonce != spec.Nonce || ready.PID != cmd.Process.Pid {
		t.Fatal("fd positive leaf identity changed")
	}
	rows, e := m0FDCensus(ctx, ready.PID, exe)
	if e != nil {
		t.Fatal("BLOCKED: inherited-fd census", e)
	}
	wanted, e := m0StatID(held.Name())
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	found := false
	for _, row := range rows {
		hit, e := m0ForbiddenFD(row, roots, m0InventoryIDs(t, roots))
		if e != nil {
			t.Fatal("BLOCKED: inherited-fd evidence incomplete", e)
		}
		if hit && row.Device == wanted.Device && row.Inode == wanted.Inode && row.FD == "3" {
			found = true
		}
	}
	if !found {
		t.Fatal("inherited host lease descriptor escaped census")
	}
	m0BoundaryRelease(t, spec)
	var report m0BoundaryReport
	m0BoundaryWait(t, spec, "report", &report, func() string {
		cancel()
		e := cmd.Wait()
		joined = true
		return fmt.Sprintf("exit=%v stderr=%q", e, stderr.String())
	})
	if report.ReadError != "" || report.Inherited <= 0 {
		t.Fatal("BLOCKED: profile did not preserve inherited read control", report)
	}
	m0BoundaryRelease(t, spec)
	e = cmd.Wait()
	joined = true
	if e != nil {
		t.Fatalf("fd positive fixture died: %v stderr=%q", e, stderr.String())
	}
}

type m0BoundaryFile struct {
	Mode     os.FileMode
	Size     int64
	Modified int64
	ID       m0FileID
	Data     string
}

func m0BoundarySnapshot(t *testing.T, roots map[string]string) map[string]m0BoundaryFile {
	t.Helper()
	out := map[string]m0BoundaryFile{}
	for _, root := range roots {
		e := filepath.WalkDir(root, func(path string, d os.DirEntry, e error) error {
			if errors.Is(e, os.ErrNotExist) {
				return nil
			}
			if e != nil {
				return e
			}
			info, e := os.Lstat(path)
			if e != nil {
				return e
			}
			var data string
			if info.Mode()&os.ModeSymlink != 0 {
				data, e = os.Readlink(path)
			} else if info.Mode().IsRegular() {
				var b []byte
				scope, err := os.OpenRoot(filepath.Dir(path))
				if err != nil {
					return err
				}
				b, e = scope.ReadFile(filepath.Base(path))
				e = errors.Join(e, scope.Close())
				data = string(b)
			}
			if e != nil {
				return e
			}
			id, e := m0StatID(path)
			if errors.Is(e, os.ErrNotExist) && info.Mode()&os.ModeSymlink != 0 {
				e = nil
			}
			if e != nil {
				return e
			}
			out[path] = m0BoundaryFile{info.Mode(), info.Size(), info.ModTime().UnixNano(), id, data}
			return nil
		})
		if e != nil {
			t.Fatal("boundary metadata snapshot", e)
		}
	}
	return out
}

func m0BoundarySources(t *testing.T) map[string][]byte {
	t.Helper()
	root := m0BoundaryRepository(t)
	files := []string{"plugins/weft-local/pluginserver/maintenancehandoff/maintenance_host_storage_boundary_test.go", "plugins/weft-local/pluginserver/bridge_maintenance_backend.go", "plugins/weft-local/pluginserver/bridge_maintenance.go", "plugins/weft-local/pluginserver/server.go", "plugins/weft-local/pluginserver/server_queue.go", "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go", "plugins/weft-local/internal/storage/sqlite/maintenance_sources_complete.go", "internal/plugin/transport_stdio.go", "internal/plugin/transport_stdio_process_unix.go", "internal/plugin/handshake.go"}
	entries, e := os.ReadDir(filepath.Join(root, "internal/plugin"))
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			files = append(files, "internal/plugin/"+entry.Name())
		}
	}
	out := map[string][]byte{}
	for _, name := range files {
		b, e := os.ReadFile(filepath.Join(root, name))
		if e != nil {
			t.Fatal(handoffCensusDiagnostic(e))
		}
		out[name] = b
	}
	return out
}
func m0Node(n ast.Node) string {
	var b bytes.Buffer
	if e := printer.Fprint(&b, token.NewFileSet(), n); e != nil {
		return ""
	}
	return b.String()
}

type m0SourceTree struct {
	tree      *ast.File
	imports   map[string]string
	functions map[string]*ast.FuncDecl
}

func m0ParseSource(body []byte) (m0SourceTree, error) {
	tree, e := parser.ParseFile(token.NewFileSet(), "owner.go", body, 0)
	out := m0SourceTree{tree: tree, imports: map[string]string{}, functions: map[string]*ast.FuncDecl{}}
	if e != nil {
		return out, e
	}
	for _, i := range tree.Imports {
		path, e := strconv.Unquote(i.Path.Value)
		if e != nil {
			return out, e
		}
		name := filepath.Base(path)
		if i.Name != nil {
			name = i.Name.Name
		}
		out.imports[name] = path
	}
	for _, d := range tree.Decls {
		if f, ok := d.(*ast.FuncDecl); ok {
			key := f.Name.Name
			if f.Recv != nil {
				key = m0Node(f.Recv.List[0].Type) + "." + key
			}
			out.functions[key] = f
		}
	}
	return out, nil
}
func m0Calls(tree m0SourceTree, name string) (map[string]int, error) {
	f := tree.functions[name]
	if f == nil {
		return nil, fmt.Errorf("missing production function %s", name)
	}
	aliases := map[string]ast.Expr{}
	writes := map[string]int{}
	ast.Inspect(f.Body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for i, l := range a.Lhs {
				if id, ok := l.(*ast.Ident); ok {
					writes[id.Name]++
					if i < len(a.Rhs) {
						aliases[id.Name] = a.Rhs[i]
					}
				}
			}
		}
		return true
	})
	var resolve func(ast.Expr, map[string]bool) string
	resolve = func(e ast.Expr, seen map[string]bool) string {
		if id, ok := e.(*ast.Ident); ok {
			if a := aliases[id.Name]; a != nil && !seen[id.Name] {
				seen[id.Name] = true
				return resolve(a, seen)
			}
			return id.Name
		}
		if s, ok := e.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok {
				if path := tree.imports[id.Name]; path != "" {
					return path + "." + s.Sel.Name
				}
			}
			return resolve(s.X, seen) + "." + s.Sel.Name
		}
		if c, ok := e.(*ast.CallExpr); ok {
			return resolve(c.Fun, seen)
		}
		return m0Node(e)
	}
	calls := map[string]int{}
	bad := false
	ast.Inspect(f.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			q := resolve(c.Fun, map[string]bool{})
			calls[q]++
			if strings.Contains(q, ".BeginSession") || q == "plugin.New" || q == "wefthq.dev/weft/plugins/weft-local.New" || q == "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite.New" || strings.Contains(q, "escalation.NewStore") {
				bad = true
			}
		}
		if a, ok := n.(*ast.AssignStmt); ok {
			for _, l := range a.Lhs {
				if s, ok := l.(*ast.SelectorExpr); ok && s.Sel.Name == "dispatcher" {
					bad = true
				}
			}
		}
		return true
	})
	for alias := range tree.imports {
		if writes[alias] > 0 {
			bad = true
		}
	}
	if bad {
		return nil, errors.New("provider helper bypassed production composition")
	}
	return calls, nil
}
func m0StdioConstruction(sources map[string][]byte) error {
	fail := func() error {
		_, _, line, _ := runtime.Caller(1)
		return fmt.Errorf("production stdio descriptor construction changed at guard line %d", line)
	}
	stdio, e := m0ParseSource(sources["internal/plugin/transport_stdio.go"])
	if e != nil {
		return fail()
	}
	unix, e := m0ParseSource(sources["internal/plugin/transport_stdio_process_unix.go"])
	if e != nil {
		return fail()
	}
	ctor, e := m0Calls(stdio, "NewStdioTransportWithMode")
	if e != nil || ctor["os/exec.Command"] != 1 {
		return fail()
	}
	start, e := m0Calls(stdio, "*StdioTransport.Start")
	if e != nil || start["t.startAdmittedLocked"] != 1 {
		return fail()
	}
	admitted := stdio.functions["*StdioTransport.startAdmittedLocked"]
	if admitted == nil {
		return fail()
	}
	text := m0Node(admitted.Body)
	for _, required := range []string{"stdinReader, stdin, err := os.Pipe()", "stdout, stdoutWriter, err := os.Pipe()", "t.cmd.Stdin = stdinReader", "t.cmd.Stdout = stdoutWriter", "t.stderr, err = t.cmd.StderrPipe()", "prepareStdioProcess(t.cmd)", "t.cmd.Start()", "t.startReaperLocked()"} {
		if !strings.Contains(text, required) {
			return fail()
		}
	}
	process := unix.functions["prepareStdioProcess"]
	if process == nil {
		return fail()
	}
	p := m0Node(process.Body)
	for _, required := range []string{"reader, writer, err := os.Pipe()", "offset := len(cmd.ExtraFiles)", "cmd.ExtraFiles = append(cmd.ExtraFiles, reader)", "cmd.ExtraFiles = cmd.ExtraFiles[:offset]"} {
		if !strings.Contains(p, required) {
			return fail()
		}
	}
	// No other production source may assign/append/rebind or pass the command's
	// descriptor slice. Every actual ExtraFiles occurrence is pinned, including
	// the native lifetime-reader append and post-start slice cleanup.
	streamWrites := 0
	occurrences := 0
	for name, body := range sources {
		if !strings.HasPrefix(name, "internal/plugin/") {
			continue
		}
		f, e := m0ParseSource(body)
		if e != nil {
			return fail()
		}
		bad := false
		cmdIDs := 0
		ast.Inspect(f.tree, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "cmd" {
				cmdIDs++
			}
			switch x := n.(type) {
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok && id.Name == "ExtraFiles" {
					bad = true
				}
			case *ast.AssignStmt:
				for _, rhs := range x.Rhs {
					if field, ok := rhs.(*ast.SelectorExpr); ok && field.Sel.Name == "cmd" {
						// The sole non-launch alias is the existing abort-only Kill path.
						bad = bad || name != "internal/plugin/transport_stdio_write.go" || m0Node(x) != "cmd := t.cmd"
					}
				}
				for _, lhs := range x.Lhs {
					if field, ok := lhs.(*ast.SelectorExpr); ok && (field.Sel.Name == "Stdin" || field.Sel.Name == "Stdout" || field.Sel.Name == "Stderr") {
						streamWrites++
						text := m0Node(lhs)
						if name != "internal/plugin/transport_stdio.go" || (text != "t.cmd.Stdin" && text != "t.cmd.Stdout") {
							bad = true
						}
					}
				}
			case *ast.ReturnStmt:
				for _, rhs := range x.Results {
					if field, ok := rhs.(*ast.SelectorExpr); ok && field.Sel.Name == "cmd" {
						// The sole non-launch alias is the existing abort-only Kill path.
						bad = bad || name != "internal/plugin/transport_stdio_write.go" || m0Node(x) != "cmd := t.cmd"
					}
				}
			case *ast.CallExpr:
				if field, ok := x.Fun.(*ast.SelectorExpr); ok && (field.Sel.Name == "UnixRights" || field.Sel.Name == "WriteMsgUnix" || field.Sel.Name == "ForkExec" || field.Sel.Name == "StartProcess") {
					bad = true
				}
				for _, arg := range x.Args {
					if field, ok := arg.(*ast.SelectorExpr); ok && field.Sel.Name == "cmd" && m0Node(x.Fun) != "prepareStdioProcess" {
						bad = true
					}
				}
			}
			if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "ExtraFiles" {
				occurrences++
				if name != "internal/plugin/transport_stdio_process_unix.go" || m0Node(s.X) != "cmd" {
					bad = true
				}
			}
			return true
		})
		if bad || name == "internal/plugin/transport_stdio_write.go" && cmdIDs != 5 {
			return fmt.Errorf("production stdio descriptor construction changed: %s bad=%v cmdIDs=%d", name, bad, cmdIDs)
		}
	}
	if occurrences != 5 || streamWrites != 2 {
		return fail()
	}
	reaper := stdio.functions["*StdioTransport.startReaperLocked"]
	if reaper == nil || !strings.Contains(m0Node(reaper.Body), "t.cmd.Wait()") {
		return fail()
	}
	return nil
}
func TestM0StdioDescriptorConstruction(t *testing.T) {
	if e := m0StdioConstruction(m0BoundarySources(t)); e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	sources := m0BoundarySources(t)
	key := "internal/plugin/transport_stdio_process_unix.go"
	old := []byte("cmd.ExtraFiles = append(cmd.ExtraFiles, reader)")
	if bytes.Count(sources[key], old) != 1 {
		t.Fatal("stdio fault site not unique")
	}
	sources[key] = bytes.Replace(sources[key], old, []byte("cmd.ExtraFiles = append(cmd.ExtraFiles, reader, reader)"), 1)
	if m0StdioConstruction(sources) == nil {
		t.Fatal("production stdio descriptor construction changed")
	}
}
func TestM0FDCensusParser(t *testing.T) {
	raw := []byte("p42\x00\nf3\x00tREG\x00D0x10\x00i123\x00n/private/native/db (deleted)\x00\n")
	rows, e := m0ParseFDCensus(raw, 42)
	if e != nil || len(rows) != 1 {
		t.Fatal("lsof parser rejected coherent fields", e)
	}
	for _, bad := range [][]byte{nil, []byte("p42\x00\n"), raw[:len(raw)-2], bytes.Replace(raw, []byte("i123\x00"), nil, 1), bytes.Replace(raw, []byte("p42"), []byte("p43"), 1)} {
		if _, e = m0ParseFDCensus(bad, 42); e == nil {
			t.Fatal("incomplete lsof census accepted")
		}
	}
	roots := map[string]string{"native": "/private/native"}
	hit, e := m0ForbiddenFD(rows[0], roots, map[m0FileID]bool{})
	if e != nil || !hit {
		t.Fatal("deleted fd path escaped parser", e)
	}
	outside := rows[0]
	outside.Name = "/private/native-other/db"
	hit, e = m0ForbiddenFD(outside, roots, map[m0FileID]bool{{16, 123}: true})
	if e != nil || !hit {
		t.Fatal("fd identity alias escaped parser", e)
	}
	hit, e = m0ForbiddenFD(outside, roots, map[m0FileID]bool{})
	if e != nil || hit {
		t.Fatal("fd prefix collision misclassified", e)
	}
	// Parser-only fixtures do not count as native ExtraFiles positives.
}

func TestM0ProviderBoundaryGate(t *testing.T) {
	key := "plugins/weft-local/pluginserver/maintenancehandoff/maintenance_host_storage_boundary_test.go"
	check := func(body []byte) bool {
		tree, err := m0ParseSource(body)
		if err != nil {
			t.Fatal(err)
		}
		f := tree.functions["TestM0ProviderNeverOpensHostLeaseStorage"]
		return f != nil && len(f.Body.List) > 0 && m0Node(f.Body.List[0]) == "requireM0FullHost(t)"
	}
	source := m0BoundarySources(t)[key]
	if !check(source) || check(bytes.Replace(source, []byte("\n\trequireM0FullHost(t)"), nil, 1)) {
		t.Fatal("provider boundary full-host skip wiring bypassed")
	}
	for _, value := range []string{"", "0", "1"} {
		var reasons []string
		m0FullHostGate(value, func(reason string) { reasons = append(reasons, reason) })
		if value == "1" && len(reasons) != 0 || value != "1" && !reflect.DeepEqual(reasons, []string{m0FullHostReason}) {
			t.Fatal("provider boundary full-host skip qualification changed", value, reasons)
		}
	}
}
func TestM0BoundaryKnownContinuityLinks(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(err)
	f := &handoffFixture{root: root, path: filepath.Join(root, "daemon.db")}
	db, err := escalation.NewStore(f.path)
	must(err)
	defer func() { must(db.Close()) }()
	must(os.Mkdir(filepath.Join(root, "runtime"), 0700))
	_, _, err = admissionstore.New(f.path).Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "fixture", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "fixture-run" })
	must(err)
	layout, err := runtimepath.Resolve(filepath.Join(root, "runtime"), "")
	must(err)
	f.selected.Adhoc = adhoclease.Config{Path: f.path, Layout: layout, IssuerDirectory: filepath.Join(t.TempDir(), "issuer")}
	owner, err := adhoclease.Open(t.Context(), f.selected.Adhoc)
	must(err)
	defer func() { must(owner.Close()) }()
	f.provider = &handoffProcess{selected: newM0FramedFixture(t, 2, true).selected}
	lock := filepath.Join(f.selected.Adhoc.IssuerDirectory, "continuity.lock")
	a, err := os.Lstat(lock)
	must(err)
	b, err := os.Lstat(lock + ".anchor")
	must(err)
	t.Logf("owner-created pair: lock=%s anchor=%s nlink=%d", lock, lock+".anchor", a.Sys().(*syscall.Stat_t).Nlink)
	if !os.SameFile(a, b) || a.Sys().(*syscall.Stat_t).Nlink != 2 {
		t.Fatal("production continuity pair not reached")
	}
	roots := m0BoundaryRoots(t, f)
	probes := m0BoundaryProbes(t, roots)
	hits := 0
	for _, p := range probes {
		if p.Path == lock || p.Path == lock+".anchor" {
			hits++
		}
	}
	if hits != 2 {
		t.Fatal("known continuity aliases were not probed")
	}
	extra := filepath.Join(t.TempDir(), "unmapped")
	for _, path := range []string{lock, f.path} {
		must(os.Link(path, extra))
		info, err := os.Lstat(path)
		must(err)
		if m0BoundaryLink(path, roots["AUTHORITY_ROOT"], info) == nil {
			t.Fatal("unknown boundary hardlink accepted", path)
		}
		must(os.Remove(extra))
	}
}
