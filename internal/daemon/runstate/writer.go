package runstate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

type Writer struct {
	store            *Store
	context          executor.RunStateContext
	authority        executor.MutationAuthority
	verifier         executor.HandoffVerifier
	engineProvenance *executor.EngineProvenance
}

func NewWriter(s *Store, c executor.RunStateContext, a executor.MutationAuthority, v executor.HandoffVerifier) (*Writer, error) {
	if s == nil || a == nil || c.ScopeID == "" || c.Subject.Owner == "" || c.Subject.Store == "" || c.AuthorRef == "" || c.ExecutionID == "" || c.Workflow.Name == "" || c.Workflow.SHA256 == "" {
		return nil, executor.ErrContinuityBindingMismatch
	}
	if err := c.Run.Validate(); err != nil {
		return nil, err
	}
	// A nonempty retained-session locator is consumed by native engines; it must be
	// the shared derivation for this scope and run, whichever placement composed it.
	if c.SessionDirectory != "" {
		if err := executor.ValidateRetainedSessionDirectory(c.ScopeID, c.Run.RunID, c.SessionDirectory); err != nil {
			return nil, err
		}
	}
	return &Writer{store: s, context: c, authority: a, verifier: v}, nil
}
func (w *Writer) ExecutionContext(context.Context) (executor.RunStateContext, error) {
	return w.context, nil
}

