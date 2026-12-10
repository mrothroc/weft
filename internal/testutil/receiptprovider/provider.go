// Package receiptprovider supplies one stateful receipt-capable provider double
// for dispatch and protocol tests. It is test infrastructure, never a fallback.
package receiptprovider

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

// Hooks observe actual first effects. After can lose a reply after its evidence
// is recorded. Configure hooks before calls; they run under the provider lock.
type Hooks struct {
	Reserve func(context.Context, daemonproto.DispatchSessionBegin) (string, error)
	Release func(context.Context, string) error
	Apply   func(context.Context, daemonproto.DispatchLifecycleApplyParams) error
	Submit  func(context.Context, hostproto.EnqueueParams) error
	After   func(context.Context, string) error
}
type reservation struct {
	params daemonproto.WorkSessionReserveParams
	result daemonproto.WorkSessionReserveResult
	closed bool
}
type occurrence struct {
	binding  daemonproto.DispatchLifecycleBinding
	handle   daemonproto.DispatchLifecycleHandle
	phase    string
	receipts map[string]daemonproto.DispatchLifecycleReceipt
}

// Provider retains its ledger across fresh client wrappers. Namespace changes
// represent a different provider ledger and are never silently reconciled.
type Provider struct {
	runtime      *RuntimeLedger
	settlement   *settlementLedger
	path         string
	storageErr   error
	mu           sync.Mutex
	Namespace    string
	Hooks        Hooks
	reservations map[string]*reservation
	occurrences  map[string]*occurrence
	history      map[string]*occurrence
}

func New(hooks Hooks) *Provider {
	return &Provider{Namespace: uuid.NewString(), Hooks: hooks, reservations: map[string]*reservation{}, occurrences: map[string]*occurrence{}, history: map[string]*occurrence{}}
}
func refusal(kind string) error {
	return daemonproto.ErrorWithKind("CONFLICT", "fixture lifecycle refused", kind)
}
func decode[P any](p P, decoder func(json.RawMessage) (P, error)) (out P, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	return decoder(raw)
}

