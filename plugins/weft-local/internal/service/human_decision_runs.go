package service

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/escalationoutbox"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

// RunOwner is fixed at composition. Only List may drain pending delivery.
type RunOwner struct {
	Root   string
	Native bool
	Inbox  interface {
		ListAllEscalationsLimited(context.Context, int) ([]*escalation.Escalation, error)
	}
	Pending     func(context.Context, string) ([]*escalation.Escalation, error)
	Gate        func(context.Context, string, string, string, int) error
	Tasks       *TaskService
	Budget      func(context.Context) (context.Context, context.CancelFunc)
	Participant RunParticipant
}

// VerifiedRun contains no answer text. Metadata comes only from the immutable producer.
type VerifiedRun struct {
	RequestID, Root, ProjectID, SubjectKind, TaskID, RunID, EscalationID, PauseID, Fingerprint, Generation, State string
	Metadata                                                                                                      map[string]string
	Options                                                                                                       []model.HumanDecisionOption
}

type RunOutcome string

const (
	RunFresh     RunOutcome = "fresh"
	RunRecovered RunOutcome = "recovered"
	RunReplay    RunOutcome = "replay"
)

type RunIntent struct {
	Token, RequestID, Fingerprint, TaskID, Generation, Actor string
}
type RunFinal struct {
	RunIntent
	Outcome                           RunOutcome
	TaskStamp, Claim, AnswerReference string
}

// Participants may stage local evidence only. Both calls borrow the writer.
// An identical replay performs no callback and cannot dispatch anything.
type RunParticipant interface {
	Prepared(context.Context, storage.Store, RunIntent) error
	Finalized(context.Context, storage.Store, RunFinal) error
}

type frozenRun struct {
	RunIntent
	Answer     model.DecisionAnswerReceipt
	Rendered   string
	SourceHash string
}

type runDecision struct {
	request  model.HumanDecisionRequest
	binding  storage.RunBinding
	source   *escalation.Escalation
	verified VerifiedRun
}

type RecoveryRequired struct {
	ID    string
	Cause error
}

func (e *RecoveryRequired) Error() string { return "decision recovery required: " + e.ID }
func (e *RecoveryRequired) Unwrap() error { return e.Cause }

func (o RunOwner) Scope(ctx context.Context) (context.Context, context.CancelFunc) {
	if o.Budget != nil {
		return o.Budget(ctx)
	}
	return ctx, func() {}
}
func (o RunOwner) sources(ctx context.Context) ([]*escalation.Escalation, error) {
	if o.Inbox == nil {
		return nil, nil
	}
	rows, err := o.Inbox.ListAllEscalationsLimited(ctx, 0)
	if err != nil {
		return nil, fmt.Errorf("read run decisions: %w", err)
	}
	return o.checkSources(rows)
}
func (o RunOwner) checkSources(rows []*escalation.Escalation) ([]*escalation.Escalation, error) {
	seen := map[string]bool{}
	for _, e := range rows {
		if key := e.Metadata[storage.EscalationPauseIDKey]; key != "" && !o.Native {
			if seen[key] {
				return nil, fmt.Errorf("duplicate delivered pause: %w", model.ErrConflict)
			}
			seen[key] = true
		}
	}
	return rows, nil
}
func sourceHash(e *escalation.Escalation) string {
	copy := *e
	copy.Answer, copy.ResolvedBy, copy.ResolvedAt = "", "", nil
	raw, _ := json.Marshal(copy)
	return storage.DecisionFingerprint(raw)
}
func runOptions(e *escalation.Escalation, bound bool) []model.HumanDecisionOption {
	effect := "recorded"
	if bound {
		effect = "redirected"
	}
	var opts []model.HumanDecisionOption
	for i, label := range e.Options {
		if strings.TrimSpace(label) != "" {
			opts = append(opts, model.HumanDecisionOption{Key: fmt.Sprintf("choice_%d", i+1), Label: label, Effect: effect})
		}
	}
	if len(opts) == 0 {
		opts = append(opts, model.HumanDecisionOption{Key: "handoff", Label: "Hand off to operator", Effect: effect})
	}
	return append(opts, model.HumanDecisionOption{Key: "record", Label: "Record text only", Effect: "recorded"})
}

