//go:build darwin || linux

package m0inventory

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type t06Fixture struct {
	root, path string
	native     *NativeM0
	selected   NativeM0Selection
	np, pp     public.MaintenanceRequest
	provider   *t06Provider
	intent     *maintenance.IntentLock
	late       adhoclease.Config
}

func t06Payload(format string, value any) public.MaintenancePayload {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return public.MaintenancePayload{Format: format, Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
}
func newT06Fixture(t *testing.T, fullHost bool, probe *t06Probe) *t06Fixture {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			var cause *os.PathError
			if errors.As(probe.last, &cause) && strings.HasPrefix(cause.Op, "census/") {
				t.Logf("full-host census cause: %v", cause)
			}
		}
	})

	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	f := &t06Fixture{root: root, path: filepath.Join(root, "daemon.db")}
	store, err := escalation.NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "handoff-task", Question: "original", Options: []string{"yes", "no"}, Metadata: map[string]string{"original": "rich JSON"}}); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	adhoclegacy.CreateJournal(t, f.path)
	// The real admission initializer adds its own current optional tables while
	// preserving the drained pre-enrollment schema-2 lease layout.
	if err = admissionstore.New(f.path).Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtimeRoot := filepath.Join(root, "runtime")

	if err = os.MkdirAll(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	authority, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := adhoclease.Config{Path: f.path, Layout: layout, IssuerDirectory: filepath.Join(authority, "issuer")}
	providerPath := filepath.Join(root, "provider", "sdlc.db")
	// Existing public bootstrap/capabilities only; the host test imports no private provider package.
	namespace, err := ownerBootstrap(t.Context(), providerPath, root, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := sqliteguard.FileIdentity(f.path)
	if err != nil {
		t.Fatal(err)
	}
	providerIdentity, err := sqliteguard.FileIdentity(providerPath)
	if err != nil {
		t.Fatal(err)
	}
	mappings := []sqliteguard.Mapping{{SourceIdentity: identity, SourceRoot: root, ProviderNamespace: namespace, RepoRoot: root}, {SourceIdentity: providerIdentity, SourceRoot: root, ProviderNamespace: namespace, RepoRoot: root}}
	mapping, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	nativePlan := sqliteguard.Plan{ID: "handoff-plan", ProviderNamespace: namespace, RepoRoot: root, Mappings: mappings, MappingDigest: mapping, SourceFingerprint: public.MaintenanceBytesDigest(nil)}
	nativePayload := t06Payload("native-maintenance-m0-plan-v2", nativePlan)
	providerPayload := t06Payload("local-maintenance-plan-v1", map[string]any{"version": 2, "purpose": "ownership-transfer", "migration_id": "handoff-plan", "source_fingerprint": "", "mapping_digest": "", "mappings": []any{map[string]any{"source_identity": providerIdentity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}, map[string]any{"source_identity": identity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}}})
	prepare := func(owner, id, session string, payload public.MaintenancePayload) public.MaintenanceRequest {
		return public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: owner, StoreID: id, Root: root}, Plan: public.MaintenancePlanRef{PlanID: "handoff-plan", ManifestDigest: public.MaintenanceBytesDigest(nil), Digest: payload.Digest}, SessionID: session, Epoch: "0", PrincipalID: fmt.Sprintf("uid:%d", os.Geteuid())}, Prepare: true, Limit: 64, Payload: payload, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	}
	f.np = prepare("native-history", identity, "handoff-session", nativePayload)
	f.pp = prepare("provider", namespace, "handoff-session", providerPayload)
	host, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	request := maintenance.ProjectCensusRequest{SourceIdentity: identity, ProjectRoot: root, Coordinator: procidentity.NativeProcess{Identity: procidentity.Identity{Exe: host}}}
	if fullHost {
		table, e := procidentity.CaptureIndependentTable(t.Context())
		if e != nil {
			t.Fatalf("BLOCKED: native handoff census unavailable: %v", e)
		}
		request.Host = table.Host
		for _, row := range table.Processes {
			if row.Process.PID == os.Getpid() {
				request.Coordinator = row
			}
		}
	}
	lateRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(lateRoot, "runtime-B"), 0700); err != nil {
		t.Fatal(err)
	}
	lateLayout, err := runtimepath.Resolve(filepath.Join(lateRoot, "runtime-B"), "")
	if err != nil {
		t.Fatal(err)
	}
	f.late = adhoclease.Config{Path: f.path, Layout: lateLayout, IssuerDirectory: filepath.Join(lateRoot, "absent-parent", "issuer")}
	if _, err = maintenance.NewRegistry(filepath.Join(lateLayout.Root, "cohorts")); err != nil {
		t.Fatal(err)
	}
	f.selected = NativeM0Selection{Path: f.path, Adhoc: cfg, Census: request, CacheRoot: filepath.Join(root, "absent-cache")}
	f.native, err = t06OpenNative(t.Context(), f.selected, f.np, probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := f.native.Close(); e != nil {
			t.Error(e)
		}
	})
	registry, err := maintenance.NewRegistry(filepath.Join(runtimeRoot, "cohorts"))
	if err != nil {
		t.Fatal(err)
	}
	intent := maintenance.Intent{ID: "handoff", Digest: public.MaintenanceBytesDigest([]byte("handoff")), Interests: []maintenance.Interest{{Root: root, Sources: []string{identity, providerIdentity}}}}
	f.intent, err = registry.Acquire(t.Context(), intent)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.intent.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := f.intent.Close(); e != nil {
			t.Error(e)
		}
	})
	f.provider = &t06Provider{t: t, selected: ownerSelection{DBPath: providerPath, ProjectRoot: root, Namespace: namespace, Plan: providerPayload}, target: f.pp.Session.Target, discovery: f.pp}
	return f
}
func (f *t06Fixture) prepare(t *testing.T) *PreparedM0Handoff {
	t.Helper()
	nb, pb := f.np, f.pp
	nb.Prepare, nb.Limit, nb.OperationID = false, 0, "native-begin"
	pb.Prepare, pb.Limit, pb.OperationID = false, 0, "provider-begin"
	prepared, err := PrepareM0Handoff(t.Context(), f.native, f.provider, f.intent, maintenance.Census{Complete: true}, f.np, f.pp, nb, pb)
	if err != nil {
		t.Fatal("four observations did not bind two owner sessions", err)
	}
	return prepared
}

