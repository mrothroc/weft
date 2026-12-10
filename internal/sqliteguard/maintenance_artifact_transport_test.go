package sqliteguard_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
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
	"strconv"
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
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0DefaultProfilesRemainUnavailable(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	initial, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = initial.Close(); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	owner, err := escalation.OpenMigrationOwner(path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	defer func() {
		if e := owner.Close(); e != nil {
			t.Error(e)
		}
	}()
	request := public.MaintenanceRequest{Version: 1}
	for _, method := range public.MaintenanceMethods() {
		err = owner.PreflightMaintenance(method, request)
		var refusal *transport.ProtocolError
		if !errors.As(err, &refusal) || refusal.Code != "METHOD_NOT_SUPPORTED" {
			t.Fatalf("partial maintenance profile accepted before Begin: %s: %v", method, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !bytes.Equal(before, after) {
		t.Fatal("partial profile modified store")
	}
}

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

func newHandoffFixture(t *testing.T, fullHost bool) *handoffFixture {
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
	if err = store.Close(); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if _, _, err = admissionstore.New(f.path).Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "fixture", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "fixture-run" }); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	runtimeRoot := filepath.Join(root, "runtime")
	if err = os.Mkdir(runtimeRoot, 0700); err != nil {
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

type handoffProcess struct {
	expectedH16   bool
	sources       []public.MaintenanceSource
	t             *testing.T
	selected      ownerSelection
	target        public.MaintenanceTarget
	starts, joins int
	discovery     public.MaintenanceRequest
}

type handoffEndpoint struct {
	lastResponse transport.Response
	issued       *[]public.MaintenanceSource
	writer       *transport.Writer
	reader       *transport.Reader
	discovery    public.MaintenanceRequest
	target       public.MaintenanceTarget
	next         int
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
	result, err := public.DecodeMaintenanceResponse(method, p, response.Result)
	if err == nil {
		e.lastResponse = response
		e.lastResponse.Result = append(json.RawMessage(nil), response.Result...)
	}
	return result, err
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
		if strings.Contains(stderr.String(), "HELPER_REACHED:") {
			p.t.Log(stderr.String())
		}
		if p.expectedH16 {
			for _, phase := range []string{"apply-returned", "recovery-returned"} {
				want := fmt.Sprintf("HELPER_REACHED: H16 owner=provider phase=%s operation=%s pid=%d", phase, "m0a:"+public.MaintenanceBytesDigest([]byte(m0H16PreparationID)), cmd.Process.Pid)
				if !strings.Contains(stderr.String(), want) {
					waitErr = errors.Join(waitErr, errors.New("helper persistence path evidence missing"))
				}
			}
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
		endpoint := &handoffEndpoint{issued: &p.sources, writer: transport.NewWriter(input), reader: transport.NewReader(output), target: p.target, discovery: p.discovery}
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
	for _, arg := range os.Args {
		if arg == "m0-handoff-park" {
			if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
			_, _ = io.Copy(io.Discard, os.Stdin)
			return
		}
	}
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

func TestM0ArtifactPublicationLostReply(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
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

func TestM0CensusRequiredBeforeAnyBegin(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	request, err := m0inventory.ConfigureProjectCensus(t.Context(), f.selected.Census, f.selected.CacheRoot)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = maintenance.CheckProjectQuiescence(t.Context(), request); err != nil {
		t.Fatal("full-host clear control failed", err)
	}
	child, joinChild := handoffParkChild(t)
	defer joinChild()

	accepted := false
	err = m0inventory.BeginM0Handoff(t.Context(), prepared, func(_, _ m0inventory.M0Endpoint, _, _ public.MaintenanceResult) error { accepted = true; return nil })
	if accepted || err == nil {
		t.Fatal("Begin proceeded without final project census")
	}
	var refused *transport.ProtocolError
	if !errors.As(err, &refused) || refused.Message != "maintenance_quiescence_unproven pid="+strconv.Itoa(child.Process.Pid) {
		t.Fatal("census assertion not reached for own child", err)
	}
	db, e := sql.Open("sqlite", f.path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	var phase string
	if e = db.QueryRow("SELECT phase FROM escalation_owner_control WHERE singleton=1").Scan(&phase); e != nil {
		t.Fatal(e)
	}
	if phase != "legacy" || f.provider.starts != 1 || f.provider.joins != 1 {
		t.Fatal("Begin proceeded without final project census", phase)
	}
	t.Log("REACHED: final census named own child and zero owner Begins")
}
func TestM0ArtifactChunkIntegrityAndResume(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, _ m0inventory.M0Endpoint, begin, _ public.MaintenanceResult) error {
		source := ""
		for _, head := range begin.Checkpoints {
			if strings.HasPrefix(head.SourceID, "history:") {
				source = head.SourceID
			}
		}
		query, e := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: source, Representation: "image"})
		if e != nil {
			return e
		}
		p := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume-image", Payload: query, MaxBytes: 1024}
		created, e := native.Call(t.Context(), public.MethodMaintenanceSnapshot, p)
		if e != nil {
			return e
		}
		if len(created.Artifacts) != 1 {
			t.Fatal("snapshot assertion not reached")
		}
		p.ArtifactID = created.Artifacts[0].ArtifactID
		valid, e := native.Call(t.Context(), public.MethodMaintenanceSnapshot, p)
		if e != nil {
			return e
		}
		for _, kind := range []string{"artifact", "query", "offset"} {
			bad := p
			switch kind {
			case "artifact":
				bad.ArtifactID = "foreign-artifact"
			case "query":
				bad.Payload, _ = maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: "foreign", Representation: "image"})
			case "offset":
				bad.Offset = created.Artifacts[0].SizeBytes + 1
			}
			if _, e = native.Call(t.Context(), public.MethodMaintenanceSnapshot, bad); e == nil {
				t.Fatal("unverified artifact chunk accepted", kind)
			}
		}
		resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "native-resume", Payload: begin.Payload}
		current, e := native.Call(t.Context(), public.MethodMaintenanceSessionResume, resume)
		if e != nil {
			return e
		}
		if current.Session.Epoch == begin.Session.Epoch {
			t.Fatal("resume assertion not reached")
		}
		if _, e = native.Call(t.Context(), public.MethodMaintenanceSnapshot, p); e == nil {
			t.Fatal("stale session artifact or command accepted")
		}
		p.Session = current.Session
		retained, e := native.Call(t.Context(), public.MethodMaintenanceSnapshot, p)
		if e != nil {
			return e
		}
		if !bytes.Equal(retained.Artifacts[0].Data, valid.Artifacts[0].Data) {
			t.Fatal("retained artifact changed across Resume")
		}
		reached = true
		t.Log("REACHED: valid artifact, three binding refusals, actual Resume, exact retained bytes")
		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reached {
		t.Fatal("artifact/Resume assertion not reached")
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

func TestM0CensusParkedChildJoinComposition(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	joined := false
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "TestM0CensusRequiredBeforeAnyBegin" {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if d, ok := n.(*ast.DeferStmt); ok {
					if id, ok := d.Call.Fun.(*ast.Ident); ok && id.Name == "joinChild" {
						joined = true
					}
				}
				return true
			})
		}
	}
	if !joined {
		t.Fatal("parked child has no pre-return join")
	}
}

func handoffCensusDiagnostic(err error) error {
	var cause *os.PathError
	if errors.As(err, &cause) && strings.HasPrefix(cause.Op, "census/") {
		return fmt.Errorf("%w; captured_census_cause=%v", err, cause)
	}
	return err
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

func handoffParkChild(t *testing.T) (*exec.Cmd, func()) {
	t.Helper()
	// The already-built test binary is the support executable. Test cancellation
	// must not kill this parked process before the EOF/join shutdown runs.
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	t.Cleanup(cancel)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, exe, "-test.run=^TestM0HandoffProviderProcess$", "--", "m0-handoff-park")
	execproc.ConfigureCommand(child)
	child.WaitDelay = execproc.CLIWaitDelay
	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := child.StdoutPipe()
	if err != nil {
		_ = input.Close()
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	child.Stderr = &stderr
	readyBound := time.AfterFunc(5*time.Second, cancel)
	if err = child.Start(); err != nil {
		readyBound.Stop()
		_ = input.Close()
		_ = output.Close()
		t.Fatal(err)
	}
	joinChild := sync.OnceFunc(func() {
		fallback := time.AfterFunc(5*time.Second, cancel)
		closeErr := input.Close()
		waitErr := child.Wait()
		fallback.Stop()
		cancel()
		if e := errors.Join(closeErr, waitErr); e != nil {
			t.Errorf("census child died exit=%v state=%v stderr=%q", e, child.ProcessState, stderr.String())
		}
	})
	t.Cleanup(joinChild)
	ready, err := bufio.NewReader(output).ReadString('\n')
	readyBound.Stop()
	if err != nil || ready != "ready\n" {
		joinChild()
		t.Fatalf("census child readiness=%q err=%v stderr=%q", ready, err, stderr.String())
	}
	return child, joinChild
}
func TestM0CensusParkedChildLifecycle(t *testing.T) {
	t.Run("cleanup-after-test-cancel", func(t *testing.T) {
		var child *exec.Cmd
		t.Cleanup(func() {
			if child == nil || child.ProcessState == nil || !child.ProcessState.Success() {
				t.Error("parked child was not gracefully joined after test cancellation")
			}
		})
		child, _ = handoffParkChild(t)
	})
	t.Run("goexit", func(t *testing.T) {
		var child *exec.Cmd
		done := make(chan struct{})
		go func() {
			defer close(done)
			var join func()
			child, join = handoffParkChild(t)
			defer join()
			runtime.Goexit()
		}()
		<-done
		if child == nil || child.ProcessState == nil || !child.ProcessState.Success() {
			t.Fatal("parked child Goexit did not reap")
		}
	})
	// Pin the qualification itself; a fast EOF must not mask CommandContext's
	// cancellation race on a permissive or unusually fast native host.
	_, file, _, _ := runtime.Caller(0)
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	detached, bounded := false, 0
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "handoffParkChild" {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok {
							detached = detached || id.Name == "context" && sel.Sel.Name == "WithoutCancel"
							if id.Name == "time" && sel.Sel.Name == "AfterFunc" && len(call.Args) == 2 {
								if duration, ok := call.Args[0].(*ast.BinaryExpr); ok && duration.Op == token.MUL {
									literal, one := duration.X.(*ast.BasicLit)
									unit, two := duration.Y.(*ast.SelectorExpr)
									if one && two && literal.Value == "5" && unit.Sel.Name == "Second" {
										if owner, ok := unit.X.(*ast.Ident); ok && owner.Name == "time" {
											bounded++
										}
									}
								}
							}
						}
					}
				}
				return true
			})
		}
	}
	if !detached || bounded != 2 {
		t.Fatal("parked child cancellation boundary missing")
	}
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

func TestHandoffImageQueryUsesOwnerRequest(t *testing.T) {
	process, request := ownerQueryProcess(t)
	err := error(nil)
	err = process.WithEndpoint(t.Context(), func(endpoint m0inventory.M0Endpoint) error {
		prepared, err := endpoint.Call(t.Context(), public.MethodMaintenanceSessionState, request)
		if err != nil {
			return err
		}
		if len(prepared.Sources) != 1 {
			return errors.New("provider source not issued")
		}
		query, err := handoffImageQuery(prepared.Sources[0].SourceID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(query, prepared.Sources[0].SnapshotRequest) {
			return errors.New("handoff Snapshot query differs from owner-issued request")
		}
		copied, e := handoffImageQuery(prepared.Sources[0].SourceID, prepared.Sources...)
		if e != nil || !reflect.DeepEqual(copied, prepared.Sources[0].SnapshotRequest) {
			return errors.New("issued SnapshotRequest byte copy changed")
		}

		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
}

// Select the same proof view as each production owner's closed query codec.
