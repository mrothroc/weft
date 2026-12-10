package m0inventory_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math"
	sqliteDriver "modernc.org/sqlite"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestMain(m *testing.M) { os.Exit(ownerFixtureMain(m.Run)) }

const m0FullHostReason = "full-host census disabled: set WEFT_NATIVE_CENSUS_FULLHOST=1"

func m0FullHostEnabled(value string) bool { return value == "1" }
func m0FullHostGate(value string, skip func(string)) {
	if !m0FullHostEnabled(value) {
		skip(m0FullHostReason)
	}
}
func requireM0FullHost(t *testing.T) {
	t.Helper()
	m0FullHostGate(os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST"), func(reason string) { t.Skip(reason) })
}

func TestM0HandoffFullHostGate(t *testing.T) {
	assertHandoffSkipWiring(t)
	for _, value := range []string{"", "0", "true", "1"} {
		calls := []string{}
		m0FullHostGate(value, func(reason string) { calls = append(calls, reason) })
		if value == "1" {
			if len(calls) != 0 {
				t.Fatal("available full-host path skipped", calls)
			}
		} else if !reflect.DeepEqual(calls, []string{m0FullHostReason}) {
			t.Fatal("disabled full-host path silently passed", value, calls)
		}
	}
}

func TestM0NativeSelectionRefusesBeforeOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "daemon.db")
	n, err := m0inventory.OpenInactiveNativeM0(t.Context(), m0inventory.NativeM0Selection{Path: path}, public.MaintenanceRequest{Version: 1})
	var refusal *transport.ProtocolError
	if n != nil || !errors.As(err, &refusal) || refusal.Code != "METHOD_NOT_SUPPORTED" {
		t.Fatal("partial maintenance profile accepted before Begin", err)
	}
	if _, err = os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsupported native selection created storage", err)
	}
}
func TestM0HandoffRequiresInvocation(t *testing.T) {
	if _, err := m0inventory.PrepareM0Handoff(t.Context(), nil, nil, nil, maintenance.Census{}, public.MaintenanceRequest{}, public.MaintenanceRequest{}, public.MaintenanceRequest{}, public.MaintenanceRequest{}); err == nil {
		t.Fatal("unbound handoff preparation accepted")
	}
	if err := m0inventory.BeginM0Handoff(t.Context(), nil, nil); err == nil {
		t.Fatal("unbound handoff Begin accepted")
	}
}

// The ordinary fixture exercises read-only preparation only. Coherent native
// coordinator evidence is captured separately by the full-host Begin arms.
type handoffFixture struct {
	root, path string
	native     *m0inventory.NativeM0
	selected   m0inventory.NativeM0Selection
	np, pp     public.MaintenanceRequest
	provider   *handoffProcess
	intent     *maintenance.IntentLock
}

func handoffPayload(format string, value any) public.MaintenancePayload {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return public.MaintenancePayload{Format: format, Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
}

func padHandoffRuntimeRoot(root string, target int) string {
	for len(root) < target {
		// A separator and a one-byte component can overshoot by one byte.
		n := min(120, max(1, target-len(root)-1))
		root = filepath.Join(root, strings.Repeat("r", n))
	}
	return root
}

func TestM0HandoffRuntimeRootPadding(t *testing.T) {
	const target = 128
	for _, tc := range []struct {
		name        string
		start, want int
	}{
		{"two-short", target - 2, target},
		{"one-short", target - 1, target + 1},
		{"at-target", target, target},
		{"component-cap-leaves-one", target - 122, target + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := string(filepath.Separator) + strings.Repeat("x", tc.start-1)
			if got := len(padHandoffRuntimeRoot(root, target)); got != tc.want {
				t.Errorf("padded runtime root length = %d, want %d", got, tc.want)
			}
		})
	}
}

