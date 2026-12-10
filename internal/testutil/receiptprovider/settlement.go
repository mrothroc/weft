package receiptprovider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// errSettlementNotServed is the one refusal for every provider surface that
// requires the optional native settlement store. New builds a lifecycle-only
// provider; only OpenSettlement, or restoring a snapshot document, serves
// settlement.
var errSettlementNotServed = errors.New("settlement not served")

type settlementLedger struct {
	Pending         map[string]daemonproto.DispatchPendingEscalation
	Claims          map[string]string
	Receipts        map[string]daemonproto.DispatchSettlementReceipt
	ResolutionCount int
}
type settlementBackend struct{ p *Provider }

// OpenSettlement is a test-only native document store. Snapshot replacement
// co-commits resolution and evidence without an escalation SQLite collaborator.
func OpenSettlement(path string, pending ...daemonproto.DispatchPendingEscalation) (*Provider, error) {
	p := New(Hooks{})
	p.path = path
	if raw, err := os.ReadFile(path); err == nil {
		if err = p.restore(raw); err != nil {
			return nil, err
		}
		return p, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	p.settlement = &settlementLedger{Pending: map[string]daemonproto.DispatchPendingEscalation{}, Claims: map[string]string{}, Receipts: map[string]daemonproto.DispatchSettlementReceipt{}}
	for _, e := range pending {
		p.settlement.Pending[e.ID] = e
	}
	return p, p.persist()
}
func (p *Provider) SettlementBackend() daemonproto.DispatchSettlementBackend {
	return &settlementBackend{p}
}
func (p *Provider) ResolutionCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.settlement.ResolutionCount
}
func (p *Provider) RotateSnapshot() error { p.mu.Lock(); defer p.mu.Unlock(); return p.persist() }