type t06Provider struct {
	t             *testing.T
	selected      ownerSelection
	target        public.MaintenanceTarget
	starts, joins int
	discovery     public.MaintenanceRequest
	beforeBegin   func()
}
type t06Endpoint struct {
	writer      *transport.Writer
	reader      *transport.Reader
	discovery   public.MaintenanceRequest
	target      public.MaintenanceTarget
	next        int
	beforeBegin func()
}

func (e *t06Endpoint) Preflight(method string, p public.MaintenanceRequest) error {
	_, err := public.EncodeMaintenanceParams(method, p)
	return err
}
func (e *t06Endpoint) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	result, err := e.Call(ctx, public.MethodMaintenanceSessionState, e.discovery)
	if err != nil {
		return public.MaintenanceTarget{}, err
	}
	return result.Session.Target, nil
}

func (e *t06Endpoint) Call(_ context.Context, method string, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	if method == public.MethodMaintenanceSessionBegin && e.beforeBegin != nil {
		e.beforeBegin()
	}
	raw, err := public.EncodeMaintenanceParams(method, p)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	e.next++
	id := fmt.Sprintf("handoff-%d", e.next)
	if err = e.writer.WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: id}); err != nil {
		return public.MaintenanceResult{}, err
	}
	frame, err := e.reader.ReadFrame()
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		return public.MaintenanceResult{}, err
	}
	if response.RequestID != id {
		return public.MaintenanceResult{}, errors.New("framed request binding changed")
	}
	if response.Error != nil {
		return public.MaintenanceResult{}, response.Error
	}
	return public.DecodeMaintenanceResponse(method, p, response.Result)
}
func (p *t06Provider) WithEndpoint(ctx context.Context, accept func(M0Endpoint) error) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, err := ownerCommand(ctx, "serve", p.selected)
	if err != nil {
		return err
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return errors.Join(err, input.Close())
	}
	var stderr ownerDiagnostics
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return errors.Join(err, input.Close(), output.Close())
	}
	p.starts++
	var returned atomic.Bool
	cleanup := sync.OnceValue(func() error {
		closeErr := input.Close()
		fallback := time.AfterFunc(execproc.CLIWaitDelay, cancel)
		waitErr := cmd.Wait()
		fallback.Stop()
		cancel()
		_ = output.Close()
		p.joins++
		if p.selected.OnJoin != nil {
			p.selected.OnJoin(cmd, stderr.String())
		}
		if waitErr != nil {
			waitErr = fmt.Errorf("provider child exit=%v stderr=%q", waitErr, stderr.String())
		}
		return errors.Join(closeErr, waitErr)
	})
	p.t.Cleanup(func() {
		if e := cleanup(); e != nil && !returned.Load() {
			p.t.Error(e)
		}
	})
	defer func() { err = errors.Join(err, cleanup()) }()
	err = func() error {
		endpoint := &t06Endpoint{writer: transport.NewWriter(input), reader: transport.NewReader(output), target: p.target, beforeBegin: p.beforeBegin, discovery: p.discovery}
		if err = ownerReadiness(ctx, p.selected.ReadyWithin, func() { cancel(); _ = input.Close(); _ = output.Close() }, func() error {
			if err = endpoint.writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion, Capabilities: map[string]bool{}}); err != nil {
				return err
			}
			frame, err := endpoint.reader.ReadFrame()
			if err != nil {
				return err
			}
			var ready transport.InitResponse
			if err = json.Unmarshal(frame, &ready); err != nil {
				return err
			}
			if ready.Type != transport.TypeInitResponse || ready.ProtocolVersion != transport.ProtocolVersion {
				return errors.New("provider readiness acknowledgement unavailable")
			}
			return nil
		}); err != nil {
			return err
		}

		return accept(endpoint)
	}()
	returned.Store(true)
	return err
}

