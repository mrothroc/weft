package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// newRunID is the single pool run entropy owner. No correlation is an input.
func newRunID() string { return uuid.NewString() }

func (s *Service) journal() *admissionstore.Store {
	if s.deps.AdmissionJournal != nil {
		return s.deps.AdmissionJournal
	}
	return admissionstore.New(filepath.Join(s.deps.ProjectRoot, storepaths.DirName, storepaths.DaemonDBFileName))
}

// OpenExistingIssuer resolves the source journal through the same owner as
// dispatch. Inspection cannot enroll an issuer or initialize a missing journal.
func OpenExistingIssuer(ctx context.Context, root string, inputs runtimepath.Inputs) (*adhoclease.ExistingIssuer, error) {
	layout, err := inputs.Layout()
	if err != nil {
		return nil, err
	}
	journal := NewService(Deps{ProjectRoot: root}).journal()
	cfg, err := journal.ExistingAdhocConfig(ctx, layout, inputs)
	if err != nil {
		return nil, err
	}
	return adhoclease.OpenExistingIssuer(ctx, cfg)
}

// journalAt resolves the admission journal for a run whose store root may differ
// from the project root (a non-project ad hoc source keyed under the runtime
// root). An empty or project-equal root keeps the ordinary journal.
func (s *Service) journalAt(storeRoot string) *admissionstore.Store {
	if storeRoot == "" || storeRoot == s.deps.ProjectRoot {
		return s.journal()
	}
	return admissionstore.New(filepath.Join(storeRoot, storepaths.DirName, storepaths.DaemonDBFileName))
}
func (s *Service) checkAdmissionBinding() error {
	if s.deps.ValidateBindings != nil {
		return s.deps.ValidateBindings("dispatch admission")
	}
	return nil
}

// These surfaces ask the composition root to validate the providers needed by
// a fresh dispatch. Other daemon actions use their ordinary binding checks.
const (
	ManagedRunAdmissionSurface  = "managed run admission"
	WorkflowRunAdmissionSurface = "workflow run admission"
)

func (p *PreparedDispatch) validateRunAdmission() error {
	deps := p.service.deps
	if p.admissionSurface == "" || deps.ProjectRoot == "" || deps.ValidateBindings == nil {
		return nil
	}
	return deps.ValidateBindings(p.admissionSurface)
}

func (s *Service) admissionNow() time.Time {
	if s.deps.Now != nil {
		return s.deps.Now().UTC()
	}
	return time.Now().UTC()
}
func (s *Service) mintRunID() string {
	if s.deps.MintRunID != nil {
		return s.deps.MintRunID()
	}
	return newRunID()
}

// redispatchOperationKey identifies one provider-issued escalation occurrence.
func redispatchOperationKey(taskID, escalationID string) string {
	tuple, _ := json.Marshal([]string{taskID, escalationID})
	return "redispatch:v1:" + string(tuple)
}

func (s *Service) admissionIdentity(kind, queue, key string, input any, cfg ConfigSnapshot) (admissionstore.Candidate, error) {
	if key == "" {
		key = uuid.NewString()
	}
	// Producer keys scope a request; they are excluded from its input digest.
	switch v := input.(type) {
	case EnqueueInput:
		v.AdmissionKey = ""
		// Keep push requests comparable with admissions recorded before the alias.
		// Other namespaces may already contain the literal remote from callers
		// that used it before it selected push dispatch.
		if queue == pushQueue && isPushTarget(v.Target) {
			v.Target = legacyPushTarget
		}
		v.ProviderOptions = cloneOptions(v.ProviderOptions)
		v.ExecutorOptions = cloneOptions(v.ExecutorOptions)
		input = v
	case DispatchInput:
		v.AdmissionKey = ""
		v.ProviderOptions = cloneOptions(v.ProviderOptions)
		v.ExecutorOptions = cloneOptions(v.ExecutorOptions)
		input = v
		if v.FixBase != "" {
			input = struct {
				Request  DispatchInput
				Feedback [32]byte
			}{v, sha256.Sum256([]byte(v.FixFeedback))}
		}
	case RedispatchInput:
		v.AdmissionKey = ""
		input = v
	}
	// Pool defaults are not part of a legacy request or its original digest.
	if queue != "adhoc" {
		cfg.ExecutorDefaults = nil
	}
	encoded, err := json.Marshal(struct {
		Kind   string
		Input  any
		Config ConfigSnapshot
		Root   string
	}{kind, input, cfg, s.deps.ProjectRoot})
	if err != nil {
		return admissionstore.Candidate{}, err
	}
	digest := sha256.Sum256(encoded)
	scope := admissionScope(s.deps.AdmissionScope, queue, s.deps.ProjectRoot)
	return admissionstore.Candidate{Scope: scope, Kind: kind, Key: key, Digest: hex.EncodeToString(digest[:])}, nil
}