func (p *Provider) checkSettlementReserve(v daemonproto.WorkSessionReserveParams) error {
	if p.settlement == nil || v.Begin.ExecutionSource != "redispatch" {
		return nil
	}
	if err := daemonproto.ValidateDispatchSettlementReservation(v); err != nil {
		return err
	}
	id := v.Begin.Metadata["escalation_id"]
	e, ok := p.settlement.Pending[id]
	if p.settlement.Claims[id] != "" {
		return refusal(daemonproto.ErrorKindSessionReserved)
	}
	if !ok || e.TaskID != v.Begin.TaskID || e.Revision != v.Begin.Metadata["escalation_revision"] || v.Begin.Metadata["settlement_contract"] != daemonproto.DispatchSettlementContract {
		return refusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return nil
}

func (p *Provider) checkSettlementBinding(r *reservation, b daemonproto.DispatchLifecycleBinding) error {
	if p.settlement == nil || r == nil || r.params.Begin.ExecutionSource != "redispatch" {
		return nil
	}
	if r.params.Begin.Metadata["escalation_id"] != b.EscalationID || p.settlement.Claims[b.EscalationID] != b.PreparationID {
		return refusal(daemonproto.ErrorKindSessionOwnership)
	}
	return nil
}

// AddPending and AnswerPending model authorized public fixture actions. They
// use the same native writer/claim exclusion as daemon reservation settlement.
func (p *Provider) AddPending(e daemonproto.DispatchPendingEscalation) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.settlement == nil {
		return errSettlementNotServed
	}
	if _, ok := p.settlement.Pending[e.ID]; ok {
		return refusal(daemonproto.ErrorKindLifecycleConflict)
	}
	p.settlement.Pending[e.ID] = e
	return p.persist()
}
func (p *Provider) AnswerPending(ctx context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.settlement == nil {
		return errSettlementNotServed
	}
	if p.settlement.Claims[id] != "" {
		return refusal(daemonproto.ErrorKindSessionReserved)
	}
	if _, ok := p.settlement.Pending[id]; !ok {
		return refusal(daemonproto.ErrorKindLifecycleConflict)
	}
	delete(p.settlement.Pending, id)
	return p.persist()
}
func (p *Provider) claimSettlement(v daemonproto.WorkSessionReserveParams, g daemonproto.WorkSessionReserveResult) {
	if p.settlement != nil && v.Begin.ExecutionSource == "redispatch" {
		p.settlement.Claims[v.Begin.Metadata["escalation_id"]] = g.PreparationID
	}
}
func (p *Provider) releaseSettlementClaim(r *reservation) {
	if p.settlement != nil {
		id := r.params.Begin.Metadata["escalation_id"]
		if p.settlement.Claims[id] == r.result.PreparationID {
			delete(p.settlement.Claims, id)
		}
	}
}
func (b *settlementBackend) Contract(ctx context.Context) (daemonproto.DispatchSettlementContractResult, error) {
	p := b.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.storageErr != nil {
		return daemonproto.DispatchSettlementContractResult{}, p.storageErr
	}
	if p.settlement == nil {
		return daemonproto.DispatchSettlementContractResult{}, errSettlementNotServed
	}
	return daemonproto.DispatchSettlementContractResult{Version: 1, Contract: daemonproto.DispatchSettlementContract, ProviderNamespace: p.Namespace, LifecycleContract: daemonproto.DispatchLifecycleContract, Atomicity: "resolution-and-receipt-v1", Claim: "exclusive-escalation-consumption-v1", Retention: "authority-lifetime", Methods: daemonproto.DispatchSettlementMethods()}, ctx.Err()
}
func (b *settlementBackend) ListPending(ctx context.Context, v daemonproto.DispatchSettlementPendingParams) (out daemonproto.DispatchSettlementPendingResult, err error) {
	if v, err = decode(v, daemonproto.DecodeDispatchSettlementPendingParams); err != nil {
		return
	}
	p := b.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if err = p.namespace(ctx, v.ExpectedProviderNamespace); err != nil {
		return
	}
	if p.settlement == nil {
		return out, errSettlementNotServed
	}
	out = daemonproto.DispatchSettlementPendingResult{Version: 1, ProviderNamespace: p.Namespace, RepoRoot: v.RepoRoot, TaskID: v.TaskID, Escalations: []daemonproto.DispatchPendingEscalation{}}
	for _, e := range p.settlement.Pending {
		if v.TaskID == "" || e.TaskID == v.TaskID {
			out.Escalations = append(out.Escalations, e)
		}
	}
	sort.Slice(out.Escalations, func(i, j int) bool { return out.Escalations[i].ID < out.Escalations[j].ID })
	return copied(out, nil)
}
func (b *settlementBackend) Read(ctx context.Context, v daemonproto.DispatchLifecycleReadParams) (out daemonproto.DispatchSettlementReadResult, err error) {
	if v, err = decode(v, daemonproto.DecodeDispatchLifecycleReadParams); err != nil {
		return
	}
	p := b.p
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.settlement == nil {
		return out, errSettlementNotServed
	}
	o, err := p.current(ctx, v.Binding, v.Handle, v.ExpectedProviderNamespace)
	if err != nil {
		return out, err
	}
	out = daemonproto.DispatchSettlementReadResult{Version: 1, Lifecycle: daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: o.binding, Handle: o.handle, ProviderNamespace: p.Namespace, Phase: o.phase, Receipts: []daemonproto.DispatchLifecycleReceipt{}}, Receipts: []daemonproto.DispatchSettlementReceipt{}}
	for _, r := range o.receipts {
		out.Lifecycle.Receipts = append(out.Lifecycle.Receipts, r)
	}
	sort.Slice(out.Lifecycle.Receipts, func(i, j int) bool { return out.Lifecycle.Receipts[i].Kind < out.Lifecycle.Receipts[j].Kind })
	if receipt, ok := p.settlement.Receipts[candidateKey(v.Binding)]; ok {
		out.Receipts = append(out.Receipts, receipt)
	}
	return copied(out, p.after(ctx, daemonproto.MethodDispatchSettlementRead))
}
func (b *settlementBackend) Apply(ctx context.Context, v daemonproto.DispatchSettlementApplyParams) (out daemonproto.DispatchSettlementApplyResult, err error) {
	if v, err = decode(v, daemonproto.DecodeDispatchSettlementApplyParams); err != nil {
		return
	}
	p := b.p
	p.mu.Lock()
	defer p.mu.Unlock()
	o, err := p.current(ctx, v.Binding, v.Handle, v.ExpectedProviderNamespace)
	if err != nil {
		return out, err
	}
	if p.settlement == nil {
		return out, refusal(daemonproto.ErrorKindLifecycleConflict)
	}
	if err = p.checkSettlementEffectID(v.Binding, v.EffectID); err != nil {
		return out, err
	}
	key := candidateKey(v.Binding)
	r, exists := p.settlement.Receipts[key]
	if exists {
		if r.EffectID != v.EffectID || r.CommandDigest != v.CommandDigest {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
	} else {
		a := o.receipts["acceptance"]
		e, ok := p.settlement.Pending[v.Binding.EscalationID]
		if o.phase != "accepted" || a.EffectID != v.Command.AcceptanceEffectID || a.CommandDigest != v.Command.AcceptanceCommandDigest || !ok || e.Revision != v.Command.EscalationRevision || e.TaskID != v.Binding.TaskID || p.settlement.Claims[e.ID] != v.Binding.PreparationID {
			return out, refusal(daemonproto.ErrorKindLifecycleConflict)
		}
		for _, prior := range o.receipts {
			if prior.EffectID == v.EffectID {
				return out, refusal(daemonproto.ErrorKindLifecycleConflict)
			}
		}
		now := time.Now().UTC()
		r = daemonproto.DispatchSettlementReceipt{Version: 1, Binding: v.Binding, EffectID: v.EffectID, Kind: "resolve", CommandDigest: v.CommandDigest, AppliedGeneration: v.Handle.Generation, Result: "applied", AcknowledgedAt: now, Command: v.Command, Resolution: daemonproto.DispatchSettlementResolution{EscalationID: e.ID, TaskID: e.TaskID, PreviousRevision: e.Revision, Revision: uuid.NewString(), Answer: v.Command.Answer, ResolvedBy: v.Command.Actor, ResolvedAt: now}}
		// Mutate a replacement document snapshot. A failed commit restores the
		// entire old memory state and fences serving until restart; no separately
		// committed escalation write exists, even if rename succeeded.
		before, err := p.snapshot()
		if err != nil {
			return out, err
		}
		delete(p.settlement.Pending, e.ID)
		p.settlement.Receipts[key] = r
		p.settlement.ResolutionCount++
		if err = p.persist(); err != nil {
			_ = p.restore(before)
			return out, err
		}
	}
	out = daemonproto.DispatchSettlementApplyResult{Version: 1, Binding: v.Binding, Handle: v.Handle, ProviderNamespace: p.Namespace, Receipt: r}
	return copied(out, p.after(ctx, daemonproto.MethodDispatchSettlementApply))
}

func (p *Provider) invokeSettlement(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if _, err := daemonproto.DecodeDispatchSettlementRequest(method, raw); err != nil {
		return nil, err
	}
	b := p.SettlementBackend()
	switch method {
	case daemonproto.MethodDispatchSettlementContract:
		return call(ctx, raw, daemonproto.DecodeDispatchLifecycleContractParams, func(ctx context.Context, _ daemonproto.DispatchLifecycleContractParams) (daemonproto.DispatchSettlementContractResult, error) {
			return b.Contract(ctx)
		})
	case daemonproto.MethodDispatchSettlementRead:
		return call(ctx, raw, daemonproto.DecodeDispatchLifecycleReadParams, b.Read)
	case daemonproto.MethodDispatchSettlementApply:
		return call(ctx, raw, daemonproto.DecodeDispatchSettlementApplyParams, b.Apply)
	case daemonproto.MethodEscalationListPending:
		return call(ctx, raw, daemonproto.DecodeDispatchSettlementPendingParams, b.ListPending)
	default:
		return nil, errors.New("unknown settlement method")
	}
}

type savedReservation struct {
	Params daemonproto.WorkSessionReserveParams
	Result daemonproto.WorkSessionReserveResult
	Closed bool
}
type savedOccurrence struct {
	Binding  daemonproto.DispatchLifecycleBinding
	Handle   daemonproto.DispatchLifecycleHandle
	Phase    string
	Receipts map[string]daemonproto.DispatchLifecycleReceipt
}
type savedProvider struct {
	Runtime              *RuntimeLedger
	Namespace            string
	Reservations         map[string]savedReservation
	Occurrences, History map[string]savedOccurrence
	Settlement           *settlementLedger
}

func (p *Provider) snapshot() ([]byte, error) {
	s := savedProvider{Namespace: p.Namespace, Reservations: map[string]savedReservation{}, Occurrences: map[string]savedOccurrence{}, History: map[string]savedOccurrence{}, Settlement: p.settlement}
	for k, r := range p.reservations {
		s.Reservations[k] = savedReservation{r.params, r.result, r.closed}
	}
	for k, o := range p.occurrences {
		s.Occurrences[k] = savedOccurrence{o.binding, o.handle, o.phase, o.receipts}
	}
	for k, o := range p.history {
		s.History[k] = savedOccurrence{o.binding, o.handle, o.phase, o.receipts}
	}
	s.Runtime = p.runtime
	return json.Marshal(s)
}
func (p *Provider) restore(raw []byte) error {
	var s savedProvider
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	p.Namespace = s.Namespace
	p.runtime = s.Runtime
	p.settlement = s.Settlement
	p.reservations = map[string]*reservation{}
	p.occurrences = map[string]*occurrence{}
	p.history = map[string]*occurrence{}
	for k, r := range s.Reservations {
		p.reservations[k] = &reservation{r.Params, r.Result, r.Closed}
	}
	for k, o := range s.Occurrences {
		p.occurrences[k] = &occurrence{o.Binding, o.Handle, o.Phase, o.Receipts}
	}
	for k, o := range s.History {
		p.history[k] = &occurrence{o.Binding, o.Handle, o.Phase, o.Receipts}
	}
	return nil
}
func (p *Provider) persist() (err error) {
	if p.storageErr != nil {
		return p.storageErr
	}
	defer func() {
		if err != nil {
			p.storageErr = errors.Join(errors.New("native snapshot unavailable until restart"), err)
		}
	}()
	if p.path == "" {
		return nil
	}
	raw, err := p.snapshot()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p.path), "snapshot-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(name, p.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(p.path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// Effect identities are never transferable between candidates, even after
// ordinary execution data is terminal. Existing v1 fixtures remain unchanged.
func (p *Provider) checkSettlementEffectID(b daemonproto.DispatchLifecycleBinding, id string) error {
	if p.settlement == nil {
		return nil
	}
	for _, occurrences := range []map[string]*occurrence{p.occurrences, p.history} {
		for _, o := range occurrences {
			for _, r := range o.receipts {
				if r.EffectID == id && r.Binding != b {
					return refusal(daemonproto.ErrorKindLifecycleConflict)
				}
			}
		}
	}
	for _, r := range p.settlement.Receipts {
		if r.EffectID == id && r.Binding != b {
			return refusal(daemonproto.ErrorKindLifecycleConflict)
		}
	}
	return nil
}
