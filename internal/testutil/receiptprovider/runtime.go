package receiptprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	hostexec "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
)

// RuntimeLedger is optional native provider vocabulary for full-host fixtures.
// Queue retains every physical insertion, including terminal occurrences.
type RuntimeLedger struct {
	Root        string
	ProcessName string
	Nonce       string
	Status      string
	Queue       []RuntimeOccurrence
	Workers     map[string]worker.WorkerIdentity
	LastSeen    map[string]time.Time
	Entries     []daemonproto.WorkerWorkflowStateParams
	Delivery    bool
	Poll        uint64
	Barrier     string
	BarrierPoll uint64
	EmptyPoll   uint64
	EmptyWorker string
}

type RuntimeOccurrence struct {
	ID             string
	Request        json.RawMessage
	State          string
	Peer           string
	Lease          daemonproto.WorkerLeaseResult
	LockedBy       string
	ProcessRecords []runtimeProcessRecord
	Acceptance     daemonproto.DispatchLifecycleReceipt
}

// runtimeRequest is the provider's projection of the already validated opaque
// enqueue payload. Test infrastructure cannot import the dispatch use case:
// dispatch's own tests consume this provider.
type runtimeRequest struct {
	Run            executor.RunAdmission  `json:"run_admission"`
	TaskID         string                 `json:"task_id"`
	TaskSpec       []byte                 `json:"task_spec"`
	RequiredEngine string                 `json:"required_engine"`
	Workflow       *executor.WorkflowSpec `json:"workflow,omitempty"`
	Contract       struct {
		ExecutionTimeout string   `json:"execution_timeout"`
		RevisionBudget   int      `json:"revision_budget"`
		GateNames        []string `json:"gate_names"`
		WorkspaceMode    string   `json:"workspace_mode"`
		Model            string   `json:"model"`
	} `json:"contract"`
}

// EnableRuntime opts a native snapshot into the executable queue fixture.
func (p *Provider) EnableRuntime(root string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runtime == nil {
		p.runtime = &RuntimeLedger{Root: root, Workers: map[string]worker.WorkerIdentity{}, LastSeen: map[string]time.Time{}}
	}
	if p.runtime.Root != root {
		return errors.New("runtime root changed")
	}
	return p.persist()
}

// RuntimeSnapshot returns independent evidence, never live maps or bearer data.
func (p *Provider) RuntimeSnapshot() (RuntimeLedger, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runtime == nil {
		return RuntimeLedger{}, runtimeDisabled()
	}
	out, err := copied(*p.runtime, nil)
	for i := range out.Entries {
		out.Entries[i].LeaseToken = ""
	}
	for i := range out.Queue {
		out.Queue[i].Lease.LeaseToken = ""
		out.Queue[i].Lease.Run.Lease.Token = ""
		for j := range out.Queue[i].ProcessRecords {
			out.Queue[i].ProcessRecords[j].Params.Binding.Lease.Token = ""
			out.Queue[i].ProcessRecords[j].Params.Binding.Run.Lease.Token = ""
		}
	}
	return out, err
}

// CreateRuntimeTask models a catalog-authorized provider writer. It creates
// pending decisions through AddPending, sharing its native claim exclusion.
func (p *Provider) CreateRuntimeTask(nonce string) error {
	p.mu.Lock()
	if p.runtime == nil {
		p.mu.Unlock()
		return runtimeDisabled()
	}
	if p.runtime.Nonce != "" {
		p.mu.Unlock()
		return errors.New("task already created")
	}
	var config struct {
		Process string `json:"process"`
	}
	raw, err := os.ReadFile(filepath.Join(p.runtime.Root, ".weft/config.json"))
	if err == nil {
		err = json.Unmarshal(raw, &config)
	}
	if err != nil || config.Process == "" {
		p.mu.Unlock()
		return fmt.Errorf("fixture task workflow config unavailable: %v", err)
	}
	p.runtime.ProcessName = config.Process
	p.runtime.Nonce, p.runtime.Status = nonce, "awaiting_choice"
	p.mu.Unlock()
	for _, e := range []daemonproto.DispatchPendingEscalation{
		{ID: "decision", TaskID: "task", Revision: "r1", Question: nonce, ExecutorName: "receipt-engine", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{"workflow_state": "perform", "run_id": "prior-run"}},
		{ID: "control", TaskID: "unrelated", Revision: "r1", Question: "inventory control", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{}},
	} {
		if err := p.AddPending(e); err != nil {
			return err
		}
	}
	return nil
}