func admissionScope(fields ...string) string {
	raw, _ := json.Marshal(fields)
	return string(raw)
}

func (s *Service) lookupAdmission(ctx context.Context, c admissionstore.Candidate) (admissionstore.Record, bool, error) {
	if err := s.checkAdmissionBinding(); err != nil {
		return admissionstore.Record{}, false, err
	}
	r, err := s.journal().Lookup(ctx, c.Scope, c.Kind, c.Key, c.Digest)
	if errors.Is(err, admissionstore.ErrNotFound) {
		return admissionstore.Record{}, false, nil
	}
	return r, err == nil, err
}

// Snapshots contain immutable preparation facts, never submission ownership.
type enqueueAdmissionSnapshot struct {
	Request            EnqueueRequest
	Outcome            EnqueueOutcome
	RoutingRoot, Model string
	SchedulerOrigin    *daemonproto.SchedulerDispatchOrigin `json:",omitempty"`
}
type redispatchAdmissionSnapshot struct {
	Request EnqueueRequest
	Outcome RedispatchOutcome
	Esc     *escalation.Escalation
}

func (s *Service) replayEnqueue(ctx context.Context, r admissionstore.Record, enqueuer TaskEnqueuer, storedTask bool) (*PreparedEnqueue, error) {
	var snapshot enqueueAdmissionSnapshot
	if err := json.Unmarshal(r.FrozenRequest, &snapshot); err != nil {
		return nil, err
	}
	if err := CheckPoolExecutionRequest(snapshot.Request); err != nil {
		return nil, err
	}
	// Replay cleanup cannot abandon a session potentially owned by accepted work.
	ownership := &sessionOwnership{held: true}
	p := &PreparedEnqueue{service: s, replay: true, storedTask: storedTask, ownership: ownership, enqueuer: enqueuer, request: snapshot.Request, outcome: snapshot.Outcome, routingRoot: snapshot.RoutingRoot, model: snapshot.Model}
	if err := attachAdmission(ctx, p.service, r, admissionDestination{&p.admission, &p.request, &p.outcome.AdmissionKey, &p.outcome.RunID, &p.outcome.DispatchedAt}); err != nil {
		return nil, err
	}
	return p, nil
}
func (s *Service) replayRedispatch(ctx context.Context, r admissionstore.Record, enqueuer TaskEnqueuer, esc *escalation.Escalation) (*PreparedRedispatch, error) {
	if esc == nil {
		return nil, fmt.Errorf("redispatch escalation context is required: %w", admissionstore.ErrConflict)
	}
	var snapshot redispatchAdmissionSnapshot
	if err := json.Unmarshal(r.FrozenRequest, &snapshot); err != nil {
		return nil, err
	}
	if snapshot.Esc == nil || snapshot.Esc.ID != esc.ID || snapshot.Request.TaskID != esc.TaskID {
		return nil, fmt.Errorf("redispatch occurrence changed: %w", admissionstore.ErrConflict)
	}
	if err := CheckPoolExecutionRequest(snapshot.Request); err != nil {
		return nil, err
	}
	// Replay cleanup cannot abandon a session potentially owned by accepted work.
	ownership := &sessionOwnership{held: true}
	p := &PreparedRedispatch{service: s, replay: true, ownership: ownership, enqueuer: enqueuer, request: snapshot.Request, outcome: snapshot.Outcome, esc: snapshot.Esc}
	if err := attachAdmission(ctx, p.service, r, admissionDestination{&p.admission, &p.request, &p.outcome.AdmissionKey, &p.outcome.RunID, &p.outcome.DispatchedAt}); err != nil {
		return nil, err
	}
	return p, nil
}

// admissionDestination projects shared admission facts without changing either
// prepared outcome's serialized shape.
type admissionDestination struct {
	record       *admissionstore.Record
	request      *EnqueueRequest
	key, runID   *string
	dispatchedAt *time.Time
}