func newHandoffFixture(t *testing.T, fullHost bool, shapes ...string) *handoffFixture {
	shape := "fresh"
	if len(shapes) > 0 {
		shape = shapes[0]
	}
	t.Helper()
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	f := &handoffFixture{root: root, path: filepath.Join(root, "daemon.db")}
	store, err := escalation.NewStore(f.path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if _, err = store.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "handoff-task", Question: "original", Options: []string{"yes", "no"}, Metadata: map[string]string{"original": "rich JSON"}}); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = store.Close(); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if strings.Contains(shape, "operator") || strings.Contains(shape, "long-path") {
		db, e := sql.Open("sqlite", f.path)
		if e != nil {
			t.Fatal(e)
		}
		script, e := os.ReadFile(filepath.Join(handoffRepository(t), "internal/testutil/adhoclegacy/journal.sql"))
		if e != nil {
			t.Fatal(e)
		}
		_, e = db.ExecContext(t.Context(), string(script))
		e = errors.Join(e, db.Close())
		if e != nil {
			t.Fatal(e)
		}
	}
	if _, _, err = admissionstore.New(f.path).Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "fixture", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "fixture-run" }); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	target := 0
	if strings.Contains(shape, "operator") {
		target = 386
	}
	if strings.Contains(shape, "long-path") {
		target = 914
	}
	runtimeRoot := padHandoffRuntimeRoot(filepath.Join(root, "runtime"), target)

	if err = os.MkdirAll(runtimeRoot, 0700); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	authority, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	cfg := adhoclease.Config{Path: f.path, Layout: layout, IssuerDirectory: filepath.Join(authority, "issuer")}
	adhoc, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = adhoc.Close(); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if strings.Contains(shape, "operator") || strings.Contains(shape, "long-path") {
		journal := admissionstore.New(f.path)
		record, _, e := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "history", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"history"}`)}, func() string { return "history-run" })
		if e != nil {
			t.Fatal(e)
		}
		admission, e := journal.Stamp(t.Context(), record, time.Now().UTC())
		if e != nil {
			t.Fatal(e)
		}
		source := filepath.Join(root, "source")
		if e = os.Mkdir(source, 0700); e != nil {
			t.Fatal(e)
		}
		authority, e := adhoclease.Open(t.Context(), cfg)
		if e != nil {
			t.Fatal(e)
		}
		for range 10 {
			grant, e := authority.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: source, TTL: time.Minute, Cadence: time.Second})
			if e != nil {
				t.Fatal(e)
			}
			if e = authority.Fence(t.Context(), grant); e != nil {
				t.Fatal(e)
			}
		}
		if e = authority.Close(); e != nil {
			t.Fatal(e)
		}
		authority, e = adhoclease.Open(t.Context(), cfg)
		if e != nil {
			t.Fatal(e)
		}
		if e = authority.Close(); e != nil {
			t.Fatal(e)
		}
	}
	providerPath := filepath.Join(root, "provider", "sdlc.db")
	// Existing public bootstrap/capabilities only; the host test imports no private provider package.
	namespace, err := ownerBootstrap(t.Context(), providerPath, root, "fixture")
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	identity, err := sqliteguard.FileIdentity(f.path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	providerIdentity, err := sqliteguard.FileIdentity(providerPath)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	mappings := []sqliteguard.Mapping{{SourceIdentity: identity, SourceRoot: root, ProviderNamespace: namespace, RepoRoot: root}, {SourceIdentity: providerIdentity, SourceRoot: root, ProviderNamespace: namespace, RepoRoot: root}}
	mapping, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	nativePlan := sqliteguard.Plan{ID: "handoff-plan", ProviderNamespace: namespace, RepoRoot: root, Mappings: mappings, MappingDigest: mapping, SourceFingerprint: public.MaintenanceBytesDigest(nil)}
	nativePayload := handoffPayload("native-maintenance-m0-plan-v2", nativePlan)
	providerPayload := handoffPayload("local-maintenance-plan-v1", map[string]any{"version": 2, "purpose": "ownership-transfer", "migration_id": "handoff-plan", "source_fingerprint": "", "mapping_digest": "", "mappings": []any{map[string]any{"source_identity": providerIdentity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}, map[string]any{"source_identity": identity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}}})
	prepare := func(owner, id, session string, payload public.MaintenancePayload) public.MaintenanceRequest {
		return public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: owner, StoreID: id, Root: root}, Plan: public.MaintenancePlanRef{PlanID: "handoff-plan", ManifestDigest: public.MaintenanceBytesDigest(nil), Digest: payload.Digest}, SessionID: session, Epoch: "0", PrincipalID: fmt.Sprintf("uid:%d", os.Geteuid())}, Prepare: true, Limit: 64, Payload: payload, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	}
	f.np = prepare("native-history", identity, "handoff-session", nativePayload)
	f.pp = prepare("provider", namespace, "handoff-session", providerPayload)
	host, err := os.Executable()
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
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
	f.selected = m0inventory.NativeM0Selection{Path: f.path, Adhoc: cfg, Census: request, CacheRoot: filepath.Join(root, "absent-cache")}
	f.native, err = m0inventory.OpenInactiveNativeM0(t.Context(), f.selected, f.np)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	switch shape {
	case "operator-layout-4149":
		calibrateHandoffWitnessAtLeast(t, f, 4149)
	case "long-path-5089":
		calibrateHandoffWitnessAtLeast(t, f, 5089)
	case "control-8337":
		calibrateHandoffWitnessAtLeast(t, f, 8337)
	}
	t.Cleanup(func() {
		if e := f.native.Close(); e != nil {
			t.Error(e)
		}
	})
	registry, err := maintenance.NewRegistry(filepath.Join(runtimeRoot, "cohorts"))
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	intent := maintenance.Intent{ID: "handoff", Digest: public.MaintenanceBytesDigest([]byte("handoff")), Interests: []maintenance.Interest{{Root: root, Sources: []string{identity, providerIdentity}}}}
	f.intent, err = registry.Acquire(t.Context(), intent)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = f.intent.Publish(t.Context()); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	t.Cleanup(func() {
		if e := f.intent.Close(); e != nil {
			t.Error(e)
		}
	})
	f.provider = &handoffProcess{t: t, selected: ownerSelection{DBPath: providerPath, ProjectRoot: root, Namespace: namespace, Plan: providerPayload}, target: f.pp.Session.Target, discovery: f.pp}
	return f
}
func (f *handoffFixture) prepare(t *testing.T) *m0inventory.PreparedM0Handoff {
	t.Helper()
	nb, pb := f.np, f.pp
	nb.Prepare, nb.Limit, nb.OperationID = false, 0, "native-begin"
	pb.Prepare, pb.Limit, pb.OperationID = false, 0, "provider-begin"
	prepared, err := m0inventory.PrepareM0Handoff(t.Context(), f.native, f.provider, f.intent, maintenance.Census{Complete: true}, f.np, f.pp, nb, pb)
	if err != nil {
		t.Fatal("four observations did not bind two owner sessions", err)
	}
	return prepared
}
func TestM0HandoffReadOnlyPreparation(t *testing.T) {
	f := newHandoffFixture(t, false)
	_ = f.prepare(t)
	if f.provider.starts != 1 || f.provider.joins != 1 {
		t.Fatal("preparation process not joined", f.provider.starts, f.provider.joins)
	}
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	defer func() { _ = db.Close() }()
	var phase string
	if err = db.QueryRow("SELECT phase FROM escalation_owner_control WHERE singleton=1").Scan(&phase); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if phase != "legacy" {
		t.Fatal("preparation began a prefix", phase)
	}
	t.Log("REACHED: read-only complete two-owner preparation")
}

type handoffProcess struct {
	sources       []public.MaintenanceSource
	t             *testing.T
	selected      ownerSelection
	target        public.MaintenanceTarget
	starts, joins int
	discovery     public.MaintenanceRequest
	beforeBegin   func()
}
type handoffEndpoint struct {
	issued      *[]public.MaintenanceSource
	writer      *transport.Writer
	reader      *transport.Reader
	discovery   public.MaintenanceRequest
	target      public.MaintenanceTarget
	next        int
	beforeBegin func()
}

func (e *handoffEndpoint) Preflight(method string, p public.MaintenanceRequest) error {
	if method == public.MethodMaintenanceSessionBegin && e.issued != nil {
		*e.issued = append([]public.MaintenanceSource{}, p.Sources...)
	}
	_, err := public.EncodeMaintenanceParams(method, p)
	return err
}
func (e *handoffEndpoint) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	result, err := e.Call(ctx, public.MethodMaintenanceSessionState, e.discovery)
	if err != nil {
		return public.MaintenanceTarget{}, err
	}
	return result.Session.Target, nil
}

func (e *handoffEndpoint) Call(_ context.Context, method string, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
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
func (p *handoffProcess) WithEndpoint(ctx context.Context, accept func(m0inventory.M0Endpoint) error) (err error) {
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
		if os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST") == "1" {
			p.t.Logf("support joined pid=%d state=%v starts=%d joins=%d", cmd.Process.Pid, cmd.ProcessState, p.starts, p.joins)
		}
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
		endpoint := &handoffEndpoint{issued: &p.sources, writer: transport.NewWriter(input), reader: transport.NewReader(output), target: p.target, beforeBegin: p.beforeBegin, discovery: p.discovery}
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

		if os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST") == "1" {
			table, e := procidentity.CaptureIndependentTable(ctx)
			if e != nil {
				return e
			}
			found := false
			for _, row := range table.Processes {
				if row.Process.PID == cmd.Process.Pid {
					found = true
					p.t.Logf("support ready pid=%d birth=%s ppid=%d group=%d uid=%d read_error=%v", row.Process.PID, row.Process.Birth, row.Process.ParentPID, row.Process.Group, row.UID, row.ReadError)
				}
			}
			if !found {
				return errors.New("support child absent before callback")
			}
		}
		return accept(endpoint)
	}()
	returned.Store(true)
	return err
}
func TestM0HandoffProviderProcess(t *testing.T) {
	for i, arg := range os.Args {
		if arg == "m0-handoff-provider" && i+1 < len(os.Args) {
			var selected ownerSelection
			if err := json.Unmarshal([]byte(os.Args[i+1]), &selected); err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
			if err := ownerLegacyServe(t.Context(), selected); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
}

func TestM0FourObservationsTwoFenceOwners(t *testing.T) { testM0CompleteHandoff(t) }
func testM0CompleteHandoff(t *testing.T, shape ...string) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true, shape...)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, provider m0inventory.M0Endpoint, n, p public.MaintenanceResult) error {
		if n.Session.Target.OwnerID != "native-history" || p.Session.Target.OwnerID != "provider" || n.Session.Target == p.Session.Target || len(n.Checkpoints) != 3 || len(p.Checkpoints) != 1 || len(n.Receipts) != 1 || len(p.Receipts) != 1 {
			t.Fatal("four observations did not bind two owner sessions", n, p)
		}
		for _, result := range []public.MaintenanceResult{n, p} {
			for _, head := range result.Checkpoints {
				if head.Sequence != 0 {
					t.Fatal("initial source head was not zero")
				}
			}
		}
		if f.provider.starts != 2 || f.provider.joins != 1 {
			t.Fatal("provider was alive at final census or not restarted")
		}
		all := append(handoffExportAll(t, native, n, f.provider.sources...), handoffExportAll(t, provider, p, f.provider.sources...)...)
		for _, endpoint := range []struct {
			port    m0inventory.M0Endpoint
			session public.MaintenanceSession
		}{{native, n.Session}, {provider, p.Session}} {
			// P09.Call routes Progress to the real CurrentSession/Execute, never ReadInventory.
			request := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: "hb-h16-evidence-prepare", Mode: "prepare", Inputs: all, Commands: []public.MaintenanceCommand{}}
			result, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, request)
			if e != nil {
				return fmt.Errorf("complete data-plus-proof staging rejected: %w", e)
			}
			if len(result.Commands) != 1 || !result.SnapshotRequired || len(result.RequiredSources) != 4 {
				t.Fatal("unprepared handoff command accepted", result)
			}
			recover := handoffState(endpoint.session, "hb-h16-evidence-prepare")
			original, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, recover)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(result.Commands, original.Commands) || !reflect.DeepEqual(result.RequiredSources, original.RequiredSources) || !reflect.DeepEqual(result.Receipts, original.Receipts) || result.SnapshotRequired != original.SnapshotRequired {
				t.Fatal("lost preparation reply changed original command")
			}
			command := result.Commands[0]
			if !m0H16Predicate(command.OperationID) {
				t.Fatal("issued apply operation missed H16 predicate", command.OperationID)
			}
			apply := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: command.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{command}}
			applied, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
			if e != nil {
				return e
			}
			recovered, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, handoffState(endpoint.session, apply.OperationID))
			if e != nil {
				return e
			}
			if len(applied.Receipts) != 1 || reflect.DeepEqual(applied.Receipts[0].BeforeCheckpoints, applied.Receipts[0].AfterCheckpoints) {
				t.Fatal("apply did not advance a checkpoint")
			}
			if !reflect.DeepEqual(applied.Receipts, recovered.Receipts) || !reflect.DeepEqual(recovered.Receipts[0].AfterCheckpoints, recovered.Checkpoints) {
				t.Fatal("committed receipt and checkpoint diverged")
			}
		}
		reached = true
		t.Log("REACHED: two real fences, full data/proof/image vector, prepare/apply/reply recovery")
		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reached {
		t.Fatal("handoff assertion not reached")
	}
	if f.provider.starts != f.provider.joins {
		t.Fatal("provider process not joined")
	}
}
func handoffState(session public.MaintenanceSession, operation string) public.MaintenanceRequest {
	return public.MaintenanceRequest{Version: 1, Session: session, OperationID: operation, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 1, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
}
func handoffExportAll(t *testing.T, endpoint m0inventory.M0Endpoint, begin public.MaintenanceResult, sources ...public.MaintenanceSource) []public.MaintenanceExport {
	t.Helper()
	ctx := t.Context()
	initial := handoffState(begin.Session, "")
	// State/no-operation discovers only RETAINED views, so publish an owner image first.
	if len(sources) == 0 {
		t.Fatal("owner-issued SnapshotRequest registry missing")
	}
	sourceID := ""
	for _, head := range begin.Checkpoints {
		if begin.Session.Target.OwnerID == "provider" || strings.HasPrefix(head.SourceID, "history:") {
			sourceID = head.SourceID
			break
		}
	}
	if sourceID == "" {
		t.Fatal("owner-issued source identity unavailable")
	}
	query, err := handoffImageQuery(sourceID, sources...)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	create := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "handoff-image", Payload: query, MaxBytes: 16384}
	snapshot, err := endpoint.Call(ctx, public.MethodMaintenanceSnapshot, create)
	if err != nil {
		t.Fatal("owner image publication failed", err)
	}
	if len(snapshot.Artifacts) != 1 {
		t.Fatal("owner image missing")
	}
	read := create
	read.ArtifactID = snapshot.Artifacts[0].ArtifactID
	chunks := []public.MaintenanceArtifact{}
	for read.Offset < snapshot.Artifacts[0].SizeBytes {
		result, e := endpoint.Call(ctx, public.MethodMaintenanceSnapshot, read)
		if e != nil {
			t.Fatal(e)
		}
		if len(result.Artifacts) != 1 || len(result.Artifacts[0].Data) == 0 {
			t.Fatal("unverified artifact chunk accepted")
		}
		chunks = append(chunks, result.Artifacts[0])
		read.Offset += uint64(len(result.Artifacts[0].Data))
	}
	if err = (sqliteguard.SnapshotArtifact{Digest: snapshot.Artifacts[0].ContentDigest}).VerifyChunks(snapshot.Artifacts[0], chunks); err != nil {
		t.Fatal("unverified artifact chunk accepted", err)
	}
	recovered, e := endpoint.Call(ctx, public.MethodMaintenanceSessionState, handoffState(begin.Session, create.OperationID))
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(snapshot.Artifacts, recovered.Artifacts) || !reflect.DeepEqual(snapshot.Receipts, recovered.Receipts) {
		t.Fatal("lost snapshot publication changed original artifact")
	}
	exports := append([]public.MaintenanceExport{}, snapshot.Exports...)
	for {
		view, e := endpoint.Call(ctx, public.MethodMaintenanceSessionState, initial)
		if e != nil {
			t.Fatal(e)
		}
		if len(view.Sources) == 0 {
			break
		}
		if len(view.Sources) != 1 {
			t.Fatal("owner view cardinality changed")
		}
		inventory := public.MaintenanceRequest{Version: 1, Session: begin.Session, Payload: view.Sources[0].InventoryRequest, SnapshotID: view.SnapshotID, Limit: 64}
		for {
			page, e := endpoint.Call(ctx, public.MethodMaintenanceSourceInventory, inventory)
			if e != nil {
				t.Fatal(e)
			}
			proof, qe := handoffProofQuery(inventory.Payload)
			if qe != nil {
				t.Fatal(qe)
			}
			if proof {
				for _, export := range page.Exports {
					rows, e := maintenance.DecodeSourceRows(export.Payload)
					if e != nil {
						t.Fatal(e)
					}
					if len(rows.Records) == 0 {
						t.Fatal("session proof became recursive or source drifted")
					}
					for _, format := range rows.RecordFormats {
						if format != public.MethodMaintenanceSessionBegin && format != public.MethodMaintenanceSessionResume {
							t.Fatal("session proof became recursive or source drifted", format)
						}
					}
				}
			}
			exports = append(exports, page.Exports...)
			if page.NextCursor == "" {
				break
			}
			inventory.Cursor = page.NextCursor
		}
		if view.NextCursor == "" {
			break
		}
		initial.Cursor = view.NextCursor
	}
	return exports
}

var handoffObserverSequence atomic.Uint64

func TestM0AdhocScopeSurvivesFenceHandoff(t *testing.T) {
	requireM0FullHost(t)
	var f *handoffFixture
	probes := 0
	held := false
	var observationErr error
	function := fmt.Sprintf("hb_scope_%d", handoffObserverSequence.Add(1))
	// A test-owned SQLite trigger observes the actual fence transition. It probes
	// the real exclusive native continuity lock; no production hook or copied flag.
	if err := sqliteDriver.RegisterScalarFunction(function, 0, func(_ *sqliteDriver.FunctionContext, _ []driver.Value) (driver.Value, error) {
		probes++
		acquired := false
		e := m0inventory.WithQuiescence(t.Context(), f.selected.Adhoc, "", func(string) error { acquired = true; return nil })
		var refusal *adhoclease.MaintenanceQuiescenceError
		if !acquired && errors.As(e, &refusal) && refusal.Reason == "exclusion_unavailable" {
			held = true
		} else if e != nil {
			observationErr = e
		}
		return int64(1), nil
	}); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	f = newHandoffFixture(t, true)
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	_, err = db.Exec("CREATE TRIGGER hb_scope_observer BEFORE UPDATE OF phase ON escalation_owner_control WHEN old.phase='legacy' AND new.phase='maintenance' BEGIN SELECT " + function + "(); END")
	err = errors.Join(err, db.Close())
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	prepared := f.prepare(t)
	gap := false
	reached := false
	f.provider.beforeBegin = func() {
		if e := handoffCheckFence(t.Context(), f.path, f.np.Session.SessionID); e != nil {
			t.Fatal("ad hoc inspection ended before durable fence", handoffCensusDiagnostic(e))
		}
		gap = true
		t.Log("REACHED: native fence while provider Begin is paused")
	}
	err = m0inventory.BeginM0Handoff(t.Context(), prepared, func(_, _ m0inventory.M0Endpoint, n, _ public.MaintenanceResult) error {
		if probes != 1 || !held || observationErr != nil {
			t.Fatal("ad hoc inspection ended before durable fence", probes, held, observationErr)
		}
		if e := handoffCheckFence(t.Context(), f.path, n.Session.SessionID); e != nil {
			t.Fatal("ad hoc inspection ended before durable fence", handoffCensusDiagnostic(e))
		}
		reached = true
		t.Log("REACHED: real continuity exclusion at fence transition, durable fence after release")
		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reached || !gap {
		t.Fatal("handoff exclusion assertion not reached")
	}
}

func TestM0HandoffUnsupportedRegisteredProfile(t *testing.T) {
	f := newHandoffFixture(t, false)
	var old map[string]any
	if err := json.Unmarshal(f.provider.selected.Plan.Data, &old); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	old["version"] = 1
	f.provider.selected.Plan = handoffPayload("local-maintenance-plan-v1", old)
	nb, pb := f.np, f.pp
	nb.Prepare, nb.Limit, nb.OperationID = false, 0, "native-begin"
	pb.Prepare, pb.Limit, pb.OperationID = false, 0, "provider-begin"
	if _, err := m0inventory.PrepareM0Handoff(t.Context(), f.native, f.provider, f.intent, maintenance.Census{Complete: true}, f.np, f.pp, nb, pb); err == nil {
		t.Fatal("unsupported registered profile began a prefix")
	}
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	defer func() { _ = db.Close() }()
	var phase string
	if err = db.QueryRow("SELECT phase FROM escalation_owner_control WHERE singleton=1").Scan(&phase); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if phase != "legacy" {
		t.Fatal("unsupported registered profile began a prefix")
	}
	t.Log("REACHED: unsupported registered provider, zero native Begins")
}

func TestM0NativeBeginRequiresInvocationCut(t *testing.T) {
	f := newHandoffFixture(t, false)
	result, err := f.native.Call(t.Context(), public.MethodMaintenanceSessionState, f.np)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	p := f.np
	p.Prepare = false
	p.Limit = 0
	p.OperationID = "outside-cut"
	p.Payload = result.Payload
	p.Session.Plan.Digest = result.Payload.Digest
	p.Sources = result.Sources
	p.Targets = []public.MaintenanceTarget{p.Session.Target}
	p.Session.Plan.ManifestDigest, err = public.MaintenanceManifestDigest(p.Session.Plan.PlanID, p.Sources, p.Targets)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	_, err = f.native.Call(t.Context(), public.MethodMaintenanceSessionBegin, p)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "CONFLICT" || refusal.ErrorKind() != "maintenance_quiescence_unproven" {
		t.Fatal("Begin outside the explicit handoff cut accepted", err)
	}
	multi, ok := err.(interface{ Unwrap() []error })
	if !ok || len(multi.Unwrap()) != 2 || multi.Unwrap()[1].Error() != "begin outside handoff cut" {
		t.Fatal("handoff cause is not attributable", err)
	}
	t.Log("REACHED: exact native Begin dispatch refuses before reservation")
}

const m0H16PreparationID = "hb-h16-evidence-prepare"

func m0H16Predicate(operation string) bool {
	return operation == "m0a:"+public.MaintenanceBytesDigest([]byte(m0H16PreparationID))
}
func TestM0H16IssuedOperationPredicate(t *testing.T) {
	issued := "m0a:" + public.MaintenanceBytesDigest([]byte(m0H16PreparationID))
	for _, operation := range []string{issued, "hb-h16-evidence-apply", "", "m0a:" + public.MaintenanceBytesDigest([]byte("other-prepare")), issued + "x"} {
		if m0H16Predicate(operation) != (operation == issued) {
			t.Fatal("H16 predicate selected wrong issued operation", operation)
		}
	}
}

func handoffRepository(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("fixture source unavailable")
	}
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if data, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && bytes.HasPrefix(data, []byte("module wefthq.dev/weft\n")) {
			return dir
		}
		if filepath.Dir(dir) == dir {
			t.Fatal("fixture repository unavailable")
		}
	}
}

// m0ReferenceEnvelopeBytes is the largest MaintenanceSource reference payload the
// daemon protocol accepts. core/plugin/daemonproto/maintenance_session_codec.go:180
// rejects a source whose Payload, InventoryRequest or SnapshotRequest exceeds it.
// The owner must keep the compact witness reference inside that envelope while
// the retained witness export is larger, so these shapes prove the export is
// strictly above the envelope, not that it has any particular byte count.
const m0ReferenceEnvelopeBytes = 4096

// handoffWitnessReferenceSize is the owner-reported retained-witness export size:
// the decimal carried by DecodeM0WitnessReference, which the owner records as
// len(Pages[0].Data), the encoded SourceRows JSON length.
func handoffWitnessReferenceSize(t *testing.T, f *handoffFixture) (uint64, error) {
	t.Helper()
	result, err := f.native.Call(t.Context(), public.MethodMaintenanceSessionState, f.np)
	if err != nil {
		return 0, handoffCensusDiagnostic(err)
	}
	for _, source := range result.Sources {
		if strings.HasPrefix(source.SourceID, "adhoc:") {
			_, _, size, e := escalation.DecodeM0WitnessReference(source.Payload)
			return size, e
		}
	}
	return 0, errors.New("witness observation omitted")
}

func TestM0HandoffLargeWitnessPreparation(t *testing.T) {
	shapes := []struct {
		name string
		what string
	}{
		{"operator-layout-4149", "historical operator runtime locator; retained witness export must be strictly above the reference envelope"},
		{"long-path-5089", "historical long runtime locator; retained witness export must be strictly above the reference envelope"},
		{"control-8337", "whitespace-padded control; retained witness export must be strictly above the reference envelope"},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			f := newHandoffFixture(t, false, shape.name)
			size, err := handoffWitnessReferenceSize(t, f)
			if err != nil {
				t.Fatal(err)
			}
			if size <= m0ReferenceEnvelopeBytes {
				t.Fatalf("large witness preparation not reached (%s): witness export bytes=%d must be strictly above the %d-byte reference envelope (core/plugin/daemonproto/maintenance_session_codec.go:180)", shape.what, size, m0ReferenceEnvelopeBytes)
			}
			t.Logf("REACHED: historical %s admitted, witness export bytes=%d strictly above reference envelope=%d", shape.name, size, m0ReferenceEnvelopeBytes)
		})
	}
}
func TestM0LargeWitnessHandoff(t *testing.T) {
	requireM0FullHost(t)
	for _, shape := range []string{"operator-layout-4149", "long-path-5089", "control-8337"} {
		t.Run(shape, func(t *testing.T) { testM0CompleteHandoff(t, shape) })
	}
}

func assertHandoffSkipWiring(t *testing.T) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("full-host skip source unavailable")
	}
	source, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	found := false
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "requireM0FullHost" {
			continue
		}
		gates, skips, envs := 0, 0, 0
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "m0FullHostGate" {
				gates++
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "t" && sel.Sel.Name == "Skip" {
					skips++
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && sel.Sel.Name == "Getenv" && len(call.Args) == 1 {
					if value, ok := call.Args[0].(*ast.BasicLit); ok && value.Value == `"WEFT_NATIVE_CENSUS_FULLHOST"` {
						envs++
					}
				}
			}
			return true
		})
		found = gates == 1 && skips == 1 && envs == 1
	}
	if !found {
		t.Fatal("full-host named skip changed into pass")
	}
}

// Calibrate only test-owned trailing JSON whitespace. All original signed bytes
// stay intact (trailing whitespace is outside the decoded continuity record), and
// the REAL owner's export/reference supplies the size oracle.
//
// Adding three whitespace bytes to witness.json adds exactly four bytes to the
// owner's encoded export: the record is base64-encoded inside the SourceRows JSON
// (encoding/json renders [][]byte as base64). The export's residue modulo four is
// fixed by plain JSON fields this test does not own, chiefly the host
// device:inode text in the ad hoc source id, so a fixed exact target cannot be
// guaranteed across hosts. The padding is instead computed from the measured base
// size to reach the nearest attainable size at or above the threshold: when the
// host residue puts the base below the threshold, that is the threshold rounded
// up to the next whole four-byte quantum.
func calibrateHandoffWitnessAtLeast(t *testing.T, f *handoffFixture, threshold uint64) {
	t.Helper()
	directory, err := os.OpenRoot(f.selected.Adhoc.IssuerDirectory)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	defer func() {
		if e := directory.Close(); e != nil {
			t.Error(e)
		}
	}()
	original, err := directory.ReadFile("witness.json")
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	padding := uint64(0)
	for range 4 {
		// The only uint64 -> int conversion is bounded before use; gosec G115
		// recognises the math.MaxInt guard, and calibration stays far below it.
		if padding > math.MaxInt {
			t.Fatal("witness calibration padding overflows int", padding)
		}
		if err = directory.WriteFile("witness.json", append(append([]byte{}, original...), bytes.Repeat([]byte(" "), int(padding))...), 0600); err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		size, e := handoffWitnessReferenceSize(t, f)
		if e != nil {
			t.Fatal(e)
		}
		if size >= threshold {
			t.Logf("calibrated witness export bytes=%d at or above threshold=%d with %d whitespace bytes", size, threshold, padding)
			return
		}
		if size == 0 || size > 1<<20 || threshold > 1<<20 {
			t.Fatal("witness calibration exceeds test envelope", size, threshold)
		}
		// Smallest whole quantum (3 spaces -> 4 encoded bytes) that reaches the threshold.
		padding += ((threshold - size + 3) / 4) * 3
	}
	t.Fatal("witness whitespace calibration did not reach the threshold", threshold)
}

// handoffImageQuery aligns the fixture to the selected owner's production codec.
func handoffImageQuery(sourceID string, issued ...public.MaintenanceSource) (public.MaintenancePayload, error) {
	if len(issued) > 0 {
		for _, source := range issued {
			if source.SourceID == sourceID {
				return source.SnapshotRequest, nil
			}
		}
		return public.MaintenancePayload{}, errors.New("owner-issued SnapshotRequest source missing")
	}

	if strings.HasPrefix(sourceID, "provider:") {
		// Match providerSource/localQueryPayload (maintenance_sources.go:75-97),
		// including field order; the direct test compares owner-issued bytes.
		query := struct {
			Version        int    `json:"version"`
			Query          string `json:"query"`
			SourceIdentity string `json:"source_identity"`
			Selection      string `json:"selection"`
		}{1, "backup-image", strings.TrimPrefix(sourceID, "provider:"), "complete-store"}
		raw, err := json.Marshal(query)
		return public.MaintenancePayload{Format: "local-maintenance-query-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}, err
	}
	return maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: sourceID, Representation: "image"})
}

func handoffProofQuery(payload public.MaintenancePayload) (bool, error) {
	if payload.Format == "local-maintenance-query-v1" {
		var query struct {
			Version        int    `json:"version"`
			Query          string `json:"query"`
			SourceIdentity string `json:"source_identity"`
			Selection      string `json:"selection"`
		}
		if err := jsonstrict.Decode(payload.Data, &query); err != nil {
			return false, err
		}
		if payload.Digest != public.MaintenanceBytesDigest(payload.Data) || query.Version != 1 || query.Query != "source-rows" || query.SourceIdentity == "" || (query.Selection != "legacy-intents" && query.Selection != "session-proof") {
			return false, errors.New("invalid provider inventory query")
		}
		return query.Selection == "session-proof", nil
	}
	query, err := maintenance.DecodeSourceQuery(payload)
	return strings.HasPrefix(query.SourceID, "session-proof:"), err
}

func TestHandoffPreservesIssuedSnapshotRequest(t *testing.T) {
	issued := public.MaintenanceSource{SourceID: "provider:physical", SnapshotRequest: public.MaintenancePayload{Format: "local-maintenance-query-v1", Data: []byte("owner-issued-selector"), Digest: public.MaintenanceBytesDigest([]byte("owner-issued-selector"))}}
	got, err := handoffImageQuery(issued.SourceID, issued)
	if err != nil || !reflect.DeepEqual(got, issued.SnapshotRequest) {
		t.Fatal("handoff image did not preserve issued SnapshotRequest", err)
	}
	if _, err = handoffImageQuery("unregistered", issued); err == nil {
		t.Fatal("handoff image synthesized unregistered query")
	}
}

func handoffOrdinaryFence(err error) bool {
	var refusal *sqliteguard.MaintenanceError
	return errors.As(err, &refusal) && refusal.Reason == "owner_unavailable"
}
func TestHandoffOrdinaryFenceContract(t *testing.T) {
	if !handoffOrdinaryFence(&sqliteguard.MaintenanceError{Reason: "owner_unavailable"}) {
		t.Fatal("ordinary owner_unavailable was not recognized")
	}
	for _, err := range []error{nil, errors.New("unknown"), &sqliteguard.MaintenanceError{Reason: "state_unavailable", SessionID: "handoff-session"}} {
		if handoffOrdinaryFence(err) {
			t.Fatal("non-fence refusal accepted")
		}
	}
}

// NewStore reports only owner_unavailable. Correlation comes from the separate
// existing administrative State read, not from inventing a session on that error.
func handoffCheckFence(ctx context.Context, path, session string) error {
	ordinary, err := escalation.NewStore(path)
	if ordinary != nil {
		err = errors.Join(err, ordinary.Close())
	}
	if !handoffOrdinaryFence(err) {
		return errors.Join(errors.New("ordinary owner fence missing"), err)
	}
	owner, err := escalation.OpenMigrationOwner(path)
	if err != nil {
		return err
	}
	state, err := owner.State(ctx)
	err = errors.Join(err, owner.Close())
	if err != nil {
		return err
	}
	if !handoffFenceState(state, session) {
		return errors.New("administrative owner session/fence differs")
	}
	return nil
}
func handoffFenceState(state sqliteguard.State, session string) bool {
	return state.Phase == "maintenance" && state.Plan.Maintenance != nil && state.Plan.Maintenance.Session.SessionID == session
}
func TestHandoffAdministrativeFenceState(t *testing.T) {
	state := sqliteguard.State{Phase: "maintenance", Plan: sqliteguard.Plan{Maintenance: &public.MaintenanceRequest{Session: public.MaintenanceSession{SessionID: "session"}}}}
	if !handoffFenceState(state, "session") {
		t.Fatal("administrative fence state rejected")
	}
	for _, kind := range []string{"phase", "session", "missing"} {
		bad := state
		switch kind {
		case "phase":
			bad.Phase = "legacy"
		case "session":
			bad.Plan.Maintenance = &public.MaintenanceRequest{Session: public.MaintenanceSession{SessionID: "different"}}
		case "missing":
			bad.Plan.Maintenance = nil
		}
		if handoffFenceState(bad, "session") {
			t.Fatal("administrative fence state accepted wrong correlation", kind)
		}
	}
}

func handoffCensusDiagnostic(err error) error {
	var cause *os.PathError
	if errors.As(err, &cause) && strings.HasPrefix(cause.Op, "census/") {
		return fmt.Errorf("%w; captured_census_cause=%v", err, cause)
	}
	return err
}

func TestHandoffIssuedQueryComposition(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	issued, retained := false, false
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if fn.Name.Name == "handoffExportAll" {
				if c, ok := n.(*ast.CallExpr); ok {
					if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "handoffImageQuery" && c.Ellipsis != token.NoPos && len(c.Args) == 2 {
						issued = true
					}
				}
			}
			if fn.Name.Name == "Preflight" {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "p" && sel.Sel.Name == "Sources" {
						retained = true
					}
				}
			}
			return true
		})
	}
	if !issued {
		t.Fatal("handoff live image bypassed issued query")
	}
	if !retained {
		t.Fatal("handoff lost prepared owner source registry")
	}
}

const ownerBuildEnv = "GO_WEFT_TEST_M0_OWNER_BUILD"

var ownerFixtureArtifact string

type ownerBuildSpec struct {
	Root, Output, Overlay, Fault, Target string
	Flags                                []string
}

func ownerHelperFlags(settings []debug.BuildSetting) ([]string, error) {
	race, tags := "false", ""
	for _, setting := range settings {
		switch setting.Key {
		case "-gcflags", "-asmflags", "-ldflags":
			return nil, fmt.Errorf("owner helper setup rejects compiler flag %s", setting.Key)
		case "-race":
			if setting.Value != "true" && setting.Value != "false" {
				return nil, errors.New("owner helper race mode invalid")
			}
			race = setting.Value
		case "-tags":
			tags = setting.Value
		}
	}
	flags := []string{"test", "-c", "-p", "1", "-race=" + race}
	values := strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	slices.Sort(values)
	values = slices.Compact(values)
	if len(values) > 0 {
		flags = append(flags, "-tags="+strings.Join(values, ","))
	}
	return flags, nil
}
func ownerLegacyChild(args []string, getenv func(string) string) bool {
	selector := ""
	for i, arg := range args {
		if strings.HasPrefix(arg, "-test.run=") {
			selector = strings.TrimPrefix(arg, "-test.run=")
		}
		if arg == "-test.run" && i+1 < len(args) {
			selector = args[i+1]
		}
	}
	if selector == "^TestM0CohortChildProcess$" && getenv("COHORT_TEST_DIRECTORY") != "" {
		return true
	}
	marker := ""
	switch selector {
	case "^TestM0ProjectCensusNativeChild$":
		marker = "m0-native-child"
	case "^TestM0TwoRuntimeEnrollmentHelper$":
		marker = "m0-late-enrollment"
	case "^TestM0HandoffProviderProcess$":
		for _, arg := range args {
			if arg == "m0-handoff-park" {
				return true
			}
		}
		marker = "m0-handoff-provider"
	case "^TestM0OwnerProfilesProviderChild$":
		marker = "m0-owner-profile-provider"
	}
	if marker == "" {
		return false
	}
	for _, arg := range args {
		if arg == marker {
			return true
		}
	}
	return false
}
func ownerReadOverlay(path string) (map[string][]byte, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config struct{ Replace map[string]string }
	if err = json.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	result := map[string][]byte{}
	for source, replacement := range config.Replace {
		if !filepath.IsAbs(source) || !filepath.IsAbs(replacement) {
			return nil, errors.New("owner helper overlay paths must be absolute")
		}
		info, e := os.Lstat(replacement)
		if e != nil {
			return nil, e
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("owner helper overlay replacement is not regular")
		}
		result[source], err = os.ReadFile(replacement)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}
func ownerSetupTrace(stage string) {
	if path := os.Getenv("GO_WEFT_TEST_M0_SETUP_TRACE"); path != "" {
		root, err := os.OpenRoot(filepath.Dir(path))
		if err != nil {
			return
		}
		defer func() { _ = root.Close() }()
		file, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			_, _ = fmt.Fprintln(file, stage)
			_ = file.Close()
		}
	}
}
func ownerRepoRoot() (string, error) {
	ownerSetupTrace("root")
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("owner helper source location unavailable")
	}
	for root := filepath.Dir(file); ; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
			return root, nil
		}
		if filepath.Dir(root) == root {
			return "", errors.New("owner helper repository root unavailable")
		}
	}
}
func ownerBuildChild(raw string) int {
	var cfg ownerBuildSpec
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if cfg.Fault == "stall" {
		fmt.Fprintln(os.Stderr, "owner helper setup stalled")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 1
	}
	if !filepath.IsAbs(cfg.Root) || !filepath.IsAbs(cfg.Output) {
		fmt.Fprintln(os.Stderr, "owner helper build paths invalid")
		return 1
	}
	return cliartifact.Run(cfg.Root, func() int {
		ownerSetupTrace("compiler")
		overlay, err := ownerReadOverlay(cfg.Overlay)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		target := cfg.Target
		if target == "" {
			target = "./plugins/weft-local/maintenancecompose"
		}
		binary, err := cliartifact.BuildArtifact(context.Background(), target, cfg.Flags, overlay, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		raw, err := os.ReadFile(binary)
		if err == nil {
			directory, openErr := os.OpenRoot(filepath.Dir(cfg.Output))
			if openErr != nil {
				err = openErr
			} else {
				err = directory.WriteFile(filepath.Base(cfg.Output), raw, 0700)
				_ = directory.Close()
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	})
}

type ownerSetupOutput struct {
	mu   sync.Mutex
	data []byte
}

func (o *ownerSetupOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(o.data) < 32768 {
		o.data = append(o.data, p[:min(n, 32768-len(o.data))]...)
	}
	return n, nil
}
func ownerRunBuild(ctx context.Context, cfg ownerBuildSpec, limit time.Duration, started func(*exec.Cmd)) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^$")
	cmd.Env = append(os.Environ(), ownerBuildEnv+"="+string(raw))
	cmd.Dir = cfg.Root
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var output ownerSetupOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Start(); err != nil {
		_ = input.Close()
		return err
	}
	wait := sync.OnceValue(cmd.Wait)
	defer func() { cancel(); _ = input.Close(); _ = wait() }()
	if started != nil {
		started(cmd)
	}
	err = wait()
	if err != nil {
		return fmt.Errorf("owner helper setup failed: %w: %s", errors.Join(err, ctx.Err()), string(output.data))
	}
	return nil
}
func ownerFixtureMain(run func() int) int {
	if ownerLegacyChild(os.Args, os.Getenv) {
		return run()
	}
	if raw := os.Getenv(ownerBuildEnv); raw != "" {
		return ownerBuildChild(raw)
	}
	root, err := ownerRepoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		fmt.Fprintln(os.Stderr, "owner helper build information unavailable")
		return 1
	}
	flags, err := ownerHelperFlags(info.Settings)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ownerSetupTrace("environment")
	return runtimeenv.Run(func() int {
		scratch, err := os.MkdirTemp("", "m0-owner-build-*")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		cfg := ownerBuildSpec{Root: root, Output: filepath.Join(scratch, "owner.test"), Flags: flags, Overlay: os.Getenv("GO_WEFT_TEST_M0_OWNER_OVERLAY")}
		if err = ownerRunBuild(context.Background(), cfg, 4*time.Minute, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		ownerFixtureArtifact = cfg.Output
		if err = os.Setenv("GO_WEFT_TEST_M0_OWNER_BINARY", cfg.Output); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return run()
	})
}