func sameDatabase(path, expected string) bool {
	a, err := os.Stat(path)
	if err != nil {
		return false
	}
	b, err := os.Stat(expected)
	return err == nil && os.SameFile(a, b)
}

func (o RunOwner) project(ctx context.Context, tx storage.Store, e *escalation.Escalation) (*runDecision, error) {
	port, ok := tx.(storage.RunDecisionTx)
	if !ok {
		return nil, model.ErrServiceUnavailable
	}
	kind := "inbox"
	if o.Native {
		kind = "native"
	}
	id := storage.RunRequestID(kind, e.ID)
	var bound *storage.RunBinding
	var err error
	if pause := e.Metadata[storage.EscalationPauseIDKey]; pause != "" && !o.Native {
		key := storage.RunRequestID("pause", pause)
		bound, err = port.RunBinding(ctx, key)
		if err != nil {
			return nil, err
		}
		if bound != nil {
			id = key
			p := bound.Intent
			if p == nil || p.ProjectRoot != bound.Root || p.TaskID != e.TaskID || p.PauseID != pause || storage.DecisionFingerprint(p.EventJSON) != bound.Fingerprint {
				return nil, model.ErrConflict
			}
			want, err := escalationoutbox.Record(*p)
			if err != nil {
				return nil, err
			}
			want.ID, want.CreatedAt = e.ID, e.CreatedAt
			if sourceHash(want) != sourceHash(e) {
				return nil, model.ErrConflict
			}
		}
	}
	if bound == nil {
		if !o.Native {
			path, err := port.RunDatabase(ctx)
			if err != nil {
				return nil, err
			}
			if !sameDatabase(path, filepath.Join(o.Root, storepaths.DirName, "sdlc.db")) {
				return nil, model.ErrNotFound
			}
		}
		bound, err = port.RunBinding(ctx, id)
		if err != nil {
			return nil, err
		}
	}
	// A pool worker freezes its registration spelling in both records.
	// Compare that label to the canonical owner only after checking the pair.
	if bound != nil && (storage.QueueSessionRoot(o.Root, bound.Root) != o.Root || bound.Task != e.TaskID || bound.Escalation != "" && bound.Escalation != e.ID || bound.Intent == nil && bound.Fingerprint != sourceHash(e)) {
		return nil, model.ErrConflict
	}
	task, err := tx.GetTask(ctx, e.TaskID)
	if err != nil {
		return nil, err
	}
	b := bound
	if b == nil {
		b = &storage.RunBinding{Root: o.Root, Source: id, Task: e.TaskID, Project: task.ProjectID, Fingerprint: sourceHash(e)}
	}
	if b.Project != task.ProjectID {
		return nil, model.ErrConflict
	}
	created := timefmt.Format(e.CreatedAt)
	r := model.HumanDecisionRequest{ID: id, Version: hd.Version, ProjectID: b.Project, TaskID: e.TaskID, EscalationID: e.ID, SubjectKind: "run", Question: e.Question, Options: runOptions(e, b.Intent != nil), RequestedBy: cmp.Or(e.ExecutorName, "runner"), State: "pending", CreatedAt: created, UpdatedAt: created}
	v := VerifiedRun{RequestID: id, Root: o.Root, ProjectID: b.Project, SubjectKind: "run", TaskID: e.TaskID, EscalationID: e.ID, Fingerprint: b.Fingerprint, Generation: b.Parked, Options: slices.Clone(r.Options)}
	if b.Intent != nil {
		v.PauseID = b.Source
		v.Metadata = maps.Clone(e.Metadata)
		// Only a stored binding carries an intent, so bound is non-nil here.
		r.RunID = bound.RunID
		v.RunID = bound.RunID
	}
	switch {
	case b.Receipt != nil:
		r = *b.Receipt
	case b.Prepared != "":
		r.RecoveryRequired = e.ResolvedAt != nil
	case e.ResolvedAt != nil:
		r.Legacy = true
		r.State = "answered"
		r.UpdatedAt = timefmt.Format(*e.ResolvedAt)
		r.LegacyResolution = &model.LegacyResolution{Answer: e.Answer, ResolvedBy: e.ResolvedBy, ResolvedAt: r.UpdatedAt}
	}
	v.State = r.State
	if r.RecoveryRequired {
		v.State = "recovery_required"
	}
	return &runDecision{request: r, binding: *b, source: e, verified: v}, nil
}