func attachAdmission(ctx context.Context, service *Service, r admissionstore.Record, to admissionDestination) error {
	state, err := service.journal().ReadSubmission(ctx, r)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Legacy/corrupt records retain a handle whose Submit reports recovery refusal.
	if err == nil {
		r.ObservedRecoveryGeneration = state.Generation
	}
	*to.record = r
	to.request.Run = r.Run
	to.request.AdmissionKey = r.ProviderAdmissionKey
	*to.key = r.Key
	*to.runID = r.Run.RunID
	*to.dispatchedAt = r.Run.DispatchedAt
	return nil
}
func (s *Service) resolveEnqueue(ctx context.Context, c admissionstore.Candidate, p *PreparedEnqueue) error {
	if err := CheckPoolExecutionRequest(p.request); err != nil {
		return err
	}
	snapshot := enqueueAdmissionSnapshot{Request: p.request, Outcome: p.outcome, RoutingRoot: p.routingRoot, Model: p.model}
	if selection, ok := schedulerSelection(ctx); ok {
		snapshot.SchedulerOrigin = &selection.Origin
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	c.FrozenRequest = encoded
	c.SessionRef = p.outcome.SessionID
	if resume := continuing(ctx); resume != nil {
		c.PredecessorRunID = resume.start.SourceRunID
	}
	if p.replacingRun != "" {
		c.RetiringRun = p.replacingRun
		c.PredecessorRunID = p.replacingRun
	}
	if err := s.checkAdmissionBinding(); err != nil {
		return err
	}
	r, created, err := s.journal().PublishPreparation(ctx, c, p.preparationID, "", s.mintRunID)
	if err != nil {
		return err
	}
	if !created {
		replay, err := s.replayEnqueue(ctx, r, p.enqueuer, p.storedTask)
		if err != nil {
			return err
		}
		// The journal verified that this preparation belongs to the recorded run.
		*p = *replay
	} else {
		if err := attachAdmission(ctx, p.service, r, admissionDestination{&p.admission, &p.request, &p.outcome.AdmissionKey, &p.outcome.RunID, &p.outcome.DispatchedAt}); err != nil {
			return err
		}
		p.ownership.held = false
	}
	return nil
}
func (s *Service) resolveRedispatch(ctx context.Context, c admissionstore.Candidate, p *PreparedRedispatch) error {
	if err := CheckPoolExecutionRequest(p.request); err != nil {
		return err
	}
	encoded, err := json.Marshal(redispatchAdmissionSnapshot{p.request, p.outcome, p.esc})
	if err != nil {
		return err
	}
	c.FrozenRequest = encoded
	c.SessionRef = p.outcome.SessionID
	c.PredecessorRunID = p.esc.Metadata["run_id"]
	if err := s.checkAdmissionBinding(); err != nil {
		return err
	}
	var r admissionstore.Record
	var created bool
	if p.replace != nil {
		c.RetiringRun = p.replace.Run.RunID
	}
	r, created, err = s.journal().PublishPreparation(ctx, c, p.preparationID, p.esc.ID, s.mintRunID)
	if err != nil {
		return err
	}
	if !created {
		replay, err := s.replayRedispatch(ctx, r, p.enqueuer, p.esc)
		if err != nil {
			return err
		}
		*p = *replay
	} else {
		if err := attachAdmission(ctx, p.service, r, admissionDestination{&p.admission, &p.request, &p.outcome.AdmissionKey, &p.outcome.RunID, &p.outcome.DispatchedAt}); err != nil {
			return err
		}
		p.ownership.held = false
	}
	return nil
}

// lookupRecorded searches only this pinned owner/root's finite pool namespaces.
func (s *Service) lookupRecorded(ctx context.Context, kind, key string, input any, cfg ConfigSnapshot) (found admissionstore.Record, enqueuer TaskEnqueuer, exists bool, err error) {
	if key == "" {
		return found, nil, false, nil
	}
	for _, queue := range []string{"local", "remote", pushQueue} {
		identity, e := s.admissionIdentity(kind, queue, key, input, cfg)
		if e != nil {
			return found, nil, false, e
		}
		record, ok, e := s.lookupAdmission(ctx, identity)
		if e != nil {
			return found, nil, false, e
		}
		if !ok {
			continue
		}
		if exists {
			return found, nil, false, fmt.Errorf("ambiguous scoped admission: %w", admissionstore.ErrConflict)
		}
		exists = true
		found = record
		if queue == "local" {
			enqueuer = s.deps.LocalEnqueuer
		} else {
			enqueuer = s.deps.Enqueuer
		}
	}
	return found, enqueuer, exists, nil
}