func t06OpenNative(ctx context.Context, selected NativeM0Selection, prepare public.MaintenanceRequest, probe *t06Probe) (*NativeM0, error) {
	if err := escalation.PreflightM0Profile(prepare.Payload, public.MethodMaintenanceSessionState, prepare); err != nil {
		return nil, err
	}
	if err := m0Principal(public.MethodMaintenanceSessionState, prepare); err != nil {
		return nil, err
	}
	if selected.Path != selected.Adhoc.Path || !filepath.IsAbs(selected.Path) || filepath.Clean(selected.Path) != selected.Path || selected.Census.SourceIdentity != prepare.Session.Target.StoreID || selected.Census.ProjectRoot != prepare.Session.Target.Root {
		return nil, m0HandoffRefusal(public.MethodMaintenanceSessionState, prepare, errors.New("native selection mismatch"))
	}
	frozen, err := m0Freeze(public.MethodMaintenanceSessionState, prepare)
	if err != nil {
		return nil, err
	}
	plan, err := escalation.DecodeM0Plan(frozen.Payload)
	if err != nil {
		return nil, err
	}
	selected.Census.Launches = append([]maintenance.ProjectLaunch{}, selected.Census.Launches...)
	selected.Census, err = ConfigureProjectCensus(ctx, selected.Census, selected.CacheRoot)
	if err != nil {
		return nil, err
	}
	n := &NativeM0{selected: selected, prepare: frozen, plan: plan}
	realQuiescence := n.quiescence
	ports := escalation.M0NativePorts{Admission: n.captureAdmission, Adhoc: n.observeAdhoc, Quiescence: func(method string, p public.MaintenanceRequest) error {
		err := realQuiescence(method, p)
		if err != nil {
			probe.last = err
			return err
		}
		if method == public.MethodMaintenanceSessionBegin {
			probe.completed++
			if probe.barrier != nil {
				return probe.barrier()
			}
		}
		return nil
	}}
	n.owner, err = escalation.OpenM0Owner(ctx, selected.Path, frozen, ports)
	if err != nil {
		return nil, err
	}
	return n, nil
}

type t06Probe struct {
	barrier   func() error
	completed int
	last      error
}

const t06FullHostReason = "full-host census disabled: set WEFT_NATIVE_CENSUS_FULLHOST=1"

