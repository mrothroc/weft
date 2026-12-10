package m0inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/sqliteguard"
)

// M0Endpoint is a phase-local administrative endpoint, not activation authority.
type M0Endpoint interface {
	Preflight(string, public.MaintenanceRequest) error
	Target(context.Context) (public.MaintenanceTarget, error)
	Call(context.Context, string, public.MaintenanceRequest) (public.MaintenanceResult, error)
}

// M0ProviderProcess must join its exact process before returning, including on error.
type M0ProviderProcess interface {
	WithEndpoint(context.Context, func(M0Endpoint) error) error
}
type NativeM0Selection struct {
	Path      string
	Adhoc     adhoclease.Config
	Census    maintenance.ProjectCensusRequest
	CacheRoot string
}
type NativeM0 struct {
	mu          sync.Mutex
	selected    NativeM0Selection
	owner       *escalation.M0NativeOwner
	prepare     public.MaintenanceRequest
	plan        sqliteguard.Plan
	active      *escalation.M0Observation
	reservation *sqliteguard.Reservation
	cut         context.Context
	begin       public.MaintenanceRequest
	closed      atomic.Bool
}
type PreparedM0Handoff struct {
	mu                                                         sync.Mutex
	native                                                     *NativeM0
	provider                                                   M0ProviderProcess
	intent                                                     *maintenance.IntentLock
	drained                                                    maintenance.Census
	nativePrepare, providerPrepare, nativeBegin, providerBegin public.MaintenanceRequest
	used                                                       bool
}