func (o RunOwner) find(ctx context.Context, tx storage.Store, rows []*escalation.Escalation, id, alias string) (*runDecision, error) {
	for _, e := range rows {
		if alias != "" {
			if e.ID != alias {
				continue
			}
		} else if id != storage.RunRequestID("inbox", e.ID) && id != storage.RunRequestID("native", e.ID) && id != storage.RunRequestID("pause", e.Metadata[storage.EscalationPauseIDKey]) {
			continue
		}
		d, err := o.project(ctx, tx, e)
		if err != nil {
			return nil, err
		}
		if alias != "" || d.request.ID == id {
			return d, nil
		}
	}
	return nil, model.ErrNotFound
}

func (s HumanDecisions) snapshot(ctx context.Context, id string) (*runDecision, error) {
	ctx, cancel := s.Runs.Scope(ctx)
	defer cancel()
	rows, err := s.Runs.sources(ctx)
	if err != nil {
		return nil, err
	}
	var d *runDecision
	err = storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		if storeinit.IsEmptyReadStore(tx) {
			return model.ErrNotFound
		}
		var e error
		d, e = s.Runs.find(ctx, tx, rows, id, "")
		return e
	})
	return d, err
}

// LookupRun is a passive lookup within this service's fixed owner and project.
func (s HumanDecisions) LookupRun(ctx context.Context, project, id string) (VerifiedRun, error) {
	d, err := s.snapshot(ctx, id)
	if err != nil {
		return VerifiedRun{}, err
	}
	if project == "" || project != d.verified.ProjectID {
		return VerifiedRun{}, model.ErrNotFound
	}
	return d.verified, nil
}

