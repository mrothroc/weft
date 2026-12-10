package maintenancehandoff_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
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
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type m0FramedFixture struct {
	registry *pluginserver.Registry
	selected pluginserver.InactiveM0Selection
	request  public.MaintenanceRequest
}

func newM0FramedFixture(t *testing.T, version int, existing bool) *m0FramedFixture {
	t.Helper()
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	path := filepath.Join(root, "store", "sdlc.db")
	namespace, identity := "namespace", "source"
	if existing {
		store, err := sqlite.New(path, root, false)
		if err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		namespace, err = sqlite.NewSQLiteTaskLeaser(store.DB(), "inactive-fixture", nil).DedupNamespaceID(t.Context())
		if err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		identity, err = sqliteguard.FileIdentity(path)
		if err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
		if err := store.Close(); err != nil {
			t.Fatal(handoffCensusDiagnostic(err))
		}
	}
	data, err := json.Marshal(map[string]any{
		"version": version, "purpose": "ownership-transfer", "migration_id": "framed-plan",
		"source_fingerprint": "", "mapping_digest": "",
		"mappings": []any{map[string]any{
			"source_identity": identity, "source_root": root,
			"destination_namespace": namespace, "destination_root": root,
			"aliases": []string{}, "missing_reference_policy": "preserve-orphans",
		}},
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	payload := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: data, Digest: public.MaintenanceBytesDigest(data)}
	f := &m0FramedFixture{registry: pluginserver.NewRegistry(), selected: pluginserver.InactiveM0Selection{DBPath: path, ProjectRoot: root, Namespace: namespace, Plan: payload}}
	f.request = public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{
		Target:    public.MaintenanceTarget{OwnerID: "provider", StoreID: namespace, Root: root},
		Plan:      public.MaintenancePlanRef{PlanID: "framed-plan", Digest: payload.Digest, ManifestDigest: public.MaintenanceBytesDigest(nil)},
		SessionID: "framed-session", Epoch: "0", PrincipalID: fmt.Sprintf("uid:%d", os.Geteuid()),
	}, Payload: payload, Prepare: true, Limit: 64, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	return f
}

func withM0Provider(t *testing.T, f *m0FramedFixture) func() error {
	t.Helper()
	closeOwner, err := pluginserver.RegisterInactiveM0Handlers(f.registry, f.selected)
	if err != nil {
		t.Fatalf("partial maintenance profile accepted before Begin: constructor opened storage: %v", err)
	}
	t.Cleanup(func() {
		if err := closeOwner(); err != nil {
			t.Error(err)
		}
	})
	return closeOwner
}

// m0RoundTrip traverses real framing, Serve, Registry and the production bridge.
// Replies are never fabricated; each invocation represents a new connection.
func m0RoundTrip(t *testing.T, registry *pluginserver.Registry, method string, raw json.RawMessage) transport.Response {
	t.Helper()
	var input, output bytes.Buffer
	writer := transport.NewWriter(&input)
	if err := writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion, Capabilities: map[string]bool{}}); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err := writer.WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: "m0-framed"}); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	server := pluginserver.NewServer("inactive-m0", "test", []string{}, registry)
	if err := server.Serve(t.Context(), &input, &output); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	reader := transport.NewReader(&output)
	frame, err := reader.ReadFrame()
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	var init transport.InitResponse
	if err := json.Unmarshal(frame, &init); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if init.Type != transport.TypeInitResponse || len(init.Components) != 0 {
		t.Fatalf("inactive methods advertised as capabilities: %+v", init)
	}
	frame, err = reader.ReadFrame()
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	var reply transport.Response
	if err := json.Unmarshal(frame, &reply); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if reply.Type != transport.TypeResponse || reply.RequestID != "m0-framed" {
		t.Fatalf("wrong response correlation: %+v", reply)
	}
	return reply
}

func (f *m0FramedFixture) call(t *testing.T, method string, p public.MaintenanceRequest) transport.Response {
	t.Helper()
	raw, err := public.EncodeMaintenanceParams(method, p)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	return m0RoundTrip(t, f.registry, method, raw)
}

