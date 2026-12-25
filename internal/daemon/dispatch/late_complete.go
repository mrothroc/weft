package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// RecoveryIssuer exposes only the public verification keys for a retained binding.
type RecoveryIssuer interface {
	ReferenceBootstrapForKey(context.Context, string, string) (wire.AdhocIssuerBootstrap, error)
}

// RecoveryOpener opens the selected provider's recovery surface for a retained issuer.
type RecoveryOpener func(ctx context.Context, source, owner string, inputs runtimepath.Inputs, issuer RecoveryIssuer) (taskcoord.Call, func() error, error)

type lateRead struct {
	open              RecoveryOpener
	inputs            runtimepath.Inputs
	source, store, id string
	prepared          *PreparedDispatch
	authority         *adhoclease.Store
	binding           string
}

// ReconcileLateComplete is a single bounded probe for an already published
// terminal. Inconclusive evidence leaves ordinary read and recovery available.
func ReconcileLateComplete(ctx context.Context, inputs runtimepath.Inputs, source, store, id string, open RecoveryOpener) error {
	return (lateRead{inputs: inputs, source: source, store: store, id: id, open: open}).run(ctx)
}

func (p *PreparedDispatch) reconcileReplay(ctx context.Context, id string) error {
	a := p.service.deps.Adhoc
	return (lateRead{inputs: a.RuntimeInputs, source: p.input.Root, store: p.storeRoot, id: id, prepared: p, open: a.OpenRecovery}).run(ctx)
}

var errLatePublication = errors.New("late complete outcome unavailable")

func (r lateRead) run(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := r.probe(probe)
	var restart interface{ DaemonRestartRequired() bool }
	if (errors.As(err, &restart) && restart.DaemonRestartRequired()) || errors.Is(err, errLatePublication) {
		return err
	}
	return ctx.Err()
}

func (r lateRead) eligible(dir *os.Root) *outcomeRecord {
	rec, err := readOutcomeRecord(dir, r.store, r.id)
	if err != nil || rec.State != "terminal" || rec.Source != r.source || rec.Attempt == 0 {
		return nil
	}
	for _, v := range []*RunTerminal{rec.Selection, rec.Terminal} {
		if v.Kind != executor.TerminalReportComplete || v.Provider != "unconfirmed" || v.Code != 8 || v.Outcome != "delivery_unconfirmed" {
			return nil
		}
	}
	return rec
}

func (r lateRead) probe(ctx context.Context) (err error) {
	layout, err := r.inputs.Layout()
	if err != nil {
		return err
	}
	dir, err := outcomeDirectory(layout, r.store, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	if r.eligible(dir) == nil {
		return nil
	}
	finish, err := maintenance.EnterHost(ctx, r.source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	key := outcomeKey(r.id)
	f, err := openOutcomeFile(dir, key+".lock")
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	unlock, err := maintenance.LockCoordinatorFile(ctx, dir, key+".lock")
	if err != nil {
		return err
	}
	defer unlock()
	rec := r.eligible(dir)
	if rec == nil {
		return nil
	}
	path := filepath.Join(r.store, ".weft", "daemon.db")
	cfg, err := admissionstore.New(path).ExistingAdhocConfig(ctx, layout, r.inputs)
	if err != nil {
		return err
	}
	task, err := r.frozenTask(ctx, cfg)
	if err != nil {
		return err
	}
	var l *adhoclease.LateComplete
	if r.authority != nil {
		l, err = r.authority.LateComplete(ctx, r.source, r.id, rec.Attempt)
	} else {
		a, e := adhoclease.OpenEffectAttachment(ctx, path, layout, cfg.IssuerDirectory)
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, a.Close()) }()
		l, err = a.LateComplete(ctx, r.source, r.id, rec.Attempt)
	}
	if err != nil {
		return err
	}
	scope := l.Scope()
	if task != scope.TaskRef || r.binding != "" && r.binding != l.BindingID() {
		return adhoclease.ErrConflict
	}
	if p := r.prepared; p != nil && (p.input.TaskID != task || p.storeID != scope.StoreID || p.service.deps.Adhoc.TaskOwner != scope.Audience) {
		return adhoclease.ErrConflict
	}
	call, closeSession, err := r.provider(ctx, l)
	if err != nil {
		return err
	}
	if closeSession != nil {
		defer func() { err = errors.Join(err, closeSession()) }()
	}
	if !l.Closed() {
		if call == nil {
			return adhoclease.ErrConflict
		}
		if err = verifyLateScope(ctx, call, scope); err != nil {
			return err
		}
	}
	return r.publish(ctx, layout, l, dir, rec, call)
}