// RuntimeControl controls provider availability and arms a subsequent real poll.
func (p *Provider) RuntimeControl(delivery bool, barrier string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runtime == nil {
		return runtimeDisabled()
	}
	p.runtime.Delivery = delivery
	if barrier != "" {
		p.runtime.Barrier, p.runtime.BarrierPoll = barrier, p.runtime.Poll
		p.runtime.EmptyPoll, p.runtime.EmptyWorker = 0, ""
	}
	return p.persist()
}

func runtimeDisabled() error {
	return daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "runtime disabled", "runtime_disabled")
}

// InvokeRuntime serves provider policy and scheduling. peer identifies a real
// stdio bridge connection, so boot clients cannot impersonate registered workers.
func (p *Provider) InvokeRuntime(ctx context.Context, peer, method string, raw json.RawMessage) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runtime == nil {
		return nil, runtimeDisabled()
	}
	if p.storageErr != nil {
		return nil, p.storageErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := p.runtime
	marshal := func(v any) (json.RawMessage, error) {
		if err := p.persist(); err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}
	// Project the native fixture wire, as runtimeRequest does above. Importing
	// daemon here cycles through its scheduler producer and dispatch tests.
	switch method {
	case "task_get":
		var v struct {
			TaskID string `json:"task_id"`
		}
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		return marshal(struct {
			Found bool `json:"found"`
			Task  *struct {
				ID          string `json:"id"`
				Title       string `json:"title"`
				Status      string `json:"status"`
				ContainerID string `json:"container_id"`
				ScopeID     string `json:"scope_id"`
			} `json:"task,omitempty"`
		}{Found: v.TaskID == "task" && r.Nonce != "", Task: &struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Status      string `json:"status"`
			ContainerID string `json:"container_id"`
			ScopeID     string `json:"scope_id"`
		}{ID: "task", Title: r.Nonce, Status: r.Status, ContainerID: "fixture", ScopeID: "fixture"}})
	case "task_project_process_name":
		return marshal(struct {
			ProcessName string `json:"process_name"`
		}{ProcessName: r.ProcessName})
	case "task_dispatch_config":
		return marshal(struct {
			EscalatedState string `json:"escalated_state"`
		}{EscalatedState: "awaiting_choice"})
	case "prerequisite_check":
		return marshal(struct {
			MayBegin bool `json:"may_begin"`
		}{MayBegin: true})
	case "hydrate_task":
		var v struct {
			TaskID string `json:"task_id"`
		}
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		if v.TaskID != "task" || r.Nonce == "" {
			return nil, errors.New("unknown task")
		}
		quest := &hostexec.Quest{Task: hostexec.TaskIdentity{ID: "task", Title: r.Nonce, Description: r.Nonce}}
		return marshal(struct {
			Quest *hostexec.Quest `json:"quest"`
		}{Quest: quest})
	case daemonproto.MethodWorkflowStartState:
		var v daemonproto.WorkflowStartStateParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		if v.TaskID != "task" || v.Status == nil || *v.Status != "awaiting_choice" || v.RecordedState == nil {
			return nil, errors.New("invalid start-state question")
		}
		resolver, err := process.NewProcessResolver(ctx, r.Root, nil)
		if err != nil {
			return nil, err
		}
		resolved, err := resolver.Resolve(r.ProcessName)
		if err != nil {
			return nil, err
		}
		if _, ok := resolved.Definition.States[*v.RecordedState]; !ok {
			return nil, errors.New("unknown recorded state")
		}
		return marshal(daemonproto.WorkflowStartStateResult{StartState: *v.RecordedState, Source: daemonproto.WorkflowStartSourceRecordedState, ProcessName: resolved.Definition.Name})
	case hostproto.MethodWorkerRegister:
		var v hostproto.WorkerRegisterParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		r.Workers[peer] = v.Identity
		r.LastSeen[peer] = time.Now().UTC()
		return marshal(worker.RegisterResponse{WorkerID: v.Identity.WorkerID, Accepted: true, HeartbeatInterval: time.Second})
	case hostproto.MethodWorkerHeartbeat:
		if r.Workers[peer].WorkerID == "" {
			return nil, errors.New("unregistered heartbeat")
		}
		r.LastSeen[peer] = time.Now().UTC()
		return marshal(worker.HeartbeatResponse{OK: true, ServerTime: time.Now().UTC()})
	case hostproto.MethodWorkerDeregister:
		delete(r.Workers, peer)
		delete(r.LastSeen, peer)
		return marshal(nil)
	case hostproto.MethodWorkerLiveness:
		var v hostproto.WorkerLivenessParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		out := hostproto.WorkerLivenessResult{ProjectRoot: v.ProjectRoot}
		for id, w := range r.Workers {
			now := r.LastSeen[id]
			if v.ProjectRoot != r.Root || now.IsZero() || time.Since(now) > 5*time.Second {
				continue
			}
			out.WorkerID = w.WorkerID
			out.Found = true
			out.LastSeen = &now
		}
		return marshal(out)
	case daemonproto.MethodWorkerLease:
		selected, err := daemonproto.DecodeWorkerLeaseParamsForRecovery(raw)
		if err != nil {
			return nil, err
		}
		w := r.Workers[peer]
		if w.WorkerID == "" {
			return nil, errors.New("unregistered lease")
		}
		r.Poll++
		pending := false
		for i := range r.Queue {
			q := &r.Queue[i]
			if q.State == "leased" {
				pending = true
			}
			if q.State != "pending" {
				continue
			}
			pending = true
			if !r.Delivery {
				continue
			}
			var req runtimeRequest
			if err := json.Unmarshal(q.Request, &req); err != nil {
				return nil, err
			}
			timeout, err := time.ParseDuration(req.Contract.ExecutionTimeout)
			if err != nil {
				return nil, err
			}
			ref := executor.LeaseRef{Token: uuid.NewString(), Generation: "1"}
			run := executor.RunBinding{RunID: req.Run.RunID, Attempt: 1, DispatchedAt: req.Run.DispatchedAt, Placement: req.Run.Placement, PredecessorRunID: req.Run.PredecessorRunID, Lease: ref}
			q.Lease = daemonproto.WorkerLeaseResult{RunContractVersion: 1, Run: run, ExecutionID: uuid.NewString(), LeaseToken: ref.Token, LeaseGeneration: ref.Generation, TaskID: req.TaskID, TaskSpec: req.TaskSpec, LeaseTimeout: 30 * time.Second, RequiredEngine: req.RequiredEngine, Contract: executor.TaskContract{ExecutionTimeout: timeout, RevisionBudget: req.Contract.RevisionBudget, GateNames: req.Contract.GateNames, WorkspaceMode: req.Contract.WorkspaceMode, Model: req.Contract.Model}}
			daemonproto.CaptureWorkerLeaseSelection(&q.Lease, selected.ProcessDrainVersion, selected.ProcessHost)
			if req.Workflow != nil {
				q.Lease.Workflow = &executor.WorkflowSpec{ProcessName: req.Workflow.ProcessName, ProcessYAML: req.Workflow.ProcessYAML, StartState: req.Workflow.StartState, TargetState: req.Workflow.TargetState}
			}
			q.State, q.Peer = "leased", peer
			return marshal(q.Lease)
		}
		if !pending && r.Barrier != "" && r.Poll > r.BarrierPoll {
			r.EmptyPoll, r.EmptyWorker = r.Poll, w.WorkerID
		}
		return marshal(daemonproto.WorkerLeaseResult{})
	case hostproto.MethodWorkerResolveRunBinding:
		request, err := hostproto.DecodeWorkerResolveRunBindingParamsForRecovery(raw)
		if err != nil {
			return nil, err
		}
		for _, q := range r.Queue {
			if q.State != "leased" || q.Peer != peer || r.Workers[peer].WorkerID == "" || q.Lease.ExecutionID != request.ExecutionID || q.Lease.Run.Lease != request.Lease {
				continue
			}
			if q.Lease.ProcessHost != request.ProcessHost {
				return nil, daemonproto.ErrorWithKind("UNAUTHORIZED", "saved origin mismatch", daemonproto.ErrorKindProcessRecoveryOriginMismatch)
			}
			if q.Lease.RunContractVersion > request.RunContractVersion {
				return nil, refusal("process_hold_conflict")
			}
			return json.Marshal(hostproto.WorkerResolveRunBindingResult{RunContractVersion: q.Lease.RunContractVersion, Run: q.Lease.Run, ProcessDrainVersion: q.Lease.ProcessDrainVersion, ProcessHost: q.Lease.ProcessHost})
		}
		return nil, refusal("process_hold_conflict")
	case daemonproto.MethodWorkerProcessRecord:
		return p.recordRuntimeProcess(peer, raw)
	case daemonproto.MethodWorkerProcessRecoveryApply:
		request, err := daemonproto.DecodeWorkerProcessRecoveryApplyParams(raw)
		if err != nil {
			return nil, err
		}
		kind := "process_hold_conflict"
		if request.Action == "read_receipt" {
			kind = daemonproto.ErrorKindProcessRecoveryReceiptNotFound
		}
		return nil, daemonproto.ErrorWithKind("NOT_FOUND", "fixture has no process recovery hold or receipt", kind)
	case hostproto.MethodPromptExtract:
		var v hostproto.PromptExtractParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		var quest hostexec.Quest
		if err := json.Unmarshal(v.TaskSpec, &quest); err != nil {
			return nil, err
		}
		return marshal(hostproto.PromptExtractResult{Title: quest.Task.Title, Description: quest.Task.Description})
	case hostproto.MethodPromptAugment:
		var v hostproto.PromptAugmentParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		var quest hostexec.Quest
		if err := json.Unmarshal(v.TaskSpec, &quest); err != nil {
			return nil, err
		}
		quest.Task.Description = v.AugmentedDescription
		spec, err := json.Marshal(quest)
		if err != nil {
			return nil, err
		}
		return marshal(hostproto.PromptAugmentResult{TaskSpec: spec})
	}
	// Every worker effect is bound to a saved acquisition and actual registration.
	if err := validateRuntimeEffect(method, raw); err != nil {
		return nil, err
	}
	var b daemonproto.WorkerExecutionBinding
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	var q *RuntimeOccurrence
	for i := range r.Queue {
		candidate := &r.Queue[i]
		if candidate.State == "leased" && candidate.Peer == peer && b.Run != nil && b.Lease != nil && b.Run.Equal(candidate.Lease.Run) && *b.Lease == candidate.Lease.Run.Lease && b.ExecutionID == candidate.Lease.ExecutionID {
			q = candidate
			break
		}
	}
	if q == nil {
		return nil, fmt.Errorf("unsupported or unbound runtime operation %s", method)
	}
	var token struct {
		LeaseToken string `json:"lease_token"`
	}
	if err := json.Unmarshal(raw, &token); err != nil {
		return nil, err
	}
	if token.LeaseToken != "" && token.LeaseToken != q.Lease.LeaseToken {
		return nil, errors.New("foreign task lease token")
	}

	switch method {
	case hostproto.MethodWorkerAck, hostproto.MethodWorkerProgress, hostproto.MethodWorkerOutput:
		return marshal(nil)
	case daemonproto.MethodWorkerRenew:
		now := time.Now().UTC()
		return marshal(worker.LeaseRenewal{Lease: q.Lease.Run.Lease, ServerTime: now, ExpiresAt: now.Add(30 * time.Second)})
	case hostproto.MethodDaemonLock, hostproto.MethodDaemonUnlock:
		var v hostproto.LockParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		if v.TaskID != q.Lease.TaskID || v.LockerID == "" {
			return nil, errors.New("invalid locker")
		}
		if method == hostproto.MethodDaemonLock {
			if q.LockedBy != "" && q.LockedBy != v.LockerID {
				return nil, errors.New("locked")
			}
			q.LockedBy = v.LockerID
		} else {
			if q.LockedBy != v.LockerID {
				return nil, errors.New("foreign unlock")
			}
			q.LockedBy = ""
		}
		return marshal(nil)
	case daemonproto.MethodWorkerWorkflowState:
		var v hostproto.BoundWorkerWorkflowStateParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		r.Entries = append(r.Entries, v.WorkerWorkflowStateParams)
		return marshal(daemonproto.WorkflowStateResult{State: v.State})
	case daemonproto.MethodWorkerComplete:
		var v daemonproto.WorkerCompleteParams
		if err := daemonproto.DecodeClosed(raw, &v); err != nil {
			return nil, err
		}
		if !v.Result.Success {
			return nil, errors.New("unsuccessful completion")
		}
		q.State, r.Status = "completed", "delivered"
		return marshal(nil)
	case daemonproto.MethodWorkerFail, daemonproto.MethodWorkerEscalate, daemonproto.MethodWorkerLeaseLost:
		q.State = "failed"
		return marshal(nil)
	default:
		return nil, fmt.Errorf("unsupported runtime operation %s", method)
	}
}