func requireM0Refusal(t *testing.T, reply transport.Response, code, kind, method string, p public.MaintenanceRequest) {
	t.Helper()
	if reply.Error == nil || reply.Error.Code != code {
		t.Fatalf("partial maintenance profile accepted before Begin: want %s/%s, got %+v", code, kind, reply)
	}
	raw, err := json.Marshal(reply.Error.Details)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	detail, err := public.DecodeMaintenanceErrorDetails(code, raw)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if detail.ErrorKind != kind || detail.Method != method || detail.OperationID != p.OperationID || detail.SessionID != p.Session.SessionID {
		t.Fatalf("incorrect correlated maintenance refusal: %+v", detail)
	}
}

func TestM0InactiveBackendRefusesBeforeOpen(t *testing.T) {
	method := public.MethodMaintenanceSessionState
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("version-%d", version), func(t *testing.T) {
			f := newM0FramedFixture(t, version, false)
			withM0Provider(t, f)
			if version == 1 {
				p := f.request
				p.Prepare, p.Limit, p.OperationID = false, 0, "legacy-begin"
				d := public.MaintenanceBytesDigest(nil)
				p.Sources = []public.MaintenanceSource{{SourceID: "source", OwnerID: "provider", StoreID: f.selected.Namespace, Root: f.selected.ProjectRoot, Aliases: []string{}, Identity: "source", SchemaDigest: d, LogicalDigest: d, ExportDigest: d, PreconditionDigest: d, PreconditionsClear: true, Payload: p.Payload, InventoryRequest: p.Payload, SnapshotRequest: p.Payload}}
				p.Targets = []public.MaintenanceTarget{p.Session.Target}
				requireM0Refusal(t, f.call(t, public.MethodMaintenanceSessionBegin, p), "METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", public.MethodMaintenanceSessionBegin, p)
			}
			for _, arm := range []string{"worker", "principal", "target", "support"} {
				t.Run(arm, func(t *testing.T) {
					p := f.request
					code, kind := "METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported"
					switch arm {
					case "worker":
						t.Setenv("WEFT_WORKER_CREDENTIAL", "untrusted")
						code, kind = "UNAUTHORIZED", "maintenance_operator_required"
					case "principal":
						p.Session.PrincipalID = "uid:spoof"
						code, kind = "FORBIDDEN", "maintenance_principal_mismatch"
					case "target":
						p.Session.Target.StoreID = "different-owner"
						code, kind = "FORBIDDEN", "maintenance_owner_mismatch"
					case "support":
						if version == 2 {
							p.Payload.Data = []byte(`{}`)
							p.Payload.Digest = public.MaintenanceBytesDigest(p.Payload.Data)
						}
					}
					requireM0Refusal(t, f.call(t, method, p), code, kind, method, p)
					if _, err := os.Stat(filepath.Dir(f.selected.DBPath)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("before-open refusal created source parent: %v", err)
					}
				})
			}
		})
	}
}

func TestM0InactiveBackendFramedPreparation(t *testing.T) {
	f := newM0FramedFixture(t, 2, true)
	closeOwner := withM0Provider(t, f)
	// Caller mutation must not replace the captured operator selection.
	f.request.Payload.Data = append([]byte(nil), f.request.Payload.Data...)
	f.selected.Plan.Data[0] = '!'
	reply := f.call(t, public.MethodMaintenanceSessionState, f.request)
	if reply.Error != nil {
		t.Fatalf("real provider preparation failed: %+v", reply.Error)
	}
	result, err := public.DecodeMaintenanceResponse(public.MethodMaintenanceSessionState, f.request, reply.Result)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if result.Phase != "available" || len(result.Sources) != 1 || result.Payload.Digest == f.request.Payload.Digest {
		t.Fatalf("preparation did not inspect real owner: %+v", result)
	}
	state := f.request
	state.Prepare = false
	state.Payload = public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}
	read := f.call(t, public.MethodMaintenanceSessionState, state)
	if read.Error != nil {
		t.Fatalf("real provider state read failed: %+v", read.Error)
	}
	if _, err := public.DecodeMaintenanceResponse(public.MethodMaintenanceSessionState, state, read.Result); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err := closeOwner(); err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	requireM0Refusal(t, f.call(t, public.MethodMaintenanceSessionState, f.request), "INTERNAL_ERROR", "maintenance_storage_unavailable", public.MethodMaintenanceSessionState, f.request)
}

