package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/landqueue/ingress"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// EnqueueResult is orthogonal to the engine outcome. Only an unsuccessful
// attempt changes the command status returned by dispatch and run wait.
type EnqueueResult struct {
	Enqueue       string `json:"enqueue,omitempty"`
	EnqueueKey    string `json:"enqueue_key,omitempty"`
	EnqueueReason string `json:"enqueue_reason,omitempty"`
	RunExitCode   *int   `json:"run_exit_code,omitempty"`
}

func (v RunTerminal) validEnqueue() bool {
	switch v.Enqueue {
	case "":
		return v.EnqueueKey == "" && v.EnqueueReason == "" && v.RunExitCode == nil
	case ingress.Pending:
		return ingress.ValidKey(v.EnqueueKey) && v.EnqueueReason == "" && v.RunExitCode == nil
	case "failed":
		return v.EnqueueKey == "" && v.RunExitCode != nil && v.Code == 9 &&
			(v.EnqueueReason == ingress.Busy || v.EnqueueReason == ingress.Refused || v.EnqueueReason == ingress.StoreError)
	}
	return false
}

type delivery struct {
	grant    adhoclease.Grant
	binding  *adhoclease.TaskBinding
	executor string
}

// project returns nil without error for ineligible outcomes. Contradictory
// evidence on an offered result is an admission refusal under opt-in.
func (d delivery) project(out *DispatchOutcome, project string) (*ingress.Candidate, error) {
	o, r, g := out.Observation, out.Result, d.grant
	if o == nil || !o.Terminal.Confirmed || r == nil || r.ResultKind != "" || o.UncommittedSnapshot != nil || out.ArtifactRecovery != nil {
		return nil, nil
	}
	if o.Terminal.Kind != executor.TerminalReportComplete && o.Terminal.Kind != executor.TerminalReportEscalate {
		return nil, nil
	}
	if o.Terminal.Kind == executor.TerminalReportEscalate && (r.HeadCommit == "" || r.HeadCommit == r.BaseCommit) {
		return nil, nil
	}
	if r.Kind != "git_branch" || o.RunID != out.RunID || o.RunID != g.Run.RunID ||
		o.Attempt != g.Run.Attempt || o.Attempt == 0 || o.Attempt > math.MaxInt || g.TaskRef != out.TaskID {
		return nil, ingress.ErrRefused
	}
	c := ingress.Candidate{
		Project: project, SourceRoot: g.SourceRoot, RunID: o.RunID, Attempt: int(o.Attempt),
		TaskID: g.TaskRef, Executor: d.executor, Engine: out.EngineProvenance, Kind: o.Terminal.Kind,
		Source: wire.GitLandSource{Repository: r.RepositoryLocator, Ref: r.RefName, BaseOID: r.BaseCommit, HeadOID: r.HeadCommit},
	}
	if b := d.binding; b != nil {
		c.Owner, c.StoreID, c.Actor = b.PluginOwner, b.StoreID, b.ActorID
	}
	for _, receipt := range o.Events {
		e := receipt.Event
		if e == nil || e.Kind != "terminal_outcome" {
			continue
		}
		if !receipt.Accepted || e.RunID != c.RunID || e.Attempt != o.Attempt ||
			e.LeaseGeneration != g.Run.Lease.Generation || e.EventID == "" || receipt.EventID != e.EventID ||
			receipt.Sequence != e.Sequence || e.Sequence == 0 {
			return nil, ingress.ErrRefused
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(e.Payload))
		if c.EventID != "" {
			if c.EventID != e.EventID || c.Sequence != e.Sequence || c.Digest != digest {
				return nil, ingress.ErrRefused
			}
			continue
		}
		var p struct {
			Kind             executor.TerminalReportKind
			Event            executor.EscalationEvent
			Ref              *ResultReference `json:"result_reference"`
			Validation       string           `json:"result_validation"`
			Dirty            bool             `json:"result_dirty"`
			ObservationError string           `json:"result_observation_error"`
		}
		if json.Unmarshal(e.Payload, &p) != nil || p.Kind != c.Kind || p.Ref == nil || *p.Ref != *r {
			return nil, ingress.ErrRefused
		}
		if c.Kind == executor.TerminalReportEscalate {
			if p.Event.Reason != executor.EscalationReasonHumanReviewRequest {
				return nil, nil
			}
			c.Reason = p.Event.Reason
			if p.Event.TaskID != c.TaskID || p.Event.Metadata["lease_branch"] != r.RefName || p.Event.Metadata["lease_head"] != r.HeadCommit {
				return nil, ingress.ErrRefused
			}
		}
		if p.Dirty || p.ObservationError != "" {
			return nil, ingress.ErrRefused
		}
		c.EventID, c.Sequence, c.Digest, c.Validation = e.EventID, e.Sequence, digest, p.Validation
	}
	if c.EventID == "" {
		return nil, ingress.ErrRefused
	}
	return &c, nil
}

// selectIngress freezes the choice before crossing the queue boundary.
// The producer lock stays held through publication. Neither a waiter nor a
// replay can execute this continuation.
func (w *outcomeWriter) selectIngress(ctx context.Context, out *DispatchOutcome) func() {
	r := &w.record
	if w.delivery == nil || r.Selection.Outcome != "completed" && r.Selection.Outcome != "escalated" {
		return nil
	}
	candidate, proofErr := w.delivery.project(out, r.Store)
	if candidate == nil && proofErr == nil {
		return nil
	}
	r.Candidate = candidate
	store := ingress.Store{Layout: w.layout, Project: r.Store, Repository: out.Result.RepositoryLocator}
	enabled, policyErr := store.Enabled()
	if policyErr == nil && !enabled {
		return nil
	}
	r.AutoEnqueue = true
	return func() {
		err := policyErr
		if err == nil {
			err = proofErr
		}
		if err == nil {
			var item ingress.Item
			item, err = store.Insert(ctx, *candidate)
			if err == nil {
				out.EnqueueResult = EnqueueResult{Enqueue: ingress.Pending, EnqueueKey: item.Key}
				return
			}
		}
		out.EnqueueResult = EnqueueResult{Enqueue: "failed", EnqueueReason: ingress.Reason(err)}
	}
}

// FrozenDelivery reads the producer's choice under its lock, including an
// abandoned deciding record. Manual admission never republishes the outcome.
func FrozenDelivery(ctx context.Context, inputs runtimepath.Inputs, store ingress.Store, id string, attempt int) (ingress.Candidate, error) {
	var none ingress.Candidate
	dir, err := outcomeDirectory(store.Layout, store.Project, false)
	if errors.Is(err, os.ErrNotExist) {
		return none, ingress.ErrRefused
	}
	if err != nil {
		return none, err
	}
	defer func() { _ = dir.Close() }()
	key := outcomeKey(id)
	if _, err = dir.Lstat(key + ".json"); errors.Is(err, os.ErrNotExist) {
		return none, ingress.ErrRefused
	} else if err != nil {
		return none, err
	}
	unlock, err := ingress.Lock(ctx, dir, key)
	if err != nil {
		return none, err
	}
	defer unlock()
	r, err := readOutcomeRecord(dir, store.Project, id)
	if err != nil {
		return none, err
	}
	if r.Candidate == nil || r.Candidate.Attempt != attempt {
		return none, ingress.ErrRefused
	}
	resolved, err := adhocstate.Resolve(ctx, inputs, r.Source)
	if err != nil || resolved.Runtime || resolved.StoreRoot != r.Store || resolved.SourceRoot != r.Source {
		return none, ingress.ErrRefused
	}
	return *r.Candidate, nil
}