// SetEngineProvenance records the engine selection on the run's init record. It
// must be called before the first Apply, which creates the record; a staged run
// that never applies records nothing. A nil argument clears it.
func (w *Writer) SetEngineProvenance(p *executor.EngineProvenance) {
	if p == nil {
		w.engineProvenance = nil
		return
	}
	copy := *p
	w.engineProvenance = &copy
}
func (w *Writer) Load(ctx context.Context, id string) (executor.RunState, error) {
	state, err := w.store.read(ctx, id)
	if err != nil {
		return state, err
	}
	if !sameSubject(state.Context, w.context) {
		return executor.RunState{}, executor.ErrContinuityBindingMismatch
	}
	return state, nil
}
func (w *Writer) Lookup(ctx context.Context, scope executor.ScopeTask) ([]executor.RunState, error) {
	if scope.ScopeID != w.context.ScopeID || scope.Subject != w.context.Subject {
		return nil, executor.ErrContinuityBindingMismatch
	}
	db, err := w.store.open(ctx, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	if err = checkReadSchema(ctx, db); err != nil {
		return nil, err
	}
	states := make([]executor.RunState, 0)
	err = retryTransient(ctx, func() error {
		states = make([]executor.RunState, 0)
		rows, err := db.QueryContext(ctx, "SELECT "+runStateColumns+" FROM run_states WHERE scope_id=? AND subject_owner=? AND subject_store=? AND COALESCE(task_ref,'')=? ORDER BY run_id", scope.ScopeID, scope.Subject.Owner, scope.Subject.Store, scope.Subject.TaskRef)
		if err != nil {
			return err
		}
		for rows.Next() {
			state, err := scanState(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			if sameSubject(state.Context, w.context) {
				states = append(states, state)
			}
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, err
	}
	return states, nil
}
func (w *Writer) bound(ctx context.Context) error {
	b, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || !b.Run.Equal(w.context.Run) || b.Lease != w.context.Run.Lease || b.ExecutionID != w.context.ExecutionID || b.TaskID != w.context.Subject.TaskRef {
		return executor.ErrContinuityBindingMismatch
	}
	return nil
}
func (w *Writer) mutate(ctx context.Context, digest string, fn func(*sql.Conn) error) error {
	if err := w.bound(ctx); err != nil {
		return err
	}
	op := executor.RunStateOperation{Binding: w.context.Run, Context: w.context, Digest: digest}
	invoked, committed := false, false
	err := w.authority.Mutate(ctx, op, func(ctx context.Context, check func(context.Context) error) error {
		if invoked {
			return ErrConflict
		}
		invoked = true
		if err := w.store.Initialize(ctx); err != nil {
			return err
		}
		if check == nil {
			return executor.ErrContinuityBindingMismatch
		}
		db, err := w.store.open(ctx, false)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		writeErr := immediate(ctx, db, func(conn *sql.Conn) error {
			if err := check(ctx); err != nil {
				return err
			}
			if err := checkSchema(ctx, conn); err != nil {
				return err
			}
			return fn(conn)
		})
		committed = writeErr == nil
		return writeErr
	})
	if err != nil && committed {
		return &executor.RunStateRecoveryError{Err: err}
	}
	if err == nil && !committed {
		return &executor.RunStateRecoveryError{Err: errors.New("authority returned without committed mutation")}
	}
	return err
}
func (w *Writer) Apply(ctx context.Context, revision uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	receipt := w.applyReceipt(revision, m)
	err := w.mutate(ctx, receipt.Digest, func(conn *sql.Conn) error {
		return w.apply(ctx, conn, revision, m)
	})
	if err != nil {
		return executor.RunStateReceipt{}, err
	}
	return receipt, nil
}

// ApplyOn stages the revision CAS on an already initialized daemon.db writer.
// The caller must verify live authority on this same connection in its open
// write transaction and confirm commit before using the returned receipt.
func (w *Writer) ApplyOn(ctx context.Context, conn *sql.Conn, revision uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	if err := w.bound(ctx); err != nil {
		return executor.RunStateReceipt{}, err
	}
	if err := checkSchema(ctx, conn); err != nil {
		return executor.RunStateReceipt{}, err
	}
	if err := w.apply(ctx, conn, revision, m); err != nil {
		return executor.RunStateReceipt{}, err
	}
	return w.applyReceipt(revision, m), nil
}

func (w *Writer) applyReceipt(revision uint64, m executor.RunStateMutation) executor.RunStateReceipt {
	return executor.RunStateReceipt{RunID: w.context.Run.RunID, Revision: revision + 1, Digest: executor.RunStateMutationDigest(revision, m)}
}

func (w *Writer) apply(ctx context.Context, conn *sql.Conn, revision uint64, m executor.RunStateMutation) error {
	state, err := load(ctx, conn, w.context.Run.RunID)
	if m.Kind == "init" {
		if m.Input != nil || revision != 0 || !errors.Is(err, ErrNotFound) {
			return ErrConflict
		}
		state = executor.RunState{SchemaVersion: 1, RunID: w.context.Run.RunID, Context: w.context, AffinitySessions: map[string]executor.AffinitySession{}, StageVisits: []executor.RunStateVisit{}, EngineProvenance: w.engineProvenance}
	} else {
		if err != nil {
			return err
		}
		if !sameSubject(state.Context, w.context) {
			return executor.ErrContinuityBindingMismatch
		}
		if state.Revision != revision || state.ReservedFor != "" {
			return ErrConflict
		}
		if err = update(&state, w.context, m); err != nil {
			return err
		}
	}
	state.Revision = revision + 1
	return save(ctx, conn, state, revision, m.Kind == "init")
}
func update(state *executor.RunState, c executor.RunStateContext, m executor.RunStateMutation) error {
	if (m.Input != nil) != (m.Kind == "observe_input") {
		return ErrConflict
	}
	if m.Kind != "observe_launch" && (m.LaunchNonce != "" || (m.Adapter != "" && (m.Kind != "begin_visit" || m.Mode != executor.FreshProcessMode))) {
		return ErrConflict
	}
	if m.Kind == "begin_visit" {
		if m.Stage == "" || (len(state.StageVisits) > 0 && state.StageVisits[len(state.StageVisits)-1].Status != "complete") {
			return ErrConflict
		}
		sum := sha256.Sum256([]byte(c.Run.Lease.Token))
		v := executor.RunStateVisit{Adapter: m.Adapter, ActorRef: m.ActorRef, SelectedEngine: m.SelectedEngine, IndependentOf: m.IndependentOf, ArtifactDeclarationDigest: m.ArtifactDeclarationDigest, Mode: m.Mode, Number: uint64(len(state.StageVisits) + 1), Stage: m.Stage, Anchor: m.Anchor, Status: "in_flight", Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, ExecutionID: c.ExecutionID, GrantFingerprint: hex.EncodeToString(sum[:])}
		if v.Mode == executor.FreshProcessMode && (m.Session != (executor.AffinitySession{}) || !state.ValidFreshVisit(v, c.Run.Placement)) {
			return ErrConflict
		}
		state.StageVisits = append(state.StageVisits, v)
		return nil
	}
	if m.Visit == 0 || m.Visit != uint64(len(state.StageVisits)) {
		return ErrConflict
	}
	visit := &state.StageVisits[m.Visit-1]
	if visit.Status != "in_flight" {
		return ErrConflict
	}
	if m.Kind == "observe_input" || m.Kind == "observe_launch" || m.Kind == "prepare_terminal" {
		sum := sha256.Sum256([]byte(c.Run.Lease.Token))
		if visit.Attempt != c.Run.Attempt || visit.Generation != c.Run.Lease.Generation || visit.ExecutionID != c.ExecutionID || visit.GrantFingerprint != hex.EncodeToString(sum[:]) {
			return ErrConflict
		}
	}
	switch m.Kind {
	case "observe_input":
		i := *m.Input
		if c.Run.Placement != "adhoc" || visit.Number != m.Visit || visit.LaunchNonce != "" || visit.Input != nil || visit.Stage != m.Stage || visit.Anchor != "" || visit.IndependentOf != "" || i.Receipt == "" || (i.StoredRef == "") != (i.Revision == "") || (i.StoredRef == "") != (i.Receipt == executor.StageInputAbsent) {
			return ErrConflict
		}
		visit.Input = &i
	case "observe_launch":
		if state.RunID != c.Run.RunID || visit.Number != m.Visit || visit.Stage != m.Stage || visit.ActorRef != m.ActorRef ||
			visit.SelectedEngine != m.SelectedEngine || visit.Adapter != m.Adapter || visit.LaunchNonce != "" ||
			m.Session != (executor.AffinitySession{}) || !executor.ValidLaunchNonce(m.LaunchNonce) {
			return ErrConflict
		}
		observed := *visit
		observed.LaunchNonce = m.LaunchNonce
		if !state.ValidFreshVisit(observed, c.Run.Placement) {
			return ErrConflict
		}
		*visit = observed
	case "prepare_terminal":
		termination := m.Termination
		if termination == nil || (termination.Kind != executor.TerminalReportFail && termination.Kind != executor.TerminalReportEscalate) || strings.TrimSpace(termination.Reason) == "" || len(termination.Reason) > executor.RunStateTerminationReasonLimit || !utf8.ValidString(termination.Reason) || len(termination.Message) > executor.FailureMessageLimit || !utf8.ValidString(termination.Message) {
			return ErrConflict
		}
		for _, prior := range state.StageVisits[:len(state.StageVisits)-1] {
			if prior.Status != "complete" {
				return ErrConflict
			}
		}
		copy := *termination
		visit.Termination = &copy
		visit.Status = "aborted"
	case "observe_session":
		if m.Session.Engine == "" || m.Session.SessionID == "" || (visit.ActorRef != "" && visit.ActorRef != m.Session.Principal) || (visit.SelectedEngine != "" && visit.SelectedEngine != m.Session.Engine) || visit.Mode == "satisfied" || visit.Mode == executor.FreshProcessMode {
			return ErrConflict
		}
		if visit.Session.SessionID != "" && visit.Session != m.Session {
			return ErrConflict
		}
		if prior, ok := state.AffinitySessions[visit.Anchor]; visit.Anchor != "" && ok && (prior.SessionID != m.Session.SessionID || prior.Engine != m.Session.Engine) {
			return ErrConflict
		}
		visit.Session = m.Session
		if visit.Anchor != "" {
			state.AffinitySessions[visit.Anchor] = m.Session
		}
	case "artifact_intent":
		// The exact sealed request of this in-flight visit, journaled before
		// it is sent; recovery evidence only, so the visit stays in flight.
		r, err := executor.ParseArtifactIntent(m.Output)
		b := r.Binding
		if err != nil || b.RunID != c.Run.RunID || b.Attempt != c.Run.Attempt || b.Generation != c.Run.Lease.Generation || b.TaskRef != c.Subject.TaskRef || b.WorkflowDigest != c.Workflow.SHA256 || b.Visit != m.Visit || b.Stage != visit.Stage || b.Actor != visit.ActorRef {
			return ErrConflict
		}
		visit.Output = m.Output
	case "complete_visit":
		if visit.Mode == executor.FreshProcessMode && !executor.ValidLaunchNonce(visit.LaunchNonce) {
			return ErrConflict
		}
		visit.Status = "complete"
		visit.Output = m.Output
	default:
		return ErrConflict
	}
	return nil
}
func save(ctx context.Context, conn *sql.Conn, state executor.RunState, revision uint64, insert bool) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	c := state.Context
	if insert {
		_, err = conn.ExecContext(ctx, `INSERT INTO run_states(run_id,schema_version,revision,scope_id,subject_owner,subject_store,task_ref,author_ref,workflow_name,workflow_version,workflow_sha256,state_json,updated_at) VALUES(?,1,?,?,?,?,NULLIF(?,''),?,?,?,?,?,?)`, state.RunID, state.Revision, c.ScopeID, c.Subject.Owner, c.Subject.Store, c.Subject.TaskRef, c.AuthorRef, c.Workflow.Name, c.Workflow.Version, c.Workflow.SHA256, raw, timefmt.Format(time.Now().UTC()))
		return err
	}
	result, err := conn.ExecContext(ctx, `UPDATE run_states SET revision=?,state_json=?,updated_at=? WHERE run_id=? AND revision=?`, state.Revision, raw, timefmt.Format(time.Now().UTC()), state.RunID, revision)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

var _ executor.RunStateStore = (*Writer)(nil)