func TestM0InactiveBackendSixFramedMethods(t *testing.T) {
	f := newM0FramedFixture(t, 2, false)
	withM0Provider(t, f)
	for _, method := range public.MaintenanceMethods() {
		t.Run(method, func(t *testing.T) {
			reply := m0RoundTrip(t, f.registry, method, json.RawMessage(`{}`))
			if reply.Error == nil || reply.Error.Code == "NOT_FOUND" || reply.Error.Code == "INTERNAL_ERROR" {
				t.Fatalf("existing maintenance decoder was bypassed: %+v", reply)
			}
		})
	}
	ordinary := pluginserver.NewRegistry()
	reply := f.call(t, public.MethodMaintenanceSessionState, f.request)
	if reply.Error == nil {
		t.Fatal("missing existing owner unexpectedly opened")
	}
	raw, err := public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, f.request)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if reply := m0RoundTrip(t, ordinary, public.MethodMaintenanceSessionState, raw); reply.Error == nil || reply.Error.Code != "NOT_FOUND" {
		t.Fatal("ordinary registry acquired maintenance registration")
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
	p, err := weftlocal.New(providerPath, weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	leaser, err := p.DaemonCapabilities().NewTaskLeaser("fixture", root, nil)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	namespace, err := leaser.DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = p.Close(); err != nil {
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
	f.provider = &handoffProcess{t: t, selected: pluginserver.InactiveM0Selection{DBPath: providerPath, ProjectRoot: root, Namespace: namespace, Plan: providerPayload}, target: f.pp.Session.Target, discovery: f.pp}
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
	sources       []public.MaintenanceSource
	t             *testing.T
	selected      pluginserver.InactiveM0Selection
	target        public.MaintenanceTarget
	starts, joins int
	discovery     public.MaintenanceRequest
}

type handoffEndpoint struct {
	issued    *[]public.MaintenanceSource
	writer    *transport.Writer
	reader    *transport.Reader
	discovery public.MaintenanceRequest
	target    public.MaintenanceTarget
	next      int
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
	return public.DecodeMaintenanceResponse(method, p, response.Result)
}

func (p *handoffProcess) WithEndpoint(ctx context.Context, accept func(m0inventory.M0Endpoint) error) (err error) {
	selected, err := json.Marshal(p.selected)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestM0HandoffProviderProcess$", "--", "m0-handoff-provider", string(selected))
	execproc.ConfigureCommand(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return errors.Join(err, input.Close())
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return errors.Join(err, input.Close(), output.Close())
	}
	p.starts++
	defer func() {
		closeErr := input.Close()
		waitErr := cmd.Wait()
		p.joins++
		if os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST") == "1" {
			p.t.Logf("support joined pid=%d state=%v starts=%d joins=%d", cmd.Process.Pid, cmd.ProcessState, p.starts, p.joins)
		}
		if waitErr != nil {
			waitErr = fmt.Errorf("provider child exit=%v stderr=%q", waitErr, stderr.String())
		}
		err = errors.Join(err, closeErr, waitErr)
	}()
	endpoint := &handoffEndpoint{issued: &p.sources, writer: transport.NewWriter(input), reader: transport.NewReader(output), target: p.target, discovery: p.discovery}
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
	if ready.Type != transport.TypeInitResponse {
		return errors.New("provider readiness acknowledgement unavailable")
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
}

func TestM0HandoffProviderProcess(t *testing.T) {
	for i, arg := range os.Args {
		if arg == "m0-handoff-provider" && i+1 < len(os.Args) {
			var selected pluginserver.InactiveM0Selection
			if err := json.Unmarshal([]byte(os.Args[i+1]), &selected); err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
			registry := pluginserver.NewRegistry()
			closeOwner, err := pluginserver.RegisterInactiveM0Handlers(registry, selected)
			if err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
			defer func() {
				if e := closeOwner(); e != nil {
					t.Error(e)
				}
			}()
			if err = pluginserver.NewServer("inactive-m0", "test", []string{}, registry).Serve(t.Context(), os.Stdin, os.Stdout); err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
			return
		}
	}
}

func runM0CompleteHandoffFramed(t *testing.T) {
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

func TestM0CompleteDataAndProofStagingFramed(t *testing.T) { runM0CompleteHandoffFramed(t) }
func TestM0OpaqueExportPrepareApplyFramed(t *testing.T)    { runM0CompleteHandoffFramed(t) }
func TestM0PreparationLostReplyFramed(t *testing.T)        { runM0CompleteHandoffFramed(t) }
func TestM0CheckpointLostReplyFramed(t *testing.T)         { runM0CompleteHandoffFramed(t) }

func TestM0WitnessEpochBindingFramed(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, provider m0inventory.M0Endpoint, n, p public.MaintenanceResult) error {
		inputs := append(handoffExportAll(t, native, n, f.provider.sources...), handoffExportAll(t, provider, p, f.provider.sources...)...)
		positive := public.MaintenanceRequest{Version: 1, Session: p.Session, OperationID: "witness-binding-positive", Mode: "prepare", Inputs: inputs, Commands: []public.MaintenanceCommand{}}
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, positive); e != nil {
			return fmt.Errorf("witness positive staging failed: %w", e)
		}
		// Individual public Resume is phase-local. Its genuine P05 projection has a
		// different MaintenanceSession.Epoch; the receiver is deliberately still E1.
		resume := public.MaintenanceRequest{Version: 1, Session: n.Session, OperationID: "witness-binding-resume", Payload: n.Payload}
		current, e := native.Call(t.Context(), public.MethodMaintenanceSessionResume, resume)
		if e != nil {
			return e
		}
		state := handoffState(current.Session, "")
		var foreign public.MaintenanceExport
		found := false
		for {
			view, e := native.Call(t.Context(), public.MethodMaintenanceSessionState, state)
			if e != nil {
				return e
			}
			if len(view.Sources) != 1 {
				return errors.New("native witness view unavailable")
			}
			if strings.HasPrefix(view.Sources[0].SourceID, "adhoc:") {
				request := public.MaintenanceRequest{Version: 1, Session: current.Session, Payload: view.Sources[0].InventoryRequest, SnapshotID: view.SnapshotID, Limit: 64}
				result, e := native.Call(t.Context(), public.MethodMaintenanceSourceInventory, request)
				if e != nil {
					return e
				}
				if len(result.Exports) != 1 {
					return errors.New("witness projection unavailable")
				}
				foreign = result.Exports[0]
				found = true
				break
			}
			if view.NextCursor == "" {
				break
			}
			state.Cursor = view.NextCursor
		}
		if !found || current.Session.Epoch == p.Session.Epoch {
			t.Fatal("cross-session witness control not reached")
		}
		// No nested response is fabricated or edited: only the owner-issued E2 capsule replaces E1.
		bad := append([]public.MaintenanceExport{}, inputs...)
		replaced := false
		for i, input := range bad {
			if input.SourceID == foreign.SourceID && input.SnapshotID == foreign.SnapshotID {
				bad[i] = foreign
				replaced = true
			}
		}
		if !replaced {
			t.Fatal("foreign witness control not reached")
		}
		negative := positive
		negative.OperationID = "witness-binding-foreign"
		negative.Inputs = bad
		if _, e = provider.Call(t.Context(), public.MethodMaintenanceProgress, negative); e == nil {
			t.Fatal("cross-session witness transport accepted")
		}
		positive.OperationID = "witness-binding-restored"
		if _, e = provider.Call(t.Context(), public.MethodMaintenanceProgress, positive); e != nil {
			return e
		}
		reached = true
		t.Log("REACHED: valid vector, real foreign-epoch P05 projection refused, original vector still stages")
		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reached {
		t.Fatal("witness binding assertion not reached")
	}
}
func TestM0ViewAndCompletenessRefusalsFramed(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, provider m0inventory.M0Endpoint, n, p public.MaintenanceResult) error {
		inputs := append(handoffExportAll(t, native, n, f.provider.sources...), handoffExportAll(t, provider, p, f.provider.sources...)...)
		base := public.MaintenanceRequest{Version: 1, Session: p.Session, OperationID: "views-positive", Mode: "prepare", Inputs: inputs, Commands: []public.MaintenanceCommand{}}
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, base); e != nil {
			return fmt.Errorf("complete data-plus-proof staging rejected: %w", e)
		}
		index := -1
		for i, input := range inputs {
			if input.Kind != "records" || input.Payload.Format != maintenance.SourceRowsFormat {
				continue
			}
			rows, e := maintenance.DecodeSourceRows(input.Payload)
			if e != nil {
				return e
			}
			if len(rows.RecordFormats) > 0 && rows.RecordFormats[0] == public.MethodMaintenanceSessionBegin {
				index = i
				break
			}
		}
		if index < 0 {
			t.Fatal("proof-view control not reached")
		}
		missing := base
		missing.OperationID = "missing-view"
		missing.Inputs = append(append([]public.MaintenanceExport{}, inputs[:index]...), inputs[index+1:]...)
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, missing); e == nil {
			t.Fatal("unprepared handoff command accepted")
		}
		extra := inputs[index]
		extra.SnapshotID = "m0v:" + public.MaintenanceBytesDigest([]byte("foreign-image-view"))
		relabeled := base
		relabeled.OperationID = "foreign-view"
		relabeled.Inputs = append(append([]public.MaintenanceExport{}, inputs...), extra)
		// Payload and base dataset remain unchanged; the codec/session recomputes the
		// neutral request commitment over the new, syntactically valid view label.
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, relabeled); e == nil {
			t.Fatal("cross-view handoff accepted")
		}
		duplicate := base
		duplicate.OperationID = "duplicate-complete-view"
		duplicate.Inputs = append(append([]public.MaintenanceExport{}, inputs...), inputs[index])
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, duplicate); e == nil {
			t.Fatal("duplicate complete view accepted")
		}
		base.OperationID = "views-restored"
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, base); e != nil {
			return e
		}
		reached = true
		t.Log("REACHED: complete staging and missing/foreign/duplicate view refusals without effects")
		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reached {
		t.Fatal("view/refusal assertion not reached")
	}
}

