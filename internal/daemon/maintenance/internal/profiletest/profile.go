package profiletest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/sqliteguard"
)

type ProfilePort interface {
	Call(context.Context, string, public.MaintenanceRequest) (public.MaintenanceResult, error)
}
type ownerProfileFixture struct {
	Native   *M0NativeFixture
	Selected OwnerSelection
	NP, PP   public.MaintenanceRequest
}

func profilePayload(format string, value any) public.MaintenancePayload {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return public.MaintenancePayload{Format: format, Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
}
func profileState(s public.MaintenanceSession, op string) public.MaintenanceRequest {
	return public.MaintenanceRequest{Version: 1, Session: s, OperationID: op, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 64, Payload: profilePayload("maintenance-state-v1", nil)}
}
func StateRequest(s public.MaintenanceSession, op string) public.MaintenanceRequest {
	p := profileState(s, op)
	p.Payload.Data = []byte{}
	p.Payload.Digest = public.MaintenanceBytesDigest(nil)
	return p
}
func NewOwnerProfileFixture(t *testing.T, fullHost bool) *ownerProfileFixture {
	t.Helper()
	return newOwnerProfileFixtureIn(t, fullHost, newFixtureRoot(t))
}

func newOwnerProfileFixtureIn(t *testing.T, fullHost bool, root string) *ownerProfileFixture {
	t.Helper()
	n := newNativeFixtureIn(t, root, M0FixtureShape{})
	n.FullHost = fullHost
	path := filepath.Join(n.Root, "provider", "sdlc.db")
	ns, err := OwnerBootstrap(t.Context(), path, n.Root, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	mappings := []sqliteguard.Mapping{{SourceIdentity: n.Identity, SourceRoot: n.Root, ProviderNamespace: ns, RepoRoot: n.Root}, {SourceIdentity: identity, SourceRoot: n.Root, ProviderNamespace: ns, RepoRoot: n.Root}}
	digest, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	plan := sqliteguard.Plan{ID: "owner-profiles", RepoRoot: n.Root, ProviderNamespace: ns, Mappings: mappings, MappingDigest: digest, SourceFingerprint: public.MaintenanceBytesDigest(nil)}
	np := n.Request
	np.Payload = profilePayload("native-maintenance-m0-plan-v2", plan)
	np.Session.Plan.PlanID = plan.ID
	np.Session.Plan.Digest = np.Payload.Digest
	np.Session.SessionID = "owner-profile-session"
	np.Session.PrincipalID = fmt.Sprintf("uid:%d", os.Geteuid())
	pp := np
	pp.Session.Target = public.MaintenanceTarget{OwnerID: "provider", StoreID: ns, Root: n.Root}
	pm := []any{}
	for _, m := range mappings {
		pm = append(pm, map[string]any{"source_identity": m.SourceIdentity, "source_root": m.SourceRoot, "destination_namespace": ns, "destination_root": n.Root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"})
	}
	pp.Payload = profilePayload("local-maintenance-plan-v1", map[string]any{"version": 2, "purpose": "ownership-transfer", "migration_id": plan.ID, "source_fingerprint": "", "mapping_digest": "", "mappings": pm})
	pp.Session.Plan.Digest = pp.Payload.Digest
	if err = n.Owner.Close(); err != nil {
		t.Fatal(err)
	}
	n.Request = np
	n.Owner, err = escalation.OpenM0Owner(t.Context(), n.Path, np, profileNativePorts(t, n))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := n.Owner.Close(); e != nil {
			t.Error(e)
		}
	})
	return &ownerProfileFixture{Native: n, NP: np, PP: pp, Selected: OwnerSelection{DBPath: path, ProjectRoot: n.Root, Namespace: ns, Plan: pp.Payload}}
}

// Match NativeM0.observeAdhoc (handoff.go:263-303): after the protected
// export, use the real bound quiescence observation plus retained witness bytes.
func profileNativePorts(t *testing.T, n *M0NativeFixture) escalation.M0NativePorts {
	ports := n.Ports(t)
	initial := ports.Adhoc
	ports.Adhoc = func(ctx context.Context, plan sqliteguard.Plan) (escalation.M0Observation, error) {
		if n.Active != nil || plan.Maintenance == nil {
			return initial(ctx, plan)
		}
		for _, source := range plan.Maintenance.Sources {
			if source.SourceID != "adhoc:"+n.Identity {
				continue
			}
			digest, _, _, err := escalation.DecodeM0WitnessReference(source.Payload)
			if err != nil {
				return escalation.M0Observation{}, err
			}
			binding, err := m0inventory.BindQuiescence(n.Cfg, n.Identity, digest)
			if err != nil {
				return escalation.M0Observation{}, err
			}
			var out escalation.M0Observation
			err = binding.With(ctx, func(observed string) error {
				out = escalation.M0Observation{Source: source, EvidenceDigest: observed, Total: 2}
				return nil
			})
			return out, err
		}
		return escalation.M0Observation{}, sqliteguard.ErrConflict
	}
	return ports
}

type profileNativePort struct{ Owner *escalation.M0NativeOwner }

func (n profileNativePort) Call(ctx context.Context, method string, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	if err := n.Owner.PreflightMaintenance(method, p); err != nil {
		return public.MaintenanceResult{}, err
	}
	switch method {
	case public.MethodMaintenanceSessionState:
		if p.Prepare {
			return n.Owner.Prepare(ctx, p)
		}
		return n.Owner.ReadM0Views(ctx, p)
	case public.MethodMaintenanceSourceInventory:
		return n.Owner.ReadInventory(ctx, p)
	case public.MethodMaintenanceSessionResume:
		s, err := n.Owner.ResumeSession(ctx, p)
		if err != nil {
			return public.MaintenanceResult{}, err
		}
		return s.OriginalSessionResult(ctx, method, p)
	case public.MethodMaintenanceSnapshot:
		if p.ArtifactID != "" {
			return n.Owner.ReadRetainedArtifact(ctx, p)
		}
	}
	s, err := n.Owner.CurrentSession(ctx, p.Session)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	return s.Execute(ctx, method, p)
}

// Same P09 -> P07 -> NewServer/Serve composition as the production bridge;
// the parent joins the exact test child. No platform binary is relocated.
type FramedPort struct {
	Process *exec.Cmd
	reader  *transport.Reader
	writer  *transport.Writer
}

func (p *FramedPort) Call(_ context.Context, method string, request public.MaintenanceRequest) (public.MaintenanceResult, error) {
	raw, err := public.EncodeMaintenanceParams(method, request)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	frame := transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: uuid.NewString()}
	if err = p.writer.WriteFrame(frame); err != nil {
		return public.MaintenanceResult{}, err
	}
	data, err := p.reader.ReadFrame()
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	var response transport.Response
	if err = json.Unmarshal(data, &response); err != nil {
		return public.MaintenanceResult{}, err
	}
	if response.RequestID != frame.RequestID {
		return public.MaintenanceResult{}, errors.New("owner profile frame correlation")
	}
	if response.Error != nil {
		return public.MaintenanceResult{}, response.Error
	}
	return public.DecodeMaintenanceResponse(method, request, response.Result)
}
func WithOwnerProfileProvider(t *testing.T, f *ownerProfileFixture, accept func(ProfilePort) error) (result error) {
	t.Helper()
	parent := f.Selected.ParentContext
	if parent == nil {
		parent = t.Context()
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd, err := OwnerCommand(ctx, "serve", f.Selected)
	if err != nil {
		return err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr OwnerDiagnostics
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return err
	}

	port := &FramedPort{Process: cmd, reader: transport.NewReader(out), writer: transport.NewWriter(in)}

	// Fatal/Goexit unwinds callbacks without reaching an ordinary return. Join
	// before the next census, with Cleanup as the idempotent final safety net.
	var returned atomic.Bool
	cleanup := sync.OnceValue(func() error {
		closeErr := in.Close()
		grace := f.Selected.CloseWithin
		if grace <= 0 || grace > execproc.CLIWaitDelay {
			grace = execproc.CLIWaitDelay
		}
		fallback := time.AfterFunc(grace, cancel)
		completionErr := OwnerCompletion(port.reader)
		fallback.Stop()
		waitErr := cmd.Wait()
		exitContext := ctx.Err()
		cancel()
		_ = out.Close()
		if f.Selected.OnJoin != nil {
			f.Selected.OnJoin(cmd, stderr.String())
		}
		if waitErr != nil {
			waitErr = fmt.Errorf("provider child pid=%d state=%v stderr=%q: %w", cmd.Process.Pid, cmd.ProcessState, stderr.String(), waitErr)
		}
		return errors.Join(closeErr, completionErr, waitErr, exitContext)
	})
	t.Cleanup(func() {
		if err := cleanup(); err != nil && !returned.Load() {
			t.Error(err)
		}
	})
	defer func() { result = errors.Join(result, cleanup()) }()
	handshake := OwnerReadiness(ctx, f.Selected.ReadyWithin, func() { cancel(); _ = in.Close(); _ = out.Close() }, func() error {
		handshake := port.writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion, Capabilities: map[string]bool{}})
		if handshake == nil {
			frame, e := port.reader.ReadFrame()
			handshake = e
			if e == nil {
				var ready transport.InitResponse
				handshake = json.Unmarshal(frame, &ready)
				if handshake == nil && (ready.Type != transport.TypeInitResponse || ready.ProtocolVersion != transport.ProtocolVersion) {
					handshake = errors.New("provider readiness acknowledgement unavailable")
				}
			}
		}
		return handshake
	})
	result = handshake
	if result == nil {
		result = accept(port)
	}
	returned.Store(true)
	return result
}
func profilePrepare(t *testing.T, port ProfilePort, p public.MaintenanceRequest) public.MaintenanceRequest {
	t.Helper()
	r, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, p)
	if err != nil {
		t.Fatal(err)
	}
	p.Payload = r.Payload
	p.Session.Plan.Digest = r.Payload.Digest
	p.Sources = r.Sources
	return p
}
func profileBeginNative(t *testing.T, f *ownerProfileFixture, p public.MaintenanceRequest) public.MaintenanceResult {
	t.Helper()
	n := f.Native
	plan, err := escalation.DecodeM0Plan(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	reservation, err := n.Owner.Reserve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := reservation.Close(); e != nil {
			t.Error(e)
		}
	}()
	var result public.MaintenanceResult
	preparation := p
	preparation.Prepare = true
	preparation.OperationID = ""
	preparation.Limit = 64
	err = n.Owner.WithPreparedObservation(t.Context(), plan, preparation, func(ctx context.Context) error {
		return m0inventory.WithWitnessExport(ctx, n.Cfg, "", func(digest string, payload public.MaintenancePayload) error {
			rows, e := maintenance.DecodeSourceRows(payload)
			if e != nil {
				return e
			}
			n.Active = &escalation.M0Observation{Source: public.MaintenanceSource{SourceID: rows.SourceID, SchemaDigest: rows.SchemaDigest, LogicalDigest: digest, PreconditionsClear: true}, Pages: []public.MaintenancePayload{payload}, EvidenceDigest: digest, Total: 2}
			defer func() { n.Active = nil }()
			session, e := n.Owner.BeginReservedMaintenanceSession(ctx, reservation, plan, p)
			if e != nil {
				return e
			}
			result, e = session.OriginalSessionResult(ctx, public.MethodMaintenanceSessionBegin, p)
			if e != nil {
				return e
			}
			var witness public.MaintenanceSource
			for _, s := range p.Sources {
				if s.SourceID == "adhoc:"+n.Identity {
					witness = s
				}
			}
			op := profilePayload("unused", []string{result.Session.SessionID, result.Session.Plan.PlanID, result.Session.Plan.ManifestDigest, witness.SourceID}).Digest
			snapshot := public.MaintenanceRequest{Version: 1, Session: result.Session, OperationID: "m0ws:" + op, Payload: witness.SnapshotRequest, MaxBytes: 16384}
			if e = n.Owner.PreflightMaintenance(public.MethodMaintenanceSnapshot, snapshot); e != nil {
				return e
			}
			_, e = session.Execute(ctx, public.MethodMaintenanceSnapshot, snapshot)
			return e
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func profileExports(t *testing.T, port ProfilePort, result public.MaintenanceResult, operation string, sources []public.MaintenanceSource) []public.MaintenanceExport {
	t.Helper()
	ctx := t.Context()
	var source public.MaintenanceSource
	// State discovery is retained-only; snapshot the owner's actual physical source first.
	for _, head := range result.Checkpoints {
		if strings.HasPrefix(head.SourceID, "history:") || strings.HasPrefix(head.SourceID, "provider:") {
			source.SourceID = head.SourceID
		}
	}
	for _, s := range sources {
		if s.SourceID == source.SourceID {
			source = s
		}
	}
	query := source.SnapshotRequest
	snapshot, err := port.Call(ctx, public.MethodMaintenanceSnapshot, public.MaintenanceRequest{Version: 1, Session: result.Session, OperationID: operation, Payload: query, MaxBytes: 16384})
	if err != nil {
		t.Fatal(err)
	}
	exports := append([]public.MaintenanceExport{}, snapshot.Exports...)
	request := StateRequest(result.Session, "")
	for {
		view, e := port.Call(ctx, public.MethodMaintenanceSessionState, request)
		if e != nil {
			t.Fatal(e)
		}
		if len(view.Sources) == 0 {
			break
		}
		if len(view.Sources) != 1 {
			t.Fatal("owner-profile view cardinality")
		}
		// Only the image just selected is eligible; view IDs contain its hash.
		image := snapshot.Exports[0]
		imageDigest := profilePayload("unused", []any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest}).Digest
		eligible := false
		for _, tag := range []string{"data", "session-proof", "witness-transport"} {
			id := "m0v:" + profilePayload("unused", []any{1, view.Sources[0].SourceID, tag, imageDigest}).Digest
			eligible = eligible || view.SnapshotID == id
		}
		if eligible {
			inventory := public.MaintenanceRequest{Version: 1, Session: result.Session, Payload: view.Sources[0].InventoryRequest, SnapshotID: view.SnapshotID, Limit: 64}
			for {
				page, e := port.Call(ctx, public.MethodMaintenanceSourceInventory, inventory)
				if e != nil {
					t.Fatal(e)
				}
				exports = append(exports, page.Exports...)
				if page.NextCursor == "" {
					break
				}
				inventory.Cursor = page.NextCursor
			}
		}
		if view.NextCursor == "" {
			break
		}
		request.Cursor = view.NextCursor
	}
	return exports
}