// copied gives direct callers the same independent values as a wire roundtrip.
func copied[P any](value P, err error) (out P, resultErr error) {
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}
func (p *Provider) after(ctx context.Context, method string) error {
	if p.settlement != nil || p.runtime != nil {
		if err := p.persist(); err != nil {
			return err
		}
	}
	if p.Hooks.After != nil {
		return p.Hooks.After(ctx, method)
	}
	return nil
}
func (p *Provider) namespace(ctx context.Context, expected string) error {
	if p.storageErr != nil {
		return p.storageErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if expected != p.Namespace {
		return refusal(daemonproto.ErrorKindLifecycleNamespace)
	}
	return nil
}
func key(b daemonproto.DispatchLifecycleBinding) string {
	raw, _ := json.Marshal([]string{b.AuthorityID, b.Scope, b.AdmissionKey})
	return string(raw)
}
func candidateKey(b daemonproto.DispatchLifecycleBinding) string {
	raw, _ := json.Marshal([]string{b.AuthorityID, b.Scope, b.AdmissionKey, b.RunID})
	return string(raw)
}
func (p *Provider) beginRoot(id string) string { return p.reservations[id].params.Begin.RepoRoot }
func (p *Provider) Contract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return daemonproto.DispatchLifecycleContractResult{
		Version: daemonproto.DispatchLifecycleContractResultVersion, Contract: daemonproto.DispatchLifecycleContract,
		ProviderNamespace: p.Namespace, Acceptance: "atomic-enqueue-v1", SessionOwnership: "exclusive-reservation-v1",
		Retention: "authority-lifetime", Methods: daemonproto.DispatchLifecycleMethods(),
		GuardedDispatchModes: []string{daemonproto.DispatchModePoll, daemonproto.DispatchModePush},
	}, ctx.Err()
}
func (p *Provider) Reserve(ctx context.Context, v daemonproto.WorkSessionReserveParams) (out daemonproto.WorkSessionReserveResult, err error) {
	if v, err = decode(v, daemonproto.DecodeWorkSessionReserveParams); err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err = p.namespace(ctx, v.ExpectedProviderNamespace); err != nil {
		return
	}
	if r := p.reservations[v.PreparationID]; r != nil {
		if !reflect.DeepEqual(v, r.params) {
			return out, refusal(daemonproto.ErrorKindSessionOwnership)
		}
		return copied(r.result, nil)
	}
	for _, r := range p.reservations {
		if r.params.Begin.TaskID == v.Begin.TaskID && r.params.Begin.RepoRoot == v.Begin.RepoRoot && r.result.State != "released" && r.result.State != "abandoned" && !r.closed {
			return out, refusal(daemonproto.ErrorKindSessionReserved)
		}
	}
	if err = p.checkSettlementReserve(v); err != nil {
		return out, err
	}
	id := uuid.NewString()
	if p.Hooks.Reserve != nil {
		id, err = p.Hooks.Reserve(ctx, v.Begin)
		if err != nil {
			return
		}
	}
	out = daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: v.PreparationID, ProviderNamespace: p.Namespace, SessionID: id, OwnershipToken: uuid.NewString(), State: "reserved"}
	p.reservations[v.PreparationID] = &reservation{params: v, result: out}
	p.claimSettlement(v, out)
	return copied(out, p.after(ctx, daemonproto.MethodWorkSessionReserve))
}
func (p *Provider) Release(ctx context.Context, v daemonproto.WorkSessionReleaseParams) (out daemonproto.WorkSessionReleaseResult, err error) {
	if v, err = decode(v, daemonproto.DecodeWorkSessionReleaseParams); err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err = p.namespace(ctx, v.ExpectedProviderNamespace); err != nil {
		return
	}
	r := p.reservations[v.PreparationID]
	if r == nil || r.result.SessionID != v.SessionID || r.result.OwnershipToken != v.OwnershipToken || r.result.State != "reserved" && r.result.State != "released" {
		return out, refusal(daemonproto.ErrorKindSessionOwnership)
	}
	if r.result.State != "released" {
		if p.Hooks.Release != nil {
			if err = p.Hooks.Release(ctx, v.SessionID); err != nil {
				return
			}
		}
		r.result.State = "released"
		p.releaseSettlementClaim(r)
	}
	out = daemonproto.WorkSessionReleaseResult{Version: 1, PreparationID: v.PreparationID, SessionID: v.SessionID, ProviderNamespace: p.Namespace, State: "released"}
	return copied(out, p.after(ctx, daemonproto.MethodWorkSessionRelease))
}
func (p *Provider) Open(ctx context.Context, v daemonproto.DispatchLifecycleOpenParams) (out daemonproto.DispatchLifecycleOpenResult, err error) {
	if v, err = decode(v, daemonproto.DecodeDispatchLifecycleOpenParams); err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err = p.namespace(ctx, v.ExpectedProviderNamespace); err != nil {
		return
	}
	r := p.reservations[v.Binding.PreparationID]
	if r == nil || r.result.SessionID != v.Binding.SessionID || r.result.OwnershipToken != v.OwnershipToken || r.params.Begin.TaskID != v.Binding.TaskID || r.params.Begin.RepoRoot != v.Binding.RepoRoot || r.result.State == "released" {
		return out, refusal(daemonproto.ErrorKindSessionOwnership)
	}
	if err = p.checkSettlementBinding(r, v.Binding); err != nil {
		return out, err
	}
	current := p.occurrences[key(v.Binding)]
	if current != nil && current.binding != v.Binding {
		old, _ := strconv.ParseInt(current.handle.Generation, 10, 64)
		next, _ := strconv.ParseInt(v.Generation, 10, 64)
		if next <= old || p.history[candidateKey(v.Binding)] != nil {
			return out, refusal(daemonproto.ErrorKindLifecycleFenced)
		}
		if current.phase != "rejected" || current.binding.RunID == v.Binding.RunID || current.binding.TaskID != v.Binding.TaskID || current.binding.EscalationID != v.Binding.EscalationID || current.binding.RepoRoot != v.Binding.RepoRoot || r.result.State != "reserved" {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
		p.history[candidateKey(current.binding)] = current
		current = nil
	}
	if current != nil {
		if current.binding != v.Binding {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
		old, _ := strconv.ParseInt(current.handle.Generation, 10, 64)
		next, _ := strconv.ParseInt(v.Generation, 10, 64)
		if next < old || next == old && current.handle.ClaimID != v.ClaimID {
			return out, refusal(daemonproto.ErrorKindLifecycleFenced)
		}
		if next > old {
			current.handle = daemonproto.DispatchLifecycleHandle{Generation: v.Generation, ClaimID: v.ClaimID, Token: uuid.NewString()}
		}
	} else {
		if r.result.State != "reserved" {
			return out, refusal(daemonproto.ErrorKindSessionOwnership)
		}
		current = &occurrence{binding: v.Binding, handle: daemonproto.DispatchLifecycleHandle{Generation: v.Generation, ClaimID: v.ClaimID, Token: uuid.NewString()}, phase: "open", receipts: map[string]daemonproto.DispatchLifecycleReceipt{}}
		p.occurrences[key(v.Binding)] = current
		r.result.State = "bound"
		run := v.Binding.RunID
		r.result.RunID = &run
	}
	out = daemonproto.DispatchLifecycleOpenResult{Version: 1, Binding: v.Binding, Handle: current.handle, ProviderNamespace: p.Namespace}
	return copied(out, p.after(ctx, daemonproto.MethodDispatchLifecycleOpen))
}
func (p *Provider) current(ctx context.Context, b daemonproto.DispatchLifecycleBinding, h daemonproto.DispatchLifecycleHandle, ns string) (*occurrence, error) {
	if err := p.namespace(ctx, ns); err != nil {
		return nil, err
	}
	o := p.occurrences[key(b)]
	if o == nil || o.binding != b || o.handle != h {
		return nil, refusal(daemonproto.ErrorKindLifecycleFenced)
	}
	return o, nil
}
func (p *Provider) Read(ctx context.Context, v daemonproto.DispatchLifecycleReadParams) (out daemonproto.DispatchLifecycleReadResult, err error) {
	if v, err = decode(v, daemonproto.DecodeDispatchLifecycleReadParams); err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	o, err := p.current(ctx, v.Binding, v.Handle, v.ExpectedProviderNamespace)
	if err != nil {
		return out, err
	}
	receipts := []daemonproto.DispatchLifecycleReceipt{}
	for _, r := range o.receipts {
		receipts = append(receipts, r)
	}
	sort.Slice(receipts, func(i, j int) bool { return receipts[i].Kind < receipts[j].Kind })
	out = daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: o.binding, Handle: o.handle, ProviderNamespace: p.Namespace, Phase: o.phase, Receipts: receipts}
	return copied(out, p.after(ctx, daemonproto.MethodDispatchLifecycleRead))
}
func (p *Provider) Apply(ctx context.Context, v daemonproto.DispatchLifecycleApplyParams) (out daemonproto.DispatchLifecycleApplyResult, err error) {
	if v, err = decode(v, daemonproto.DecodeDispatchLifecycleApplyParams); err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	o, err := p.current(ctx, v.Binding, v.Handle, v.ExpectedProviderNamespace)
	if err != nil {
		return out, err
	}
	if err = p.checkSettlementEffectID(v.Binding, v.EffectID); err != nil {
		return out, err
	}
	r, exists := o.receipts[v.Command.Kind]
	if exists {
		if r.EffectID != v.EffectID || r.CommandDigest != v.CommandDigest {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
	} else {
		if o.phase == "accepted" || o.phase == "rejected" || v.Command.Kind == "reopen" && o.phase != "open" || v.Command.Kind == "restore" && (o.phase != "rejecting" || o.receipts["reopen"].Kind == "") || v.Command.Kind == "abandon" && (o.phase != "rejecting" || o.receipts["reopen"].Kind != "" && o.receipts["restore"].Kind == "") {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
		for _, prior := range o.receipts {
			if prior.EffectID == v.EffectID {
				return out, refusal(daemonproto.ErrorKindLifecycleConflict)
			}
		}
		if p.Hooks.Apply != nil {
			if err = p.Hooks.Apply(ctx, v); err != nil {
				return out, err
			}
		}
		r = daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: v.Binding, EffectID: v.EffectID, Kind: v.Command.Kind, CommandDigest: v.CommandDigest, AppliedGeneration: v.Handle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC(), RequestDigest: ""}
		if v.Command.Kind == "seal_rejected" {
			o.phase = "rejecting"
		}
		if v.Command.Kind == "abandon" {
			o.phase = "rejected"
			r.SessionClosure = &daemonproto.DispatchSessionClosure{SessionID: v.Binding.SessionID, PreparationID: v.Binding.PreparationID, RunID: v.Binding.RunID, PreviousStatus: "active", Status: "abandoned"}
			grant := p.reservations[v.Binding.PreparationID]
			grant.result.State = "abandoned"
			effect := v.EffectID
			grant.result.AbandonEffectID = &effect
			p.releaseSettlementClaim(grant)
		}
		o.receipts[v.Command.Kind] = r
		if p.runtime != nil {
			switch v.Command.Kind {
			case "reopen":
				p.runtime.Status = "ready"
			case "restore":
				p.runtime.Status = "awaiting_choice"
			}
		}
	}
	out = daemonproto.DispatchLifecycleApplyResult{Version: 1, Binding: v.Binding, Handle: v.Handle, ProviderNamespace: p.Namespace, Receipt: r}
	return copied(out, p.after(ctx, daemonproto.MethodDispatchLifecycleApply))
}
func (p *Provider) SubmitGuarded(ctx context.Context, v hostproto.EnqueueParams) (out hostproto.EnqueueResult, err error) {
	if v, err = decode(v, hostproto.DecodeGuardedEnqueueParams); err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	o, err := p.current(ctx, *v.LifecycleBinding, *v.LifecycleHandle, v.ExpectedDedupNamespaceID)
	if err != nil {
		return out, err
	}
	grant := p.reservations[v.LifecycleBinding.PreparationID]
	if err = p.checkSettlementBinding(grant, *v.LifecycleBinding); err != nil {
		return out, err
	}
	if grant.result.OwnershipToken != v.SessionOwnershipToken {
		return out, refusal(daemonproto.ErrorKindSessionOwnership)
	}
	if err = p.checkSettlementEffectID(*v.LifecycleBinding, v.AcceptanceEffectID); err != nil {
		return out, err
	}
	receipt, exists := o.receipts["acceptance"]
	if exists {
		if receipt.EffectID != v.AcceptanceEffectID || receipt.RequestDigest != v.RequestDigest {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
	} else {
		if o.phase != "open" || grant.result.State != "bound" {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
		for _, prior := range o.receipts {
			if prior.EffectID == v.AcceptanceEffectID {
				return out, refusal(daemonproto.ErrorKindLifecycleConflict)
			}
		}
		if p.Hooks.Submit != nil {
			if err = p.Hooks.Submit(ctx, v); err != nil {
				return out, err
			}
		}
		var request struct {
			Run executor.RunAdmission `json:"run_admission"`
		}
		if err = json.Unmarshal(v.Request, &request); err != nil {
			return out, err
		}
		digest, e := daemonproto.DispatchAcceptanceDigest(o.binding, v.RequestDigest)
		if e != nil {
			return out, e
		}
		receipt = daemonproto.DispatchLifecycleReceipt{Version: 1, Binding: o.binding, EffectID: v.AcceptanceEffectID, Kind: "acceptance", CommandDigest: digest, AppliedGeneration: o.handle.Generation, Result: "applied", AcknowledgedAt: time.Now().UTC(), RequestDigest: v.RequestDigest, RunAdmission: &request.Run}
		o.receipts["acceptance"] = receipt
		if p.runtime != nil {
			p.runtime.Queue = append(p.runtime.Queue, RuntimeOccurrence{ID: uuid.NewString(), Request: append(json.RawMessage(nil), v.Request...), State: "pending", Acceptance: receipt})
			p.runtime.Status = "queued"
		}
		o.phase = "accepted"
		grant.result.State = "transferred"
	}
	out = hostproto.EnqueueResult{RunContractVersion: 1, AdmissionKey: o.binding.ProviderAdmissionKey, RunAdmission: *receipt.RunAdmission, Status: "accepted", DedupNamespaceID: p.Namespace, LifecycleReceipt: &receipt}
	return copied(out, p.after(ctx, hostproto.MethodEnqueue))
}

// TerminalizeTransferred models the ordinary provider task terminalization that
// ends an accepted session while preserving its transferred reservation/receipt.
func (p *Provider) TerminalizeTransferred(task string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.reservations {
		if r.params.Begin.TaskID == task && r.result.State == "transferred" {
			r.closed = true
		}
	}
}
