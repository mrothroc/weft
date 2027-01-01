package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/process"
)

type reservation struct {
	request daemonproto.WorkSessionReserveParams
	grant   daemonproto.WorkSessionReserveResult
}
type occurrence struct {
	binding  daemonproto.DispatchLifecycleBinding
	handle   daemonproto.DispatchLifecycleHandle
	phase    string
	receipts map[string]daemonproto.DispatchLifecycleReceipt
}

// This provider independently implements the public wire protocol in memory.
// It has no root-module imports and does not use the host's receipt fixture.
type provider struct {
	reservations     map[string]*reservation
	current          *occurrence
	history          map[daemonproto.DispatchLifecycleBinding]bool
	accepted, serial int
}

func refused(kind string) error {
	return daemonproto.ErrorWithKind("CONFLICT", "fake request refused", kind)
}
func (p *provider) token() string { p.serial++; return "token-" + strconv.Itoa(p.serial) }
func (p *provider) fence(b daemonproto.DispatchLifecycleBinding, h daemonproto.DispatchLifecycleHandle, ns string) error {
	if ns != "namespace" {
		return refused(daemonproto.ErrorKindLifecycleNamespace)
	}
	if p.current == nil || p.current.binding != b || p.current.handle != h {
		return refused(daemonproto.ErrorKindLifecycleFenced)
	}
	return nil
}
func (p *provider) reserve(v daemonproto.WorkSessionReserveParams) (any, error) {
	if v.ExpectedProviderNamespace != "namespace" {
		return nil, refused(daemonproto.ErrorKindLifecycleNamespace)
	}
	if prior := p.reservations[v.PreparationID]; prior != nil {
		if !reflect.DeepEqual(prior.request, v) {
			return nil, refused(daemonproto.ErrorKindSessionOwnership)
		}
		return prior.grant, nil
	}
	for _, slot := range p.reservations {
		if slot.request.Begin.TaskID == v.Begin.TaskID && slot.request.Begin.RepoRoot == v.Begin.RepoRoot && slot.grant.State != "released" && slot.grant.State != "abandoned" {
			return nil, refused(daemonproto.ErrorKindSessionReserved)
		}
	}
	g := daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: v.PreparationID, ProviderNamespace: "namespace", SessionID: p.token(), OwnershipToken: p.token(), State: "reserved"}
	p.reservations[v.PreparationID] = &reservation{v, g}
	return g, nil
}
func (p *provider) release(v daemonproto.WorkSessionReleaseParams) (any, error) {
	slot := p.reservations[v.PreparationID]
	if slot == nil || slot.grant.SessionID != v.SessionID || slot.grant.OwnershipToken != v.OwnershipToken || (slot.grant.State != "reserved" && slot.grant.State != "released") {
		return nil, refused(daemonproto.ErrorKindSessionOwnership)
	}
	slot.grant.State = "released"
	return daemonproto.WorkSessionReleaseResult{Version: 1, PreparationID: v.PreparationID, SessionID: v.SessionID, ProviderNamespace: "namespace", State: "released"}, nil
}
func (p *provider) open(v daemonproto.DispatchLifecycleOpenParams) (any, error) {
	slot := p.reservations[v.Binding.PreparationID]
	if slot == nil || slot.grant.SessionID != v.Binding.SessionID || slot.grant.OwnershipToken != v.OwnershipToken || slot.grant.State == "released" {
		return nil, refused(daemonproto.ErrorKindSessionOwnership)
	}
	if v.ExpectedProviderNamespace != "namespace" {
		return nil, refused(daemonproto.ErrorKindLifecycleNamespace)
	}
	generation, _ := strconv.Atoi(v.Generation)
	if p.current != nil {
		previous, _ := strconv.Atoi(p.current.handle.Generation)
		if generation < previous || p.history[v.Binding] {
			return nil, refused(daemonproto.ErrorKindLifecycleFenced)
		}
		if p.current.binding != v.Binding {
			if generation <= previous || p.current.phase != "rejected" {
				return nil, refused(daemonproto.ErrorKindLifecycleConflict)
			}
			p.history[p.current.binding] = true
			p.current = nil
		} else if generation == previous && p.current.handle.ClaimID != v.ClaimID {
			return nil, refused(daemonproto.ErrorKindLifecycleFenced)
		}
	}
	if p.current == nil {
		if slot.grant.State != "reserved" {
			return nil, refused(daemonproto.ErrorKindSessionOwnership)
		}
		p.current = &occurrence{binding: v.Binding, phase: "open", receipts: map[string]daemonproto.DispatchLifecycleReceipt{}}
		run := v.Binding.RunID
		slot.grant.State = "bound"
		slot.grant.RunID = &run
	}
	if p.current.handle.Generation != v.Generation {
		p.current.handle = daemonproto.DispatchLifecycleHandle{Generation: v.Generation, ClaimID: v.ClaimID, Token: p.token()}
	}
	return daemonproto.DispatchLifecycleOpenResult{Version: 1, Binding: v.Binding, Handle: p.current.handle, ProviderNamespace: "namespace"}, nil
}
func (p *provider) read(v daemonproto.DispatchLifecycleReadParams) (any, error) {
	if err := p.fence(v.Binding, v.Handle, v.ExpectedProviderNamespace); err != nil {
		return nil, err
	}
	receipts := []daemonproto.DispatchLifecycleReceipt{}
	for _, r := range p.current.receipts {
		receipts = append(receipts, r)
	}
	sort.Slice(receipts, func(i, j int) bool { return receipts[i].Kind < receipts[j].Kind })
	return daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: v.Binding, Handle: v.Handle, ProviderNamespace: "namespace", Phase: p.current.phase, Receipts: receipts}, nil
}
func (p *provider) apply(v daemonproto.DispatchLifecycleApplyParams) (any, error) {
	if err := p.fence(v.Binding, v.Handle, v.ExpectedProviderNamespace); err != nil {
		return nil, err
	}
	o := p.current
	r, exists := o.receipts[v.Command.Kind]
	if exists {
		if r.EffectID != v.EffectID || r.CommandDigest != v.CommandDigest {
			return nil, refused(daemonproto.ErrorKindLifecycleConflict)
		}
	} else {
		for _, prior := range o.receipts {
			if prior.EffectID == v.EffectID {
				return nil, refused(daemonproto.ErrorKindLifecycleConflict)
			}
		}
		if o.phase == "accepted" || o.phase == "rejected" {
			return nil, refused(daemonproto.ErrorKindLifecycleConflict)
		}
		r = daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: v.Binding, EffectID: v.EffectID, Kind: v.Command.Kind, CommandDigest: v.CommandDigest, AppliedGeneration: v.Handle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC()}
		switch v.Command.Kind {
		case "seal_rejected":
			o.phase = "rejecting"
		case "restore":
			if o.phase != "rejecting" || o.receipts["reopen"].Kind == "" {
				return nil, refused(daemonproto.ErrorKindLifecycleConflict)
			}
		case "abandon":
			if o.phase != "rejecting" || o.receipts["reopen"].Kind != "" && o.receipts["restore"].Kind == "" {
				return nil, refused(daemonproto.ErrorKindLifecycleConflict)
			}
			o.phase = "rejected"
			r.SessionClosure = &daemonproto.DispatchSessionClosure{SessionID: v.Binding.SessionID, PreparationID: v.Binding.PreparationID, RunID: v.Binding.RunID, PreviousStatus: "active", Status: "abandoned"}
			slot := p.reservations[v.Binding.PreparationID]
			slot.grant.State = "abandoned"
			effect := v.EffectID
			slot.grant.AbandonEffectID = &effect
		case "reopen":
			if o.phase != "open" {
				return nil, refused(daemonproto.ErrorKindLifecycleConflict)
			}
		}
		o.receipts[v.Command.Kind] = r
	}
	return daemonproto.DispatchLifecycleApplyResult{Version: 1, Binding: v.Binding, Handle: v.Handle, ProviderNamespace: "namespace", Receipt: r}, nil
}
func (p *provider) invoke(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == daemonproto.MethodArtifactHookContract {
		version := 1
		if os.Getenv("CONFORMANCE_FAULT") == "artifact-version" {
			version = 2
		}
		return json.Marshal(daemonproto.ArtifactHookContract{Version: version, Supported: true, Handlers: []string{"opaque"}, Extensions: append([]string{daemonproto.ArtifactFindingsExtension}, daemonproto.ArtifactDistinctActorExtensions()...)})
	}
	request, err := daemonproto.DecodeDispatchLifecycleRequest(method, raw)
	if err != nil {
		return nil, err
	}
	var result any
	fault := os.Getenv("CONFORMANCE_FAULT")
	switch v := request.(type) {
	case daemonproto.DispatchLifecycleContractParams:
		contract := daemonproto.DispatchLifecycleContractResult{Version: 2, Contract: daemonproto.DispatchLifecycleContract, ProviderNamespace: "namespace", Acceptance: "atomic-enqueue-v1", SessionOwnership: "exclusive-reservation-v1", Retention: "authority-lifetime", Methods: daemonproto.DispatchLifecycleMethods()}
		modes := []string{daemonproto.DispatchModePoll}
		switch fault {
		case "lifecycle-v1":
			contract.Version = 1
			modes = nil
		case "lifecycle-mode-absent":
			modes = nil
		case "lifecycle-mode-unknown":
			modes = []string{"batch"}
		}
		result = struct {
			daemonproto.DispatchLifecycleContractResult
			Modes []string `json:"guarded_dispatch_modes,omitempty"`
		}{contract, modes}
	case daemonproto.WorkSessionReserveParams:
		if strings.HasPrefix(fault, "lifecycle-") {
			return nil, errors.New("reserve reached after malformed lifecycle negotiation")
		}
		result, err = p.reserve(v)
	case daemonproto.WorkSessionReleaseParams:
		result, err = p.release(v)
	case daemonproto.DispatchLifecycleOpenParams:
		result, err = p.open(v)
	case daemonproto.DispatchLifecycleReadParams:
		result, err = p.read(v)
	case daemonproto.DispatchLifecycleApplyParams:
		result, err = p.apply(v)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
func (p *provider) accept(_ context.Context, v conformancetest.Acceptance) (daemonproto.DispatchLifecycleReceipt, error) {
	var zero daemonproto.DispatchLifecycleReceipt
	if err := p.fence(v.Binding, v.Handle, v.ExpectedProviderNamespace); err != nil {
		return zero, err
	}
	slot := p.reservations[v.Binding.PreparationID]
	if slot.grant.OwnershipToken != v.OwnershipToken {
		return zero, refused(daemonproto.ErrorKindSessionOwnership)
	}
	r, exists := p.current.receipts["acceptance"]
	if exists {
		if r.EffectID != v.EffectID || r.RequestDigest != v.RequestDigest {
			return zero, refused(daemonproto.ErrorKindLifecycleConflict)
		}
		if os.Getenv("CONFORMANCE_FAULT") == "duplicate" {
			p.accepted++
		}
	} else {
		for _, prior := range p.current.receipts {
			if prior.EffectID == v.EffectID {
				return zero, refused(daemonproto.ErrorKindLifecycleConflict)
			}
		}
		if p.current.phase != "open" {
			return zero, refused(daemonproto.ErrorKindLifecycleConflict)
		}
		var request struct {
			Run executor.RunAdmission `json:"run_admission"`
		}
		if err := json.Unmarshal(v.Request, &request); err != nil {
			return zero, err
		}
		digest, err := daemonproto.DispatchAcceptanceDigest(v.Binding, v.RequestDigest)
		if err != nil {
			return zero, err
		}
		r = daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: v.Binding, EffectID: v.EffectID, Kind: "acceptance", CommandDigest: digest, AppliedGeneration: v.Handle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC(), RequestDigest: v.RequestDigest, RunAdmission: &request.Run}
		p.current.receipts["acceptance"] = r
		p.current.phase = "accepted"
		slot.grant.State = "transferred"
		p.accepted++
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return zero, err
	}
	err = json.Unmarshal(raw, &zero)
	return zero, err
}
func buildRequest(_ context.Context, b daemonproto.DispatchLifecycleBinding) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"task_id": b.TaskID, "admission_key": b.ProviderAdmissionKey, "run_admission": executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)}, "task_spec": []byte(`{}`), "required_engine": "fixture", "labels": map[string]string{"project_root": b.RepoRoot}, "contract": map[string]string{"execution_timeout": "30m"}})
}
func newProvider() *provider {
	return &provider{reservations: map[string]*reservation{}, history: map[daemonproto.DispatchLifecycleBinding]bool{}}
}
func TestConformance(t *testing.T) {
	conformancetest.RunScheduler(t, newSchedulerFixture)
	conformancetest.Run(t, func(t *testing.T, s conformancetest.Scenario) conformancetest.Fixture {
		p := newProvider()
		escalation := ""
		if s == conformancetest.ScenarioRedispatch {
			escalation = "escalation"
		}
		return conformancetest.Fixture{Actor: "actor", TaskID: "subject", EscalationID: escalation, RepoRoot: t.TempDir(), Invoke: p.invoke, BuildAcceptanceRequest: buildRequest, Accept: p.accept, AcceptedCount: func(context.Context) (int, error) { return p.accepted, nil }}
	})
	p := newProvider()
	conformancetest.RunArtifactHooks(t, p.invoke)
	t.Run("artifact-protected-prepare", func(t *testing.T) {
		r := executor.ArtifactRequest{
			Version: 1, Phase: "prepare", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"},
			Binding: executor.ArtifactBinding{Actor: "candidate", TaskRef: "subject", RunID: "attempt", Attempt: 1, Generation: "1", Stage: "compose", Visit: 1, WorkflowDigest: "sha"},
		}
		executor.SealArtifactRequest(&r)
		hooks := protectedArtifact{owner: "incumbent", publishOnly: os.Getenv("CONFORMANCE_FAULT") == "artifact-publish-only"}
		conformancetest.RunArtifactPrepareConflict(t, hooks, r, hooks.owner, "release")
		r.Binding.Actor, r.Binding.RunID = hooks.owner, "owner-run"
		executor.SealArtifactRequest(&r)
		conformancetest.RunArtifactPrepareAllowed(t, hooks, r, "protected", "original")
	})
}

func TestResolvePoolOptionsWire(t *testing.T) {
	conformancetest.RunResolvePoolOptionsWire(t)
}

// The faulty implementation advertises the same capabilities and would
// reject a stale writer at publication, after the cost of running it.
type protectedArtifact struct {
	owner       string
	publishOnly bool
}

func (protectedArtifact) Contract(context.Context) error { return nil }

func (h protectedArtifact) Invoke(_ context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if os.Getenv("CONFORMANCE_FAULT") == "artifact-refuse-all" || r.Binding.Actor != h.owner && (r.Phase == "publish" || !h.publishOnly) {
		return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_REVISION_CONFLICT", errors.New("wait for "+h.owner+" to release the artifact"))
	}
	return executor.ArtifactAck{Version: r.Version, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest, StoredRef: "protected", Revision: "original"}, nil
}