func m0HandoffRefusal(method string, p public.MaintenanceRequest, cause error) error {
	return &handoffRefusal{public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", method, p.OperationID, p.Session.SessionID), cause}
}

// Causes remain locally recoverable; formatting preserves the redacted public refusal.
type handoffRefusal struct{ refusal, cause error }

func (e *handoffRefusal) Error() string   { return e.refusal.Error() }
func (e *handoffRefusal) Unwrap() []error { return []error{e.refusal, e.cause} }
func m0Principal(method string, p public.MaintenanceRequest) error {
	if os.Getenv("WEFT_WORKER_CREDENTIAL") != "" {
		return public.MaintenanceError("UNAUTHORIZED", "maintenance_operator_required", method, p.OperationID, p.Session.SessionID)
	}
	if p.Session.PrincipalID != "uid:"+strconv.Itoa(os.Geteuid()) {
		return public.MaintenanceError("FORBIDDEN", "maintenance_principal_mismatch", method, p.OperationID, p.Session.SessionID)
	}
	return nil
}
func OpenInactiveNativeM0(ctx context.Context, selected NativeM0Selection, prepare public.MaintenanceRequest) (*NativeM0, error) {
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
	n.owner, err = escalation.OpenM0Owner(ctx, selected.Path, frozen, escalation.M0NativePorts{Admission: n.captureAdmission, Adhoc: n.observeAdhoc, Quiescence: n.quiescence})
	if err != nil {
		return nil, err
	}
	return n, nil
}
func (n *NativeM0) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed.Load() {
		return nil
	}
	n.closed.Store(true)
	return n.owner.Close()
}
func (n *NativeM0) Preflight(method string, p public.MaintenanceRequest) error {
	if n == nil || n.closed.Load() {
		return m0HandoffRefusal(method, p, errors.New("closed native endpoint"))
	}
	if err := m0Principal(method, p); err != nil {
		return err
	}
	if p.Session.Plan.PlanID != n.plan.ID || p.Session.SessionID != n.prepare.Session.SessionID {
		return m0HandoffRefusal(method, p, errors.New("native invocation identity mismatch"))
	}
	if p.Session.Target != n.prepare.Session.Target {
		return public.MaintenanceError("FORBIDDEN", "maintenance_owner_mismatch", method, p.OperationID, p.Session.SessionID)
	}
	return escalation.PreflightM0Profile(n.prepare.Payload, method, p)
}
func (n *NativeM0) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	if n == nil || n.closed.Load() || ctx.Err() != nil {
		return public.MaintenanceTarget{}, sqliteguard.ErrConflict
	}
	if err := m0Principal(public.MethodMaintenanceSessionState, n.prepare); err != nil {
		return public.MaintenanceTarget{}, err
	}
	identity, err := sqliteguard.FileIdentity(n.selected.Path)
	if err != nil {
		return public.MaintenanceTarget{}, err
	}
	if identity != n.prepare.Session.Target.StoreID {
		return public.MaintenanceTarget{}, sqliteguard.ErrConflict
	}
	return n.prepare.Session.Target, nil
}
func m0Freeze(method string, p public.MaintenanceRequest) (public.MaintenanceRequest, error) {
	raw, err := public.EncodeMaintenanceParams(method, p)
	if err != nil {
		return public.MaintenanceRequest{}, err
	}
	return public.DecodeMaintenanceParams(method, raw)
}
func (n *NativeM0) Call(ctx context.Context, method string, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.call(ctx, method, p)
}
func (n *NativeM0) call(ctx context.Context, method string, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	p, err = m0Freeze(method, p)
	if err != nil {
		return out, err
	}
	if err = n.Preflight(method, p); err != nil {
		return out, err
	}
	switch method {
	case public.MethodMaintenanceSessionState:
		if p.Prepare {
			out, err = n.owner.Prepare(ctx, p)
		} else if p.OperationID != "" {
			out, err = n.owner.ReadSession(ctx, p)
		} else {
			out, err = n.owner.ReadM0Views(ctx, p)
		}
	case public.MethodMaintenanceSessionBegin:
		out, err = n.beginReserved(ctx, p)
	case public.MethodMaintenanceSessionResume:
		if err = n.owner.PreflightMaintenance(method, p); err != nil {
			return out, err
		}
		var session *sqliteguard.Session
		session, err = n.owner.ResumeSession(ctx, p)
		if err == nil {
			out, err = session.OriginalSessionResult(ctx, method, p)
		}
	case public.MethodMaintenanceSourceInventory:
		out, err = n.owner.ReadInventory(ctx, p)
	case public.MethodMaintenanceSnapshot:
		if p.ArtifactID != "" {
			out, err = n.owner.ReadRetainedArtifact(ctx, p)
			break
		}
		fallthrough
	case public.MethodMaintenanceProgress:
		if err = n.owner.PreflightMaintenance(method, p); err != nil {
			return out, err
		}
		var session *sqliteguard.Session
		session, err = n.owner.CurrentSession(ctx, p.Session)
		if err == nil {
			out, err = session.Execute(ctx, method, p)
		}
	}
	if err != nil {
		return out, err
	}
	if method == public.MethodMaintenanceSessionState && out.Phase == "legacy" {
		out.Phase = "available"
	}
	raw, err := public.EncodeMaintenanceResult(method, out)
	if err != nil {
		return out, err
	}
	return public.DecodeMaintenanceResponse(method, p, raw)
}
func (n *NativeM0) captureAdmission(ctx context.Context, image string, _ sqliteguard.Plan) (escalation.M0Observation, error) {
	if image == "" {
		image = n.selected.Path
	}
	capture, err := admissionstore.New(image).CaptureMaintenanceInventory(ctx, "admission:"+n.selected.Census.SourceIdentity)
	if err != nil {
		return escalation.M0Observation{}, err
	}
	schema, digest, total, clear := capture.Facts()
	pages := []public.MaintenancePayload{}
	for first := uint64(0); ; first += 64 {
		page, e := capture.Page(first, 64)
		if e != nil {
			return escalation.M0Observation{}, e
		}
		pages = append(pages, page)
		if first+64 >= total {
			break
		}
	}
	return escalation.M0Observation{Source: public.MaintenanceSource{SourceID: "admission:" + n.selected.Census.SourceIdentity, SchemaDigest: schema, LogicalDigest: digest, PreconditionsClear: clear}, Pages: pages, Total: total}, nil
}
func validateM0WitnessExport(payload public.MaintenancePayload) error {
	rows, err := maintenance.DecodeSourceRows(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(rows.RecordFormats, []string{"adhoc-provenance-v1", "adhoc-witness-v1"}) || len(rows.Records) != 2 {
		return sqliteguard.ErrConflict
	}
	return nil
}
func m0Observation(digest string, payload public.MaintenancePayload) (escalation.M0Observation, error) {
	if err := validateM0WitnessExport(payload); err != nil {
		return escalation.M0Observation{}, err
	}
	rows, err := maintenance.DecodeSourceRows(payload)
	if err != nil {
		return escalation.M0Observation{}, err
	}
	return escalation.M0Observation{Source: public.MaintenanceSource{SourceID: rows.SourceID, SchemaDigest: rows.SchemaDigest, LogicalDigest: digest, PreconditionsClear: true}, EvidenceDigest: digest, Pages: []public.MaintenancePayload{payload}, Total: uint64(len(rows.Records))}, nil
}
func (n *NativeM0) observeAdhoc(ctx context.Context, plan sqliteguard.Plan) (out escalation.M0Observation, err error) {
	if n.active != nil {
		if n.cut == nil || !sqliteguard.SamePreparedObservation(ctx, n.cut, n.selected.Path) {
			return out, sqliteguard.ErrConflict
		}
		return *n.active, nil
	}
	if plan.Maintenance == nil {
		err = WithWitnessExport(ctx, n.selected.Adhoc, "", func(digest string, payload public.MaintenancePayload) error {
			out, err = m0Observation(digest, payload)
			return err
		})
		return out, err
	}
	for _, source := range plan.Maintenance.Sources {
		if source.SourceID != "adhoc:"+n.selected.Census.SourceIdentity {
			continue
		}
		digest, _, _, e := escalation.DecodeM0WitnessReference(source.Payload)
		if e != nil {
			return out, e
		}
		binding, e := BindQuiescence(n.selected.Adhoc, n.selected.Census.SourceIdentity, digest)
		if e != nil {
			return out, e
		}
		err = binding.With(ctx, func(observed string) error {
			out = escalation.M0Observation{Source: source, EvidenceDigest: observed, Total: 2}
			return nil
		})
		return out, err
	}
	return out, sqliteguard.ErrConflict
}
func (n *NativeM0) quiescence(method string, p public.MaintenanceRequest) error {
	if method != public.MethodMaintenanceSessionBegin {
		return nil
	}
	if n.reservation == nil || n.active == nil || n.cut == nil || !reflect.DeepEqual(p, n.begin) || !sqliteguard.PreparedObservationMatches(n.cut, n.selected.Path) {
		return m0HandoffRefusal(method, p, errors.New("missing live native reservation/inspection"))
	}
	return maintenance.ProjectQuiescencePrecondition(n.cut, n.selected.Census)(method, p)
}
func (n *NativeM0) beginReserved(ctx context.Context, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	if n.reservation == nil || n.cut == nil || !sqliteguard.SamePreparedObservation(ctx, n.cut, n.selected.Path) {
		return public.MaintenanceResult{}, m0HandoffRefusal(public.MethodMaintenanceSessionBegin, p, errors.New("begin outside handoff cut"))
	}
	plan, err := escalation.DecodeM0Plan(p.Payload)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	session, err := n.owner.BeginReservedMaintenanceSession(ctx, n.reservation, plan, p)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	return session.OriginalSessionResult(ctx, public.MethodMaintenanceSessionBegin, p)
}
func (n *NativeM0) retainWitness(ctx context.Context, begin public.MaintenanceResult) (public.MaintenanceResult, error) {
	var source public.MaintenanceSource
	for _, s := range n.begin.Sources {
		if strings.HasPrefix(s.SourceID, "adhoc:") {
			source = s
		}
	}
	raw, err := json.Marshal([]string{begin.Session.SessionID, begin.Session.Plan.PlanID, begin.Session.Plan.ManifestDigest, source.SourceID})
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	p := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "m0ws:" + public.MaintenanceBytesDigest(raw), Payload: source.SnapshotRequest, MaxBytes: 16384}
	result, err := n.call(ctx, public.MethodMaintenanceSnapshot, p)
	if err != nil {
		return result, err
	}
	if len(result.Artifacts) != 1 || n.active == nil {
		return result, sqliteguard.ErrConflict
	}
	p.ArtifactID = result.Artifacts[0].ArtifactID
	chunks := []public.MaintenanceArtifact{}
	data := []byte{}
	for p.Offset < result.Artifacts[0].SizeBytes {
		read, e := n.call(ctx, public.MethodMaintenanceSnapshot, p)
		if e != nil {
			return result, e
		}
		if len(read.Artifacts) != 1 || len(read.Artifacts[0].Data) == 0 {
			return result, sqliteguard.ErrConflict
		}
		chunk := read.Artifacts[0]
		chunks = append(chunks, chunk)
		data = append(data, chunk.Data...)
		p.Offset += uint64(len(chunk.Data))
	}
	original := n.active.Pages[0]
	if err = (sqliteguard.SnapshotArtifact{Digest: original.Digest}).VerifyChunks(result.Artifacts[0], chunks); err != nil {
		return result, err
	}
	if !bytes.Equal(data, original.Data) {
		return result, sqliteguard.ErrConflict
	}
	return result, nil
}
func PrepareM0Handoff(ctx context.Context, native *NativeM0, provider M0ProviderProcess, intent *maintenance.IntentLock, drained maintenance.Census, nativePrepare, providerPrepare, nativeBegin, providerBegin public.MaintenanceRequest) (*PreparedM0Handoff, error) {
	if nativeBegin.Session.SessionID != providerBegin.Session.SessionID || nativePrepare.Session.SessionID != providerPrepare.Session.SessionID {
		return nil, m0HandoffRefusal(public.MethodMaintenanceSessionBegin, nativeBegin, errors.New("owner session correlation differs"))
	}
	if native == nil || provider == nil || intent == nil {
		return nil, sqliteguard.ErrConflict
	}
	if err := intent.CheckQuiescent(ctx, drained); err != nil {
		return nil, err
	}
	native.mu.Lock()
	defer native.mu.Unlock()
	if native.closed.Load() {
		return nil, sqliteguard.ErrConflict
	}
	if err := native.Preflight(public.MethodMaintenanceSessionState, nativePrepare); err != nil {
		return nil, err
	}
	result, err := native.call(ctx, public.MethodMaintenanceSessionState, nativePrepare)
	if err != nil {
		return nil, err
	}
	np, nb, err := m0PreparedRequests(nativePrepare, nativeBegin, result)
	if err != nil {
		return nil, err
	}
	var pp, pb public.MaintenanceRequest
	err = provider.WithEndpoint(ctx, func(endpoint M0Endpoint) error {
		if endpoint == nil {
			return sqliteguard.ErrConflict
		}
		if e := endpoint.Preflight(public.MethodMaintenanceSessionState, providerPrepare); e != nil {
			return e
		}
		target, e := endpoint.Target(ctx)
		if e != nil {
			return e
		}
		if target != providerPrepare.Session.Target {
			return sqliteguard.ErrConflict
		}
		result, e := endpoint.Call(ctx, public.MethodMaintenanceSessionState, providerPrepare)
		if e != nil {
			return e
		}
		pp, pb, e = m0PreparedRequests(providerPrepare, providerBegin, result)
		if e != nil {
			return e
		}
		sources := append(append([]public.MaintenanceSource{}, nb.Sources...), pb.Sources...)
		targets := []public.MaintenanceTarget{nb.Session.Target, pb.Session.Target}
		for _, p := range []*public.MaintenanceRequest{&np, &pp, &nb, &pb} {
			p.Sources = append([]public.MaintenanceSource{}, sources...)
			p.Targets = append([]public.MaintenanceTarget{}, targets...)
			digest, e := public.MaintenanceManifestDigest(p.Session.Plan.PlanID, p.Sources, p.Targets)
			if e != nil {
				return e
			}
			p.Session.Plan.ManifestDigest = digest
		}
		if nb.Session.Plan.PlanID != pb.Session.Plan.PlanID {
			return sqliteguard.ErrConflict
		}
		if e = native.Preflight(public.MethodMaintenanceSessionBegin, nb); e != nil {
			return e
		}
		return endpoint.Preflight(public.MethodMaintenanceSessionBegin, pb)
	})
	if err != nil {
		return nil, err
	}
	for _, p := range []*public.MaintenanceRequest{&np, &pp, &nb, &pb} {
		method := public.MethodMaintenanceSessionBegin
		if p.Prepare {
			method = public.MethodMaintenanceSessionState
		}
		frozen, e := m0Freeze(method, *p)
		if e != nil {
			return nil, e
		}
		*p = frozen
	}
	if err = intent.CheckQuiescent(ctx, drained); err != nil {
		return nil, err
	}
	return &PreparedM0Handoff{native: native, provider: provider, intent: intent, drained: drained, nativePrepare: np, providerPrepare: pp, nativeBegin: nb, providerBegin: pb}, nil
}
func m0PreparedRequests(prepare, begin public.MaintenanceRequest, result public.MaintenanceResult) (public.MaintenanceRequest, public.MaintenanceRequest, error) {
	if !prepare.Prepare || !result.Prepared || len(result.Sources) == 0 || begin.Session != prepare.Session || begin.OperationID == "" {
		return prepare, begin, sqliteguard.ErrConflict
	}
	prepare.Payload = result.Payload
	prepare.Session.Plan.Digest = result.Payload.Digest
	prepare.Sources = result.Sources
	prepare.Targets = []public.MaintenanceTarget{prepare.Session.Target}
	begin.Payload = result.Payload
	begin.Session.Plan.Digest = result.Payload.Digest
	begin.Sources = result.Sources
	begin.Targets = prepare.Targets
	begin.Prepare = false
	begin.Limit = 0
	begin.Cursor = ""
	return prepare, begin, nil
}
func BeginM0Handoff(ctx context.Context, prepared *PreparedM0Handoff, accept func(M0Endpoint, M0Endpoint, public.MaintenanceResult, public.MaintenanceResult) error) error {
	if prepared == nil || accept == nil {
		return sqliteguard.ErrConflict
	}
	prepared.mu.Lock()
	defer prepared.mu.Unlock()
	if prepared.used {
		return sqliteguard.ErrConflict
	}
	prepared.used = true
	if err := prepared.intent.CheckQuiescent(ctx, prepared.drained); err != nil {
		return err
	}
	n := prepared.native
	n.mu.Lock()
	if n.closed.Load() {
		n.mu.Unlock()
		return sqliteguard.ErrConflict
	}
	reservation, err := n.owner.Reserve(ctx)
	if err != nil {
		n.mu.Unlock()
		return err
	}
	n.reservation = reservation
	plan, err := escalation.DecodeM0Plan(prepared.nativePrepare.Payload)
	if err == nil {
		err = n.owner.WithPreparedObservation(ctx, plan, prepared.nativePrepare, func(scoped context.Context) error {
			return WithWitnessExport(scoped, n.selected.Adhoc, "", func(digest string, payload public.MaintenancePayload) error {
				observation, e := m0Observation(digest, payload)
				if e != nil {
					return e
				}
				n.active = &observation
				n.cut = scoped
				n.begin = prepared.nativeBegin
				defer func() { n.active = nil; n.cut = nil; n.begin = public.MaintenanceRequest{} }()
				result, e := n.call(scoped, public.MethodMaintenanceSessionBegin, n.begin)
				if e != nil {
					return e
				}
				prepared.nativeBegin.Session = result.Session
				_, e = n.retainWitness(scoped, result)
				return e
			})
		})
	}
	n.reservation = nil
	err = errors.Join(err, reservation.Close())
	n.mu.Unlock()
	if err != nil {
		return err
	}
	// The native writer, observation and provider's preparatory process have all ended.
	return prepared.provider.WithEndpoint(ctx, func(endpoint M0Endpoint) error {
		if endpoint == nil {
			return sqliteguard.ErrConflict
		}
		target, e := endpoint.Target(ctx)
		if e != nil {
			return e
		}
		if target != prepared.providerBegin.Session.Target {
			return sqliteguard.ErrConflict
		}
		if e = endpoint.Preflight(public.MethodMaintenanceSessionBegin, prepared.providerBegin); e != nil {
			return e
		}
		providerResult, e := endpoint.Call(ctx, public.MethodMaintenanceSessionBegin, prepared.providerBegin)
		if e != nil {
			return e
		}
		recovery := public.MaintenanceRequest{Version: 1, Session: prepared.nativeBegin.Session, OperationID: prepared.nativeBegin.OperationID, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 64, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
		nativeResult, e := n.Call(ctx, public.MethodMaintenanceSessionState, recovery)
		if e != nil {
			return e
		}
		return accept(n, endpoint, nativeResult, providerResult)
	})
}

// Compile-time interface check, with no registration or capability advertisement.
var _ M0Endpoint = (*NativeM0)(nil)