func (s HumanDecisions) listRuns(ctx context.Context, f storage.HumanDecisionFilter) ([]model.HumanDecisionRequest, error) {
	o := s.Runs
	var sources []*escalation.Escalation
	var err error
	if o.Pending != nil {
		sources, err = o.Pending(ctx, f.TaskID)
		if err != nil {
			return nil, fmt.Errorf("deliver run decisions: %w", err)
		}
	}
	// Pending reads normally need only the delivery result. A prepared
	// writer can outlive the pending daemon row, so include its history.
	history := f.State != "pending" || o.Pending == nil
	if !history && !o.Native {
		err = storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
			if storeinit.IsEmptyReadStore(tx) {
				return nil
			}
			port, ok := tx.(storage.RunDecisionTx)
			if !ok {
				return model.ErrServiceUnavailable
			}
			var e error
			history, e = port.HasPreparedRun(ctx, o.Root)
			return e
		})
		if err != nil {
			return nil, err
		}
	}
	if history {
		sources, err = o.sources(ctx)
	} else {
		sources, err = o.checkSources(sources)
	}
	if err != nil {
		return nil, err
	}
	var rows []model.HumanDecisionRequest
	err = storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		if storeinit.IsEmptyReadStore(tx) {
			return nil
		}
		if f.Subject != "run" {
			port, err := decisionPort(tx)
			if err != nil {
				return err
			}
			page := f
			page.Offset = 0
			if f.Offset < 0 || f.Limit < 0 || f.Offset+f.Limit < 0 {
				return model.ErrInvalid
			}
			page.Limit = f.Offset + f.Limit
			rows, err = port.ListHumanDecisions(ctx, page)
			if err != nil {
				return err
			}
		}
		for _, e := range sources {
			if f.TaskID != "" && e.TaskID != f.TaskID {
				continue
			}
			d, err := o.project(ctx, tx, e)
			if errors.Is(err, model.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			r := d.request
			if (f.ProjectIDs == nil || slices.Contains(f.ProjectIDs, r.ProjectID)) && (f.State == "all" || f.State == r.State) {
				rows = append(rows, r)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(rows, func(a, b model.HumanDecisionRequest) int {
		if c := cmp.Compare(a.CreatedAt, b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if f.Offset < 0 || f.Limit < 0 {
		return nil, model.ErrInvalid
	}
	rows = rows[min(f.Offset, len(rows)):]
	return rows[:min(f.Limit, len(rows))], nil
}

// The existing resolver sees only this staged occurrence. Its record-only
// branch has no lifecycle target. The external record retains the real task.
type stagedResolution struct{ row escalation.Escalation }

func (s *stagedResolution) GetEscalation(_ context.Context, id string) (*escalation.Escalation, error) {
	if s.row.ID != id {
		return nil, escalation.ErrNotFound
	}
	return &s.row, nil
}
func (s *stagedResolution) ResolveEscalation(ctx context.Context, id, text, actor string) (*escalation.Escalation, error) {
	r, err := s.GetEscalation(ctx, id)
	if err != nil {
		return nil, err
	}
	r.Answer, r.ResolvedBy = text, actor
	return r, nil
}

func (o RunOwner) resolve(ctx context.Context, tx storage.Store, d *runDecision, i frozenRun) error {
	sink := &stagedResolution{row: *d.source}
	if i.Answer.Effect == "recorded" {
		sink.row.TaskID = ""
	}
	c := o.Tasks.InTransaction(tx).SharedHandlerCollaborators()
	h := sharedtasks.New(sharedtasks.LocalDeps{TaskStore: c.Tasks, LifecycleStore: c.Lifecycle, StatusLogStore: c.StatusLog, WorkLogStore: c.WorkLog, ImplementationEntryCheck: c.ImplementationEntryCheck, EscalationStore: sink})
	result, err := h.ResolveEscalation(ctx, d.source.ID, i.Rendered, shared.Actor{AgentID: i.Actor})
	if err != nil {
		return err
	}
	return result.ReopenError
}

func (o RunOwner) guard(ctx context.Context, tx storage.Store, d *runDecision, i frozenRun) error {
	if i.SourceHash != sourceHash(d.source) || i.Fingerprint != d.binding.Fingerprint || i.Generation != d.binding.Parked || i.TaskID != d.request.TaskID {
		return model.ErrConflict
	}
	if err := tx.(storage.RunDecisionTx).GuardRun(ctx, i.TaskID, d.source.ID); err != nil {
		return err
	}
	if i.Answer.Effect == "redirected" {
		task, err := tx.GetTask(ctx, i.TaskID)
		if err != nil {
			return err
		}
		if task.Status != model.TaskStatusEscalated || timefmt.Format(task.UpdatedAt) != i.Generation {
			return model.ErrConflict
		}
	}
	return nil
}

func (o RunOwner) freeze(ctx context.Context, d *runDecision, a model.DecisionAnswerReceipt) (frozenRun, error) {
	var i frozenRun
	r := d.request
	idx := slices.IndexFunc(r.Options, func(opt model.HumanDecisionOption) bool { return opt.Key == a.Option })
	if idx < 0 || a.Option == "record" && strings.TrimSpace(a.Note) == "" {
		return i, model.ErrInvalid
	}
	opt := r.Options[idx]
	text := opt.Label
	index := -1
	if a.Option == "record" {
		text = a.Note
	} else {
		if a.Note != "" {
			text += "\n" + a.Note
		}
		for n := range d.source.Options {
			if fmt.Sprintf("choice_%d", n+1) == a.Option {
				index = n
				break
			}
		}
	}
	if err := o.Gate(ctx, r.EscalationID, text, a.Actor, index); err != nil {
		return i, err
	}
	token, err := model.GenerateID()
	if err != nil {
		return i, err
	}
	a.RequestID, a.Effect, a.DecidedAt = r.ID, opt.Effect, max(timefmt.Format(time.Now()), r.CreatedAt)
	i.RunIntent = RunIntent{Token: token, RequestID: r.ID, Fingerprint: d.binding.Fingerprint, TaskID: r.TaskID, Generation: d.binding.Parked, Actor: a.Actor}
	i.Rendered, i.Answer, i.SourceHash = text, a, sourceHash(d.source)
	return i, nil
}

func sameAnswer(a, b model.DecisionAnswerReceipt) bool {
	return a.Option == b.Option && a.Note == b.Note && a.Actor == b.Actor && a.DecidedBy == b.DecidedBy
}
func conflictRun(r model.HumanDecisionRequest) error {
	return &model.DecisionAnswerConflict{RequestID: r.ID, State: r.State}
}

func (o RunOwner) daemon(ctx context.Context) (escalation.AtomicResolver, string, error) {
	resolver, ok := o.Inbox.(escalation.AtomicResolver)
	if !ok {
		return nil, "", model.ErrServiceUnavailable
	}
	path, err := resolver.DatabasePath(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("open decision owner: %w", err)
	}
	if o.Root != "" && !sameDatabase(path, filepath.Join(o.Root, storepaths.DirName, storepaths.DaemonDBFileName)) {
		return nil, "", model.ErrServiceUnavailable
	}
	return resolver, path, nil
}

func settleDaemon(ctx context.Context, resolver escalation.AtomicResolver, path string, e *escalation.Escalation, text, actor string) (*escalation.Escalation, error) {
	return resolver.ResolveEscalationAndAcknowledge(ctx, e.ID, text, actor, func(ctx context.Context, tx *sql.Tx) error {
		var n int
		var name, actual string
		if err := tx.QueryRowContext(ctx, "PRAGMA database_list").Scan(&n, &name, &actual); err != nil {
			return err
		}
		if name != "main" || !sameDatabase(path, actual) {
			return model.ErrServiceUnavailable
		}
		return ctx.Err()
	})
}

type RunResult struct {
	Request *model.HumanDecisionRequest
	Source  *escalation.Escalation
	Outcome RunOutcome
}

// AnswerLegacy translates free text exactly once, without guessing a key.
func (s HumanDecisions) AnswerLegacy(ctx context.Context, id, note string) (*escalation.Escalation, error) {
	out, err := s.answerRun(ctx, id, model.DecisionAnswerReceipt{Option: "record", Note: note, Actor: humanActor, DecidedBy: model.DecidedByHuman})
	return out.Source, err
}

func (s HumanDecisions) answerRun(ctx context.Context, alias string, a model.DecisionAnswerReceipt) (RunResult, error) {
	o := s.Runs
	ctx, cancel := o.Scope(ctx)
	defer cancel()
	if alias != "" && strings.TrimSpace(a.Note) == "" {
		return RunResult{}, o.Gate(ctx, alias, a.Note, a.Actor, -1)
	}
	rows, err := o.sources(ctx)
	if err != nil {
		return RunResult{}, err
	}
	var source *escalation.Escalation
	for _, e := range rows {
		if alias != "" && e.ID == alias || alias == "" && (a.RequestID == storage.RunRequestID("inbox", e.ID) || a.RequestID == storage.RunRequestID("native", e.ID) || a.RequestID == storage.RunRequestID("pause", e.Metadata[storage.EscalationPauseIDKey])) {
			source = e
			break
		}
	}
	if source == nil {
		return RunResult{}, model.ErrNotFound
	}
	settlement := runSettlement{owner: o, source: source, alias: alias, command: a}
	if !o.Native {
		settlement.resolver, settlement.path, err = o.daemon(ctx)
		if err != nil {
			return RunResult{}, err
		}
	}
	// Never create an SDLC store just to resolve an orphaned legacy row.
	var d *runDecision
	err = storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		if storeinit.IsEmptyReadStore(tx) {
			return model.ErrNotFound
		}
		var e error
		d, e = o.find(ctx, tx, rows, a.RequestID, alias)
		return e
	})
	// An absent or canonically-elsewhere SDLC store holds no run binding, so
	// the legacy escalation resolves through the daemon store alone.
	var absent *storeinit.AbsentReadRefusal
	if errors.As(err, &absent) {
		err = model.ErrNotFound
	}
	var selection *storepaths.ExpectedStoreRefusal
	if errors.As(err, &selection) {
		err = model.ErrNotFound
	}
	if errors.Is(err, model.ErrNotFound) && alias != "" && !o.Native {
		// An unrelated --db must never turn a bound producer into an orphan
		// and bypass its prepared answer in the canonical owner.
		if source.Metadata[storage.EscalationPauseIDKey] != "" && o.Root != "" {
			if _, statErr := os.Stat(filepath.Join(o.Root, storepaths.DirName, "sdlc.db")); !errors.Is(statErr, os.ErrNotExist) {
				return RunResult{}, model.ErrServiceUnavailable
			}
		}
		if err = o.Gate(ctx, alias, a.Note, a.Actor, -1); err != nil {
			return RunResult{}, err
		}
		saved, err := settleDaemon(ctx, settlement.resolver, settlement.path, source, a.Note, a.Actor)
		if errors.Is(err, escalation.ErrResolutionConflict) {
			err = conflictRun(model.HumanDecisionRequest{ID: storage.RunRequestID("inbox", alias), State: "answered"})
		}
		return RunResult{Source: saved}, err
	}
	if err != nil {
		return RunResult{}, err
	}
	settlement.command.RequestID = d.request.ID
	return settlement.commit(ctx, s.Store)
}

type runSettlement struct {
	owner         RunOwner
	source        *escalation.Escalation
	alias, path   string
	resolver      escalation.AtomicResolver
	command       model.DecisionAnswerReceipt
	intent        frozenRun
	prepared      string
	result        RunResult
	attempted     bool
	finalAdmitted bool
}

func (x *runSettlement) current(ctx context.Context, tx storage.Store) (*runDecision, error) {
	var e *escalation.Escalation
	if x.owner.Native {
		var err error
		e, err = tx.(storage.RunDecisionTx).NativeRun(ctx, x.source.ID, nil)
		if err != nil {
			return nil, err
		}
	} else {
		rows, err := x.owner.sources(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.ID == x.source.ID {
				e = row
				break
			}
		}
	}
	if e == nil || sourceHash(e) != sourceHash(x.source) {
		return nil, model.ErrConflict
	}
	d, err := x.owner.project(ctx, tx, e)
	if err != nil {
		return nil, err
	}
	if d.request.ID != x.command.RequestID {
		return nil, model.ErrConflict
	}
	return d, nil
}

func (x *runSettlement) replay(d *runDecision) error {
	r := d.request
	if r.Answer != nil && sameAnswer(*r.Answer, x.command) || r.Legacy && x.alias != "" && d.source.Answer == x.command.Note && d.source.ResolvedBy == x.command.Actor {
		x.result = RunResult{Request: &r, Source: d.source, Outcome: RunReplay}
		return nil
	}
	return conflictRun(r)
}

func (x *runSettlement) prepare(ctx context.Context, tx storage.Store) error {
	d, err := x.current(ctx, tx)
	if err != nil {
		return err
	}
	if d.request.State == "answered" {
		return x.replay(d)
	}
	if d.binding.Prepared != "" {
		x.prepared = d.binding.Prepared
		if err = json.Unmarshal([]byte(x.prepared), &x.intent); err != nil {
			return &RecoveryRequired{d.request.ID, err}
		}
		if !sameAnswer(x.intent.Answer, x.command) {
			return conflictRun(d.request)
		}
		if x.intent.Actor != x.command.Actor || x.intent.Answer.RequestID != x.command.RequestID || x.intent.SourceHash != sourceHash(d.source) {
			return &RecoveryRequired{d.request.ID, model.ErrConflict}
		}
		x.result.Outcome = RunRecovered
		return nil
	}
	x.intent, err = x.owner.freeze(ctx, d, x.command)
	if err != nil {
		return err
	}
	if err = x.owner.guard(ctx, tx, d, x.intent); err != nil {
		return err
	}
	raw, err := json.Marshal(x.intent)
	if err != nil {
		return err
	}
	x.prepared = string(raw)
	d.binding.Prepared = x.prepared
	if err = tx.(storage.RunDecisionTx).PrepareRun(ctx, &d.request, d.binding); err != nil {
		return err
	}
	if p := x.owner.Participant; p != nil {
		if err = p.Prepared(ctx, tx, x.intent.RunIntent); err != nil {
			return err
		}
	}
	x.result.Outcome = RunFresh
	if x.owner.Native {
		return x.finalize(ctx, tx)
	}
	return nil
}

func (x *runSettlement) finalize(ctx context.Context, tx storage.Store) error {
	d, err := x.current(ctx, tx)
	if err != nil {
		return err
	}
	if d.request.State == "answered" {
		return x.replay(d)
	}
	i := x.intent
	if d.binding.Prepared != x.prepared || i.RequestID != d.request.ID || i.Token == "" {
		return model.ErrConflict
	}
	if d.source.ResolvedAt != nil && (d.source.Answer != i.Rendered || d.source.ResolvedBy != i.Actor) {
		return model.ErrConflict
	}
	x.finalAdmitted = true
	if err = x.owner.guard(ctx, tx, d, i); err != nil {
		return err
	}
	if err = x.owner.resolve(ctx, tx, d, i); err != nil {
		return err
	}
	r := d.request
	a := i.Answer
	if err = recordHumanAnswer(ctx, tx, &r, &a); err != nil {
		return err
	}
	r.Answer, r.State, r.UpdatedAt, r.RecoveryRequired = &a, "answered", a.DecidedAt, false
	port := tx.(storage.RunDecisionTx)
	if err = port.SettleRun(ctx, &r, x.prepared); err != nil {
		return err
	}
	if p := x.owner.Participant; p != nil {
		task, err := tx.GetTask(ctx, r.TaskID)
		if err != nil {
			return err
		}
		final := RunFinal{RunIntent: i.RunIntent, Outcome: x.result.Outcome, TaskStamp: timefmt.Format(task.UpdatedAt), Claim: task.ClaimedBy, AnswerReference: storage.DecisionFingerprint([]byte(i.Rendered))}
		if err = p.Finalized(ctx, tx, final); err != nil {
			return err
		}
	}
	x.attempted = true
	var saved *escalation.Escalation
	if x.owner.Native {
		saved, err = port.NativeRun(ctx, r.EscalationID, &escalation.Escalation{Answer: i.Rendered, ResolvedBy: i.Actor})
	} else {
		saved, err = settleDaemon(ctx, x.resolver, x.path, d.source, i.Rendered, i.Actor)
	}
	if err != nil {
		return err
	}
	if saved.ResolvedAt == nil || sourceHash(saved) != i.SourceHash {
		return model.ErrConflict
	}
	if err = port.BindResolution(ctx, r.ID, timefmt.Format(*saved.ResolvedAt)); err != nil {
		return err
	}
	stored, err := port.RunBinding(ctx, r.ID)
	if err != nil {
		return err
	}
	if stored == nil || stored.Receipt == nil {
		return model.ErrConflict
	}
	x.result.Request, x.result.Source = stored.Receipt, saved
	return nil
}

func (x *runSettlement) commit(ctx context.Context, store storage.TxStore) (RunResult, error) {
	err := store.WithTx(ctx, func(tx storage.Store) error { return x.prepare(ctx, tx) })
	if err != nil {
		return RunResult{}, err
	}
	if x.owner.Native || x.result.Outcome == RunReplay {
		return x.result, nil
	}
	err = store.WithTx(ctx, func(tx storage.Store) error { return x.finalize(ctx, tx) })
	if err == nil {
		return x.result, nil
	}
	// Only discard a refused, pre-effect intent after rechecking both owners
	// under the writer. Any ambiguous result retains the exact retry token.
	if x.finalAdmitted && !x.attempted && ctx.Err() == nil {
		clearErr := store.WithTx(ctx, func(tx storage.Store) error {
			d, e := x.current(ctx, tx)
			if e != nil {
				return e
			}
			if d.source.ResolvedAt != nil || d.binding.Prepared != x.prepared {
				return model.ErrConflict
			}
			return tx.(storage.RunDecisionTx).ReleaseRun(ctx, d.request.ID, x.prepared)
		})
		if clearErr == nil {
			return RunResult{}, err
		}
	}
	return RunResult{}, &RecoveryRequired{x.command.RequestID, err}
}