func t06FullHostGate(value string, skip func(string)) {
	if value != "1" {
		skip(t06FullHostReason)
	}
}
func t06FullHost(t *testing.T) {
	t.Helper()
	t06FullHostGate(os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST"), func(reason string) { t.Skip(reason) })
}
func TestM0T06FullHostGate(t *testing.T) {
	for _, value := range []string{"", "0", "true", "1"} {
		calls := []string{}
		t06FullHostGate(value, func(s string) { calls = append(calls, s) })
		want := []string{t06FullHostReason}
		if value == "1" {
			want = []string{}
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatal("T06 full-host gate changed", value, calls)
		}
	}
	// Exercise the actual qualification and named Skip, including the available path.
	t.Setenv("WEFT_NATIVE_CENSUS_FULLHOST", "")
	var unavailable *testing.T
	t.Run("unset", func(t *testing.T) { unavailable = t; t06FullHost(t); t.Fatal("T06 full-host skip changed into pass") })
	if unavailable == nil || !unavailable.Skipped() {
		t.Fatal("T06 full-host skip changed into pass")
	}
	t.Setenv("WEFT_NATIVE_CENSUS_FULLHOST", "1")
	t.Run("available", func(t *testing.T) { t06FullHost(t) })
}

func TestM0T06DrainedSchemaAndUnfencedEnrollment(t *testing.T) {
	f := newT06Fixture(t, false, &t06Probe{})
	result, err := f.native.Call(t.Context(), public.MethodMaintenanceSessionState, f.np)
	if err != nil || !result.Prepared || len(result.Sources) != 3 {
		t.Fatal("schema-2 complete preparation failed", result, err)
	}
	child := t06StartChild(t, f.late)
	if msg := child.receive(t); !msg.Ready || !msg.Eligible {
		t.Fatal("schema-2 closed-read readiness failed", msg)
	}
	child.send(t, "attempt")
	msg := child.receive(t)
	if !msg.Created || msg.Refused || msg.Issuer == "" {
		t.Fatal("unfenced enrollment did not create genuine authority", msg)
	}
	child.close(t)
	t.Log("REACHED: actual schema-2 observation, closed eligibility read and unfenced native enrollment")
}
func TestM0T06PendingBeforeMkdirObstructsPreparation(t *testing.T) {
	probe := &t06Probe{}
	f := newT06Fixture(t, false, probe)
	_ = f.prepare(t)
	child := t06StartChild(t, f.late)
	if msg := child.receive(t); !msg.Ready || !msg.Eligible {
		t.Fatal(msg)
	}
	child.send(t, "pending")
	msg := child.receive(t)
	child.close(t)
	if !msg.Refused {
		t.Fatal("pending fixture did not stop before mkdir", msg)
	}
	t06NoEffects(t, f.late)
	if t06Pending(t, f.path) != 1 {
		t.Fatal("pending enrollment was not durably recorded before mkdir")
	}
	_, err := f.native.Call(t.Context(), public.MethodMaintenanceSessionState, f.np)
	var refusal *SourceRefusal
	if err == nil || !errors.As(err, &refusal) || refusal.Kind != "maintenance_recovery_required" || probe.completed != 0 {
		t.Fatal("pending enrollment did not obstruct real source preparation", err, probe.completed)
	}
	t.Log("REACHED: durable pending receipt before parent mkdir obstructs real M0 preparation")
}
func TestM0TwoRuntimeSameSourceEnrollmentExclusion(t *testing.T) {
	t06FullHost(t)
	t06LogCoordinatorImage(t)
	probe := &t06Probe{}
	f := newT06Fixture(t, true, probe)
	prepared := f.prepare(t)
	if f.selected.Adhoc.Layout.Root == f.late.Layout.Root {
		t.Fatal("two runtimes share one index")
	}
	var child *t06Child
	events := []string{}
	probe.barrier = func() error {
		events = append(events, "real-check-complete")
		if _, e := os.Stat(filepath.Join(f.selected.Adhoc.Layout.Root, "cohorts", "index.json")); e != nil {
			return e
		}
		child = t06StartChild(t, f.late)
		msg := child.receive(t)
		if !msg.Ready || !msg.Eligible || !msg.IndexAbsent {
			return fmt.Errorf("late child closed-read readiness: %+v", msg)
		}
		events = append(events, "closed-read-ready")
		return nil
	}
	f.provider.beforeBegin = func() {
		if child == nil || probe.completed != 1 {
			t.Fatal("late-starter barrier not entered")
		}
		state, err := f.native.owner.State(t.Context())
		if err != nil || state.Phase != "maintenance" {
			t.Fatal("native durable fence not committed", state, err)
		}
		events = append(events, "native-commit")
		child.send(t, "attempt")
		msg := child.receive(t)
		// This oracle precedes SQL-error interpretation, so an untouched later fence
		// cannot mask H10's separately mutated B parent creator.
		t06NoEffects(t, f.late)
		if msg.Created {
			t.Fatal("late runtime created authority state before refusal")
		}
		if !msg.Refused || msg.Session != "handoff-session" || t06Pending(t, f.path) != 0 {
			t.Fatal("late starter lacked actual source-fence refusal", msg)
		}
		events = append(events, "late-effect-refused")
	}
	reached := false
	err := BeginM0Handoff(t.Context(), prepared, func(_ M0Endpoint, _ M0Endpoint, n, p public.MaintenanceResult) error {
		if len(n.Checkpoints) != 3 || len(p.Checkpoints) != 1 {
			return errors.New("late test did not commit two real owner sessions")
		}
		reached = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reached || probe.completed != 1 || !reflect.DeepEqual(events, []string{"real-check-complete", "closed-read-ready", "native-commit", "late-effect-refused"}) {
		t.Fatal("late-starter barrier not entered", events)
	}
	// End A's actual owner connection lifetime, then retry B through fresh real
	// operation connections. The durable fence, not the old connection, refuses it.
	if err = f.native.Close(); err != nil {
		t.Fatal(err)
	}
	child.send(t, "attempt")
	msg := child.receive(t)
	t06NoEffects(t, f.late)
	if msg.Created || !msg.Refused || msg.Session != "handoff-session" || t06Pending(t, f.path) != 0 {
		t.Fatal("late runtime created authority state before refusal", msg)
	}
	child.close(t)
	t.Log("REACHED: real census -> B closed read -> native commit -> refusal, including after owner close")
}
func TestM0T06BarrierInvokesRealPreflight(t *testing.T) {
	t06FullHost(t)
	probe := &t06Probe{}
	f := newT06Fixture(t, true, probe)
	prepared := f.prepare(t)
	// A known live copy of the test executable is a real positive image blocker.
	// Its enrollment reader is already closed before the ready acknowledgement.
	child := t06StartChild(t, f.late)
	if msg := child.receive(t); !msg.Ready {
		t.Fatal(msg)
	}
	barrier := false
	probe.barrier = func() error { barrier = true; return nil }
	err := BeginM0Handoff(t.Context(), prepared, func(M0Endpoint, M0Endpoint, public.MaintenanceResult, public.MaintenanceResult) error {
		t.Fatal("real blocker began an owner session")
		return nil
	})
	var original *transport.ProtocolError
	var returned *transport.ProtocolError
	wantPID := " pid=" + strconv.Itoa(child.cmd.Process.Pid)
	if err != nil && errors.As(err, &returned) && strings.Contains(returned.Message, " pid=") && !strings.HasSuffix(returned.Message, wantPID) {
		t.Fatalf("BLOCKED: another native obstruction precedes target%s: %v", wantPID, err)
	}
	if err == nil || barrier || probe.completed != 0 || !errors.As(probe.last, &original) || !errors.As(err, &returned) || original != returned || !strings.HasSuffix(returned.Message, wantPID) {
		t.Fatal("T06 real preflight error changed or barrier preceded check", err, probe.last)
	}
	state, e := f.native.owner.State(t.Context())
	if e != nil || state.Phase != "legacy" || f.provider.starts != 1 || f.provider.joins != 1 {
		t.Fatal("real blocker began an owner prefix", state, e)
	}
	t06NoEffects(t, f.late)
	child.close(t)
	t.Log("REACHED: real image blocker, original typed error unchanged, zero barrier and zero Begins")
}
func t06NoEffects(t *testing.T, cfg adhoclease.Config) {
	t.Helper()
	if _, err := os.Lstat(filepath.Dir(cfg.IssuerDirectory)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("late runtime created authority state before refusal", err)
	}
}
func t06Pending(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	var n int
	if err = db.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), "SELECT count(*) FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type t06ChildSpec struct{ Path, Runtime, Issuer string }
type t06ChildMessage struct {
	Ready, Eligible, Created, Refused, IndexAbsent bool
	Session, Issuer, Cause                         string
}
type t06Child struct {
	cmd     *exec.Cmd
	input   io.WriteCloser
	decoder *json.Decoder
	stderr  bytes.Buffer
	cancel  context.CancelFunc
	closed  bool
}

func t06StartChild(t *testing.T, cfg adhoclease.Config) *t06Child {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if selected := os.Getenv("GO_WEFT_TEST_M0_ENROLLMENT_CHILD"); selected != "" {
		if !filepath.IsAbs(selected) {
			t.Fatal("late child binary must be absolute")
		}
		exe = selected
	}
	raw, err := json.Marshal(t06ChildSpec{cfg.Path, cfg.Layout.Root, cfg.IssuerDirectory})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	c := &t06Child{cancel: cancel}
	//nolint:gosec // G702: 3A test-only absolute Go binary selected by the lane harness; fixed helper argv, no shell.
	c.cmd = exec.CommandContext(ctx, exe, "-test.run=^TestM0TwoRuntimeEnrollmentHelper$", "--", "m0-late-enrollment", string(raw))
	execproc.ConfigureCommand(c.cmd)
	c.cmd.Env = append(os.Environ(), "WEFT_RUNTIME_ROOT="+cfg.Layout.Root)
	c.input, err = c.cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := c.cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	c.decoder = json.NewDecoder(output)
	c.cmd.Stderr = &c.stderr
	if err = c.cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { c.close(t) })
	return c
}
func (c *t06Child) send(t *testing.T, s string) {
	t.Helper()
	if _, err := fmt.Fprintln(c.input, s); err != nil {
		t.Fatal("late child input failed", err)
	}
}
func (c *t06Child) receive(t *testing.T) t06ChildMessage {
	t.Helper()
	var msg t06ChildMessage
	if err := c.decoder.Decode(&msg); err != nil {
		c.cancel()
		status := c.cmd.Wait()
		c.closed = true
		t.Fatalf("late child died: status=%v stderr=%q read=%v", status, c.stderr.String(), err)
	}
	return msg
}
func (c *t06Child) close(t *testing.T) {
	t.Helper()
	if c.closed {
		return
	}
	c.closed = true
	e := c.input.Close()
	status := c.cmd.Wait()
	c.cancel()
	if e != nil || status != nil {
		t.Errorf("late child exit=%v input=%v stderr=%q", status, e, c.stderr.String())
	}
}
func TestM0TwoRuntimeEnrollmentHelper(t *testing.T) {
	for i, arg := range os.Args {
		if arg != "m0-late-enrollment" || i+1 >= len(os.Args) {
			continue
		}
		var spec t06ChildSpec
		if err := json.Unmarshal([]byte(os.Args[i+1]), &spec); err != nil {
			t.Fatal(err)
		}
		layout, err := runtimepath.Resolve(spec.Runtime, "")
		if err != nil {
			t.Fatal(err)
		}
		cfg := adhoclease.Config{Path: spec.Path, Layout: layout, IssuerDirectory: spec.Issuer}
		if err = os.Setenv("WEFT_RUNTIME_ROOT", spec.Runtime); err != nil {
			t.Fatal(err)
		}
		if _, e := os.Lstat(filepath.Join(layout.Root, "cohorts", "index.json")); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("B unexpectedly sees a runtime intent index", e)
		}
		eligible, err := adhoclease.EnrollmentEligible(t.Context(), cfg) // real API closes its read before returning (enroll.go:43–74).
		if err != nil {
			t.Fatal("safe closed eligibility read failed", err)
		}
		emit := func(m t06ChildMessage) {
			if err := json.NewEncoder(os.Stdout).Encode(m); err != nil {
				t.Fatal(err)
			}
		}
		emit(t06ChildMessage{Ready: true, Eligible: eligible, IndexAbsent: true})
		input := bufio.NewScanner(os.Stdin)
		for input.Scan() {
			command := input.Text()
			var issuer adhoclease.IssuerEnrollment
			// Real preparation retains pending before the parent creator; real EnrollIssuer
			// uses that scoped receipt (source_preparation.go:91–103; enroll.go:162–169).
			e := adhoclease.WithEnrollmentPreparation(t.Context(), cfg, func() error {
				if command == "pending" {
					return errors.New("test stopped after pending before mkdir")
				}
				return os.MkdirAll(filepath.Dir(cfg.IssuerDirectory), 0700)
			}, func(scoped context.Context) error {
				var e error
				issuer, e = adhoclease.EnrollIssuer(scoped, cfg, false)
				return e
			})
			var refusal *sqliteguard.MaintenanceError
			msg := t06ChildMessage{Refused: e != nil, Issuer: issuer.IssuerID}
			if errors.As(e, &refusal) {
				msg.Session = refusal.SessionID
			}
			if e != nil {
				msg.Cause = e.Error()
			}
			_, statErr := os.Lstat(filepath.Dir(cfg.IssuerDirectory))
			msg.Created = !errors.Is(statErr, os.ErrNotExist)
			emit(msg)
		}
		if err = input.Err(); err != nil {
			t.Fatal(err)
		}
		return
	}
}

func t06Source(t *testing.T, name string) []byte {
	t.Helper()
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("T06 source path unavailable")
	}
	b, e := os.ReadFile(filepath.Join(filepath.Dir(here), name))
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func t06ASTText(n ast.Node) string {
	var b bytes.Buffer
	if err := printer.Fprint(&b, token.NewFileSet(), n); err != nil {
		return ""
	}
	return b.String()
}
func t06Composition(production, fixture []byte) error {
	fail := func() error { return errors.New("T06 quiescence composition bypass") }
	parse := func(body []byte) (*ast.File, map[string]string, error) {
		f, e := parser.ParseFile(token.NewFileSet(), "owner.go", body, 0)
		imports := map[string]string{}
		if e == nil {
			for _, i := range f.Imports {
				p, e := strconv.Unquote(i.Path.Value)
				if e != nil {
					return nil, nil, e
				}
				alias := filepath.Base(p)
				if i.Name != nil {
					alias = i.Name.Name
				}
				imports[alias] = p
			}
		}
		return f, imports, e
	}
	pf, pi, e := parse(production)
	if e != nil {
		return e
	}
	ff, fi, e := parse(fixture)
	if e != nil {
		return e
	}
	find := func(f *ast.File, name string) *ast.FuncDecl {
		for _, d := range f.Decls {
			if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == name {
				return f
			}
		}
		return nil
	}
	actual := find(pf, "OpenInactiveNativeM0")
	wrapped := find(ff, "t06OpenNative")
	if actual == nil || wrapped == nil {
		return fail()
	}
	inspect := func(fn *ast.FuncDecl, imports map[string]string) (map[string]ast.Expr, map[string]int, []*ast.CallExpr) {
		aliases := map[string]ast.Expr{}
		writes := map[string]int{}
		calls := []*ast.CallExpr{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						writes[id.Name]++
						if i < len(x.Rhs) {
							aliases[id.Name] = x.Rhs[i]
						}
					}
				}
			case *ast.CallExpr:
				calls = append(calls, x)
			}
			return true
		})
		return aliases, writes, calls
	}
	pa, _, pc := inspect(actual, pi)
	fa, fw, fc := inspect(wrapped, fi)
	if fw["ports"] != 1 || fw["n"] != 1 || fa["ConfigureProjectCensus"] != nil {
		return fail()
	}
	for alias := range fi {
		if fw[alias] != 0 {
			return fail()
		}
	}
	resolve := func(expr ast.Expr, aliases map[string]ast.Expr) ast.Expr {
		seen := map[string]bool{}
		for {
			v, ok := expr.(*ast.Ident)
			if !ok || aliases[v.Name] == nil || seen[v.Name] {
				return expr
			}
			seen[v.Name] = true
			expr = aliases[v.Name]
		}
	}
	qualified := func(expr ast.Expr, imports map[string]string) string {
		if s, ok := expr.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok {
				return imports[id.Name] + "." + s.Sel.Name
			}
		}
		return t06ASTText(expr)
	}
	owner := "wefthq.dev/weft/internal/daemon/escalation"
	// Compare real API arguments and result bindings, not merely the occurrence
	// of a call whose result could be discarded or replaced by a local stand-in.
	normalize := func(expr ast.Expr, imports map[string]string) string {
		text := t06ASTText(expr)
		for alias, path := range imports {
			text = strings.ReplaceAll(text, alias+".", path+".")
		}
		return text
	}
	required := []string{owner + ".PreflightM0Profile", "m0Principal", "m0Freeze", owner + ".DecodeM0Plan", "ConfigureProjectCensus", owner + ".OpenM0Owner"}
	for _, api := range required {
		var a, b *ast.CallExpr
		ac, bc := 0, 0
		for _, c := range pc {
			if qualified(c.Fun, pi) == api {
				a = c
				ac++
			}
		}
		for _, c := range fc {
			if qualified(c.Fun, fi) == api {
				b = c
				bc++
			}
		}
		if ac != 1 || bc != 1 || len(a.Args) != len(b.Args) {
			return fail()
		}
		for i := range a.Args {
			if api == owner+".OpenM0Owner" && i == 3 {
				continue
			}
			if normalize(a.Args[i], pi) != normalize(b.Args[i], fi) {
				return fail()
			}
		}
	}
	bindingOK, openBindingOK := false, false
	badBinding := false
	ast.Inspect(wrapped.Body, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				text := t06ASTText(lhs)
				if text == "selected.Census" {
					if len(x.Rhs) == 1 && len(x.Lhs) == 2 {
						if c, ok := x.Rhs[0].(*ast.CallExpr); ok && qualified(c.Fun, fi) == "ConfigureProjectCensus" {
							bindingOK = true
							continue
						}
					}
					bindingOK = false
					badBinding = true
				}
				if strings.HasPrefix(text, "selected.Census.") && text != "selected.Census.Launches" || strings.HasPrefix(text, "n.selected") {
					badBinding = true
				}
				if text == "n.owner" {
					if len(x.Rhs) == 1 && len(x.Lhs) == 2 {
						if c, ok := x.Rhs[0].(*ast.CallExpr); ok && qualified(c.Fun, fi) == owner+".OpenM0Owner" {
							openBindingOK = true
						}
					}
				}
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "Begin" || x.Sel.Name == "BeginSession" {
				badBinding = true
			}
		}
		return true
	})
	if !bindingOK || !openBindingOK || badBinding {
		return fail()
	}

	var prodPorts, fixturePorts *ast.CompositeLit
	for _, v := range []struct {
		calls   []*ast.CallExpr
		imports map[string]string
		aliases map[string]ast.Expr
		ports   **ast.CompositeLit
	}{{pc, pi, pa, &prodPorts}, {fc, fi, fa, &fixturePorts}} {
		config, open := 0, 0
		for _, c := range v.calls {
			q := qualified(c.Fun, v.imports)
			if q == "ConfigureProjectCensus" {
				config++
			}
			if q == owner+".OpenM0Owner" {
				open++
				if len(c.Args) != 4 {
					return fail()
				}
				*v.ports, _ = resolve(c.Args[3], v.aliases).(*ast.CompositeLit)
			}
			if strings.HasSuffix(q, ".BeginSession") || strings.HasSuffix(q, ".Begin") {
				return fail()
			}
		}
		if config != 1 || open != 1 || *v.ports == nil || qualified((*v.ports).Type, v.imports) != owner+".M0NativePorts" {
			return fail()
		}
	}
	fields := func(lit *ast.CompositeLit) map[string]ast.Expr {
		m := map[string]ast.Expr{}
		for _, el := range lit.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if id, ok := kv.Key.(*ast.Ident); ok {
					m[id.Name] = kv.Value
				}
			}
		}
		return m
	}
	pp, fp := fields(prodPorts), fields(fixturePorts)
	if len(pp) != 3 || len(fp) != 3 {
		return fail()
	}
	method := func(x ast.Expr, aliases map[string]ast.Expr) string {
		s, ok := resolve(x, aliases).(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		receiver := resolve(s.X, aliases)
		u, ok := receiver.(*ast.UnaryExpr)
		if !ok || u.Op != token.AND {
			return ""
		}
		lit, ok := u.X.(*ast.CompositeLit)
		if !ok || t06ASTText(lit.Type) != "NativeM0" {
			return ""
		}
		return s.Sel.Name
	}
	for _, key := range []string{"Admission", "Adhoc"} {
		if method(fp[key], fa) != method(pp[key], pa) || method(fp[key], fa) == "" {
			return fail()
		}
	}
	wrapper, ok := resolve(fp["Quiescence"], fa).(*ast.FuncLit)
	if !ok || len(wrapper.Body.List) < 3 {
		return fail()
	}
	first, ok := wrapper.Body.List[0].(*ast.AssignStmt)
	if !ok || len(first.Lhs) != 1 || len(first.Rhs) != 1 || t06ASTText(first.Lhs[0]) != "err" {
		return fail()
	}
	call, ok := first.Rhs[0].(*ast.CallExpr)
	if !ok || len(call.Args) != 2 || t06ASTText(call.Args[0]) != "method" || t06ASTText(call.Args[1]) != "p" || method(call.Fun, fa) != method(pp["Quiescence"], pa) {
		return fail()
	}
	alias, ok := call.Fun.(*ast.Ident)
	if !ok || fw[alias.Name] != 1 {
		return fail()
	}
	guard, ok := wrapper.Body.List[1].(*ast.IfStmt)
	if !ok || t06ASTText(guard.Cond) != "err != nil" || guard.Else != nil || len(guard.Body.List) == 0 {
		return fail()
	}
	returned, ok := guard.Body.List[len(guard.Body.List)-1].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 || t06ASTText(returned.Results[0]) != "err" {
		return fail()
	}
	success, ok := wrapper.Body.List[2].(*ast.IfStmt)
	if !ok || t06ASTText(success.Cond) != "method == public.MethodMaintenanceSessionBegin" || success.Else != nil {
		return fail()
	}
	barriers := 0
	ast.Inspect(success, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && t06ASTText(c.Fun) == "probe.barrier" {
			barriers++
		}
		return true
	})
	if barriers != 1 {
		return fail()
	}
	// Both constructor paths bind the same selected/frozen/plan NativeM0; no late
	// port/config rebinding is permitted after construction or preparation.
	for _, a := range []map[string]ast.Expr{pa, fa} {
		x := resolve(&ast.Ident{Name: "n"}, a)
		if t06ASTText(x) != "&NativeM0{selected: selected, prepare: frozen, plan: plan}" {
			return fail()
		}
	}
	bad := false
	ast.Inspect(wrapped.Body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for _, l := range a.Lhs {
				if s, ok := l.(*ast.SelectorExpr); ok && s.Sel.Name == "Quiescence" {
					bad = true
				}
			}
		}
		return true
	})
	if bad {
		return fail()
	}
	return nil
}
func t06CheckProductionComposition(t *testing.T) {
	t.Helper()
	if err := t06Composition(t06Source(t, "handoff.go"), t06Source(t, "handoff_two_runtime_test.go")); err != nil {
		t.Fatal(err)
	}
}
func TestM0T06QuiescenceComposition(t *testing.T) {
	t06CheckProductionComposition(t)
	production, fixture := t06Source(t, "handoff.go"), t06Source(t, "handoff_two_runtime_test.go")
	for _, fault := range []struct{ old, new string }{
		{"\n\tselected.Census, err = ConfigureProjectCensus(ctx, selected.Census, selected.CacheRoot)", "\n\t_, err = ConfigureProjectCensus(ctx, selected.Census, selected.CacheRoot)"},
		{"\n\t\terr := realQuiescence(method, p)", "\n\t\terr := error(nil)"},
		{"\n\tports := escalation.M0NativePorts{Admission: n.captureAdmission, Adhoc: n.observeAdhoc, Quiescence: func(method string, p public.MaintenanceRequest) error {", "\n\tports := escalation.M0NativePorts{Admission: n.captureAdmission, Adhoc: n.observeAdhoc, Quiescence: func(method string, p public.MaintenanceRequest) error { return nil;"},
		{"\n\t\t\tprobe.last = err\n\t\t\treturn err", "\n\t\t\tprobe.last = err\n\t\t\treturn nil"},
	} {
		if bytes.Count(fixture, []byte(fault.old)) != 1 {
			t.Fatal("T06 composition fault site is not unique", fault.old)
		}
		if err := t06Composition(production, bytes.Replace(fixture, []byte(fault.old), []byte(fault.new), 1)); err == nil {
			t.Fatal("T06 quiescence composition bypass", fault.old)
		}
	}
}

