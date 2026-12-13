package daemonproto

import (
	"errors"
	"math"

	"encoding/json"
	"path/filepath"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

const MethodWorkerRunState = "worker_run_state"

// WorkerRunStateParams carries private acquisition comparisons, never a locator.
type WorkerRunStateParams struct {
	WorkerExecutionBinding
	Version          int                        `json:"version"`
	Operation        string                     `json:"operation"`
	RunID            string                     `json:"run_id,omitempty"`
	Scope            *executor.ScopeTask        `json:"scope,omitempty"`
	ExpectedRevision *uint64                    `json:"expected_revision,omitempty"`
	Mutation         *executor.RunStateMutation `json:"mutation,omitempty"`
	Digest           string                     `json:"digest,omitempty"`
}

// WorkerRunStateContext explicitly carries fields excluded from stored context JSON.
type WorkerRunStateContext struct {
	RunContractVersion int                       `json:"run_contract_version,omitempty"`
	ScopeID            string                    `json:"scope_id"`
	Subject            executor.RunStateSubject  `json:"subject"`
	AuthorRef          string                    `json:"author_ref"`
	Workflow           executor.RunStateWorkflow `json:"workflow"`
	ExecutionID        string                    `json:"execution_id"`
	Run                executor.RunBinding       `json:"run_binding"`
	SessionDirectory   string                    `json:"session_directory"`
}

func PoolStateContext(c executor.RunStateContext) WorkerRunStateContext {
	return WorkerRunStateContext{ScopeID: c.ScopeID, Subject: c.Subject, AuthorRef: c.AuthorRef, Workflow: c.Workflow, ExecutionID: c.ExecutionID, Run: c.Run, SessionDirectory: c.SessionDirectory}
}
func (c WorkerRunStateContext) ExecutionContext() executor.RunStateContext {
	return executor.RunStateContext{ScopeID: c.ScopeID, Subject: c.Subject, AuthorRef: c.AuthorRef, Workflow: c.Workflow, ExecutionID: c.ExecutionID, Run: c.Run, SessionDirectory: c.SessionDirectory}
}

type WorkerRunStateResult struct {
	WorkerExecutionBinding
	Version   int                       `json:"version"`
	Operation string                    `json:"operation"`
	Context   *WorkerRunStateContext    `json:"context,omitempty"`
	State     *executor.RunState        `json:"state,omitempty"`
	States    *[]executor.RunState      `json:"states,omitempty"`
	Receipt   *executor.RunStateReceipt `json:"receipt,omitempty"`
}

func DecodeWorkerRunStateParams(raw json.RawMessage) (WorkerRunStateParams, error) {
	var p WorkerRunStateParams
	if err := DecodeParams(raw, &p, MethodWorkerRunState); err != nil {
		return p, err
	}
	if p.Version != 1 || p.ExecutionID == "" || p.Lease == nil || p.Run == nil || p.Run.Validate() != nil || p.Run.Placement != "pool" || p.Run.Lease != *p.Lease {
		return p, Error(CodeInvalidParams, "worker_run_state requires v1 and an exact pool acquisition")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return p, err
	}
	for _, field := range []string{"run_id", "scope", "expected_revision", "mutation", "digest"} {
		if _, present := fields[field]; !present {
			continue
		}
		allowed := p.Operation == ImportParked && field == "digest" || p.Operation == "load" && field == "run_id" || p.Operation == "lookup" && field == "scope" || p.Operation == "apply" && (field == "expected_revision" || field == "mutation" || field == "digest")
		if !allowed {
			return p, Error(CodeInvalidParams, "worker_run_state field belongs to another operation")
		}
	}
	valid := false
	switch p.Operation {
	case "context":
		valid = p.RunID == "" && p.Scope == nil && p.ExpectedRevision == nil && p.Mutation == nil && p.Digest == ""
	case "load":
		valid = p.RunID == p.Run.RunID && p.Scope == nil && p.ExpectedRevision == nil && p.Mutation == nil && p.Digest == ""
	case "lookup":
		valid = p.RunID == "" && p.Scope != nil && p.ExpectedRevision == nil && p.Mutation == nil && p.Digest == ""
	case ImportParked:
		valid = p.Run.PredecessorRunID != "" && ValidLifecycleDigest(p.Digest) && exactContinuationObject(raw, p)
	case "apply":
		valid = p.RunID == "" && p.Scope == nil && p.ExpectedRevision != nil && *p.ExpectedRevision < math.MaxUint64 && p.Mutation != nil && p.Digest == executor.RunStateMutationDigest(*p.ExpectedRevision, *p.Mutation)
		if valid {
			switch p.Mutation.Kind {
			case "init", "begin_visit", "observe_session", "artifact_intent", "complete_visit", "prepare_terminal":
			default:
				valid = false
			}
		}
	}
	if !valid {
		return p, Error(CodeInvalidParams, "invalid worker_run_state operation shape")
	}
	return p, nil
}

func DecodeWorkerRunStateResult(raw json.RawMessage, p WorkerRunStateParams) (WorkerRunStateResult, error) {
	var r WorkerRunStateResult
	if err := jsonstrict.Decode(raw, &r, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return r, err
	}
	if err := ValidateWorkerRunJSON(raw); err != nil {
		return r, err
	}
	if r.Context != nil {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return r, err
		}
		if err := ValidateWorkerRunJSON(fields["context"]); err != nil {
			return r, err
		}
	}
	bad := errors.New("worker_run_state acknowledgment mismatch")
	if r.Version != 1 || r.Operation != p.Operation || r.ExecutionID != p.ExecutionID || r.Lease == nil || p.Lease == nil || *r.Lease != *p.Lease || r.Run == nil || p.Run == nil || !r.Run.Equal(*p.Run) {
		return r, bad
	}
	count := 0
	if r.Context != nil {
		count++
	}
	if r.State != nil {
		count++
	}
	if r.States != nil {
		count++
	}
	if r.Receipt != nil {
		count++
	}
	if count != 1 {
		return r, bad
	}
	switch p.Operation {
	case "context":
		c := r.Context
		if c == nil || c.ExecutionID != p.ExecutionID || !c.Run.Equal(*p.Run) || !filepath.IsAbs(c.ScopeID) || c.Subject.Owner == "" || c.Subject.Store == "" || c.AuthorRef == "" || c.Workflow.Name == "" || c.Workflow.SHA256 == "" || executor.ValidateRetainedSessionDirectory(c.ScopeID, p.Run.RunID, c.SessionDirectory) != nil {
			return r, bad
		}
	case "load":
		if r.State == nil || r.State.RunID != p.RunID || r.State.Revision == 0 {
			return r, bad
		}
	case "lookup":
		if r.States == nil {
			return r, bad
		}
	case ImportParked:
		if p.Version != 1 || p.Run.PredecessorRunID == "" || !ValidLifecycleDigest(p.Digest) || r.RunContractVersion != p.RunContractVersion || !exactContinuationObject(raw, r) || r.Receipt == nil || r.Receipt.RunID != p.Run.RunID || r.Receipt.Revision != 1 || r.Receipt.Digest != p.Digest {
			return r, bad
		}
	case "apply":
		if r.Receipt == nil || p.ExpectedRevision == nil || r.Receipt.RunID != p.Run.RunID || r.Receipt.Revision != *p.ExpectedRevision+1 || r.Receipt.Digest != p.Digest {
			return r, bad
		}
	default:
		return r, bad
	}
	return r, nil
}