// A fresh dispatch owns an attached provider. A standalone reader or replay
// can open only the selected owner's recovery surface for the pinned key.
func (r lateRead) provider(ctx context.Context, l *adhoclease.LateComplete) (taskcoord.Call, func() error, error) {
	if l.Closed() {
		return nil, nil, nil
	}
	if r.prepared != nil {
		if err := r.prepared.service.checkAdmissionBinding(); err != nil {
			return nil, nil, err
		}
	}
	if r.authority != nil {
		a := r.prepared.service.deps.Adhoc
		call := a.TaskCall
		if a.AuthorityCall != nil {
			call = a.AuthorityCall(r.authority, call, r.source)
		}
		return call, nil, nil
	}
	if r.open == nil {
		return nil, nil, wire.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
	}
	return r.open(ctx, r.source, l.Scope().Audience, r.inputs, l)
}

func (r lateRead) publish(ctx context.Context, layout runtimepath.Layout, l *adhoclease.LateComplete, dir *os.Root, rec *outcomeRecord, call taskcoord.Call) error {
	// A confirmed Complete may have advanced the journal even if release
	// timed out. Only refresh stale advice in that case, keeping exit 8.
	settlement := l.Settle(ctx, call)
	if settlement != nil {
		if !l.Progressed() {
			return settlement
		}
		row, e := l.Retained(ctx)
		if e != nil || row == nil {
			return settlement
		}
		for _, v := range []*RunTerminal{rec.Selection, rec.Terminal} {
			if v.Recovery == nil {
				v.Recovery = &AdhocRecovery{}
			}
			v.Recovery.BindingScan = ""
			v.Recovery.NextStep = v.Recovery.bindingAdvice(row, recoveryEnvironment(layout, r.inputs))
			if v.Recovery.hasWorkspace() {
				v.Recovery.NextStep += " " + workspaceListAdvice(layout, r.inputs, r.source)
			}
		}
	} else {
		for _, v := range []*RunTerminal{rec.Selection, rec.Terminal} {
			v.Provider = "confirmed"
			v.Code = 0
			v.Outcome = "completed"
			v.Diagnostic = nil
			if v.Recovery.hasWorkspace() {
				v.Recovery = &AdhocRecovery{Workspaces: v.Recovery.Workspaces, WorkspaceScan: v.Recovery.WorkspaceScan, NextStep: workspaceListAdvice(layout, r.inputs, r.source)}
			} else {
				v.Recovery = nil
			}
		}
	}
	if !rec.valid() {
		return errLatePublication
	}
	w := outcomeWriter{dir: dir, key: outcomeKey(r.id), record: *rec}
	if err := w.save(); err != nil {
		return errors.Join(errLatePublication, err)
	}
	return settlement
}

func verifyLateScope(ctx context.Context, call taskcoord.Call, s wire.AdhocEffectScope) error {
	raw, err := call(ctx, wire.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		return err
	}
	c, err := wire.DecodeAdhocContractResult(raw)
	if err != nil || c.AdhocAttachmentScope != s.Attachment() {
		return adhoclease.ErrConflict
	}
	req := wire.AdhocScopeParams{Version: 2, TaskRef: s.TaskRef, ExpectedScope: s.Attachment()}
	raw, err = json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err = call(ctx, wire.MethodTaskAdhocScope, raw)
	if err != nil {
		return err
	}
	res, err := wire.DecodeAdhocScopeResult(raw, req)
	if err != nil || res.AdhocEffectScope != s {
		return adhoclease.ErrConflict
	}
	return nil
}

// The terminal classification takes precedence over joined failures. Preserve
// an independent failure even when the provider later proves delivery.
// A settling grant can itself deny the post-report disposition update.
func onlyCompleteFailure(err error, binding string) bool {
	switch e := err.(type) {
	case nil:
		return true
	case interface{ Unwrap() []error }:
		for _, cause := range e.Unwrap() {
			if !onlyCompleteFailure(cause, binding) {
				return false
			}
		}
		return true
	case *executor.SinkDeliveryError:
		return onlyCompleteFailure(e.Err, binding)
	case *executor.TerminalReportError:
		var retained *taskcoord.TaskBindingRecoveryError
		return e.Report == executor.TerminalReportComplete && errors.As(e.Err, &retained) && retained.BindingID == binding
	case *executor.GateEvaluationRecoveryError:
		return errors.Is(e.Err, adhoclease.ErrConflict)
	default:
		return false
	}
}

func (r lateRead) frozenTask(ctx context.Context, cfg adhoclease.Config) (string, error) {
	reader, err := adhoclease.OpenExistingIssuer(ctx, cfg)
	if err != nil {
		return "", err
	}
	var task string
	err = reader.InspectRun(ctx, func(ctx context.Context, tx *sql.Tx) error {
		a, found, e := admissionstore.InspectRun(ctx, tx, r.id)
		if e != nil {
			return e
		}
		if !found || a.Run.Placement != "adhoc" {
			return adhoclease.ErrConflict
		}
		in, _, _, e := readFrozenRun(a)
		if e != nil {
			return e
		}
		if in.StageRange != nil || in.Root != r.source {
			return adhoclease.ErrConflict
		}
		task = in.TaskID
		return nil
	})
	return task, errors.Join(err, reader.Close())

}