func TestM0StaleArtifactAfterResumeFramed(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(_, provider m0inventory.M0Endpoint, _, p public.MaintenanceResult) error {
		if len(p.Checkpoints) != 1 {
			t.Fatal("provider source not reached")
		}
		query, e := handoffImageQuery(p.Checkpoints[0].SourceID, f.provider.sources...)
		if e != nil {
			return e
		}
		request := public.MaintenanceRequest{Version: 1, Session: p.Session, OperationID: "stale-provider-image", Payload: query, MaxBytes: 1024}
		image, e := provider.Call(t.Context(), public.MethodMaintenanceSnapshot, request)
		if e != nil {
			return e
		}
		if len(image.Artifacts) != 1 {
			t.Fatal("artifact control not reached")
		}
		request.ArtifactID = image.Artifacts[0].ArtifactID
		before, e := provider.Call(t.Context(), public.MethodMaintenanceSnapshot, request)
		if e != nil {
			return e
		}
		resume := public.MaintenanceRequest{Version: 1, Session: p.Session, OperationID: "provider-resume", Payload: p.Payload}
		current, e := provider.Call(t.Context(), public.MethodMaintenanceSessionResume, resume)
		if e != nil {
			return e
		}
		if current.Session.Epoch == p.Session.Epoch {
			t.Fatal("actual Resume did not advance epoch")
		}
		if _, e = provider.Call(t.Context(), public.MethodMaintenanceSnapshot, request); e == nil {
			t.Fatal("stale session artifact or command accepted")
		}
		request.Session = current.Session
		after, e := provider.Call(t.Context(), public.MethodMaintenanceSnapshot, request)
		if e != nil {
			return e
		}
		if len(before.Artifacts) != 1 || len(after.Artifacts) != 1 || !bytes.Equal(before.Artifacts[0].Data, after.Artifacts[0].Data) {
			t.Fatal("retained image changed at current epoch")
		}
		reached = true
		t.Log("REACHED: actual provider Resume, stale request refused, old image readable at current epoch")
		return nil
	})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reached {
		t.Fatal("stale request assertion not reached")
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

func TestHandoffImageQueryUsesOwnerRequest(t *testing.T) {
	f := newM0FramedFixture(t, 2, true)
	withM0Provider(t, f)
	raw, err := public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, f.request)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	response := m0RoundTrip(t, f.registry, public.MethodMaintenanceSessionState, raw)
	if response.Error != nil {
		t.Fatal(response.Error)
	}
	prepared, err := public.DecodeMaintenanceResponse(public.MethodMaintenanceSessionState, f.request, response.Result)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if len(prepared.Sources) != 1 {
		t.Fatal("provider source not issued")
	}
	query, err := handoffImageQuery(prepared.Sources[0].SourceID)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if !reflect.DeepEqual(query, prepared.Sources[0].SnapshotRequest) {
		t.Fatal("handoff Snapshot query differs from owner-issued request")
	}
}

// Select the same proof view as each production owner's closed query codec.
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