// validateRuntimeEffect keeps fixture worker ingress closed at the same DTO
// boundaries as a provider implementation; unknown effects never become no-ops.
func validateRuntimeEffect(method string, raw json.RawMessage) error {
	switch method {
	case hostproto.MethodWorkerAck:
		var v hostproto.LeaseTokenParams
		return daemonproto.DecodeClosed(raw, &v)
	case hostproto.MethodWorkerProgress:
		var v hostproto.WorkerProgressParams
		return daemonproto.DecodeClosed(raw, &v)
	case hostproto.MethodWorkerOutput:
		var v hostproto.WorkerOutputParams
		return daemonproto.DecodeClosed(raw, &v)
	case daemonproto.MethodWorkerRenew:
		var v daemonproto.WorkerExecutionBinding
		return daemonproto.DecodeClosed(raw, &v)
	case hostproto.MethodDaemonLock, hostproto.MethodDaemonUnlock:
		var v hostproto.LockParams
		return daemonproto.DecodeClosed(raw, &v)
	case daemonproto.MethodWorkerWorkflowState:
		var v hostproto.BoundWorkerWorkflowStateParams
		return daemonproto.DecodeClosed(raw, &v)
	case daemonproto.MethodWorkerComplete:
		var v daemonproto.WorkerCompleteParams
		return daemonproto.DecodeClosed(raw, &v)
	case daemonproto.MethodWorkerFail:
		var v daemonproto.WorkerFailParams
		return daemonproto.DecodeClosed(raw, &v)
	case daemonproto.MethodWorkerEscalate:
		var v daemonproto.WorkerEscalateParams
		return daemonproto.DecodeClosed(raw, &v)
	case daemonproto.MethodWorkerLeaseLost:
		var v daemonproto.WorkerLeaseLostParams
		return daemonproto.DecodeClosed(raw, &v)
	default:
		return fmt.Errorf("unsupported runtime effect %s", method)
	}
}

// ResolutionReceipts exposes immutable native evidence without lifecycle tokens,
// ordered by effect ID, escalation ID and native occurrence key.
func (p *Provider) ResolutionReceipts() ([]daemonproto.DispatchSettlementReceipt, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.settlement == nil {
		return nil, errSettlementNotServed
	}
	keys := make([]string, 0, len(p.settlement.Receipts))
	for key := range p.settlement.Receipts {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := p.settlement.Receipts[keys[i]], p.settlement.Receipts[keys[j]]
		if a.EffectID != b.EffectID {
			return a.EffectID < b.EffectID
		}
		if a.Resolution.EscalationID != b.Resolution.EscalationID {
			return a.Resolution.EscalationID < b.Resolution.EscalationID
		}
		return keys[i] < keys[j]
	})
	receipts := make([]daemonproto.DispatchSettlementReceipt, 0, len(keys))
	for _, key := range keys {
		receipts = append(receipts, p.settlement.Receipts[key])
	}
	return copied(receipts, nil)
}