func t06LogCoordinatorImage(t *testing.T) {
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

type ownerSelection struct {
	ParentContext context.Context           `json:"-"`
	CloseWithin   time.Duration             `json:"-"`
	OnJoin        func(*exec.Cmd, string)   `json:"-"`
	DBPath        string                    `json:"db_path"`
	ProjectRoot   string                    `json:"project_root"`
	Namespace     string                    `json:"namespace"`
	Plan          public.MaintenancePayload `json:"plan"`
	WorkerID      string                    `json:"worker_id,omitempty"`
	Fault         string                    `json:"fault,omitempty"`
	ReadyWithin   time.Duration             `json:"-"`
}
type ownerDiagnostics struct {
	mu   sync.Mutex
	data []byte
}

func (o *ownerDiagnostics) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(o.data) < 32768 {
		o.data = append(o.data, p[:min(n, 32768-len(o.data))]...)
	}
	return n, nil
}
func (o *ownerDiagnostics) String() string { o.mu.Lock(); defer o.mu.Unlock(); return string(o.data) }
func ownerCommand(ctx context.Context, mode string, selected ownerSelection) (*exec.Cmd, error) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	if !filepath.IsAbs(binary) || filepath.Base(binary) != "owner.test" {
		return nil, errors.New("owner helper artifact unavailable")
	}
	selected.Plan.Data = append([]byte(nil), selected.Plan.Data...)
	raw, err := json.Marshal(struct {
		Version int    `json:"version"`
		Mode    string `json:"mode"`
		ownerSelection
	}{1, mode, selected})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestM0OwnerFixtureHelper$") // #nosec G702 -- executes the owner helper test binary that TestMain built; the absolute path is validated (filepath.IsAbs, base owner.test) and the argv is a fixed -test.run selector, never a shell.
	cmd.Env = append(os.Environ(), "GO_WEFT_TEST_M0_OWNER_HELPER=1", "GO_WEFT_TEST_M0_OWNER_CONFIG="+string(raw))
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	return cmd, nil
}
func ownerBootstrap(ctx context.Context, path, root, worker string) (string, error) {
	return ownerBootstrapCall(ctx, ownerSelection{DBPath: path, ProjectRoot: root, WorkerID: worker}, 30*time.Second)
}
func ownerBootstrapCall(ctx context.Context, selected ownerSelection, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd, err := ownerCommand(ctx, "bootstrap", selected)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "db_path": selected.DBPath, "project_root": selected.ProjectRoot, "worker_id": selected.WorkerID})
	if err != nil {
		return "", err
	}
	var input bytes.Buffer
	if err = transport.NewWriter(&input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: "owner-bootstrap", Params: raw}); err != nil {
		return "", err
	}
	cmd.Stdin = &input
	var output, stderr ownerDiagnostics
	cmd.Stdout = &output
	cmd.Stderr = &stderr
	defer func() {
		if selected.OnJoin != nil {
			selected.OnJoin(cmd, stderr.String())
		}
	}()
	// Run owns Start/Wait and the phase deadline includes successful join.
	if err = cmd.Run(); err != nil {
		return "", fmt.Errorf("owner helper bootstrap failed: %w stderr=%s", errors.Join(err, ctx.Err()), stderr.String())
	}
	frame, err := transport.NewReader(strings.NewReader(output.String())).ReadFrame()
	if err != nil {
		return "", err
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		return "", err
	}
	var result struct {
		Version        int    `json:"version"`
		Namespace      string `json:"namespace"`
		TerminalClosed bool   `json:"terminal_closed"`
	}
	if err = json.Unmarshal(response.Result, &result); err != nil {
		return "", err
	}
	if response.Type != transport.TypeResponse || response.RequestID != "owner-bootstrap" || response.Error != nil || result.Version != 1 || result.Namespace == "" || !result.TerminalClosed {
		return "", errors.New("owner helper bootstrap acknowledgement invalid")
	}
	return result.Namespace, nil
}
func ownerReadiness(ctx context.Context, limit time.Duration, stop func(), exchange func() error) error {
	if limit == 0 {
		limit = 20 * time.Second
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	done := make(chan error, 1)
	go func() { done <- exchange() }()
	select {
	case err := <-done:
		if err != nil {
			stop()
		}
		return err
	case <-ctx.Done():
		stop()
		<-done
		return ctx.Err()
	case <-timer.C:
		stop()
		<-done
		return errors.New("owner helper readiness deadline")
	}
}

func TestM0HelperAbsoluteLaunchInternal(t *testing.T) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	cmd, err := ownerCommand(t.Context(), "serve", ownerSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cmd.Path) || cmd.Path != binary || cmd.Args[0] != binary {
		t.Fatalf("helper launch path is not absolute: path=%q argv0=%q want=%q", cmd.Path, cmd.Args[0], binary)
	}
}
