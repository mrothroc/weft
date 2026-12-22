package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/landqueue/ingress"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const outcomeLimit = 1 << 20

// RunTerminal is a public display projection. It carries no execution authority
// and cannot establish delivery for any consumer of a finalizer receipt.
type RunTerminal struct {
	EnqueueResult
	Outcome           string                        `json:"outcome"`
	Code              int                           `json:"exit_code"`
	Provider          string                        `json:"provider_terminal"`
	Kind              executor.TerminalReportKind   `json:"report_kind"`
	CodeReviewStatus  string                        `json:"code_review_status,omitempty"`
	Diagnostic        *AdhocDiagnostic              `json:"diagnostic,omitempty"`
	Recovery          *AdhocRecovery                `json:"recovery,omitempty"`
	BindingSettlement *adhoclease.BindingSettlement `json:"binding_settlement,omitempty"`
	Dropped           int64                         `json:"dropped_live_events,omitempty"`
}

// TerminalView captures only fields printed on the outcome line. The caller
// supplies the classification after accounting for any presentation failure.
func (out DispatchOutcome) TerminalView(outcome string, code int, err error) RunTerminal {
	v := RunTerminal{Outcome: outcome, Code: code, Provider: "none", CodeReviewStatus: out.CodeReviewStatus(), Diagnostic: DiagnoseAdhoc(out, err), Recovery: out.Recovery, BindingSettlement: out.BindingSettlement}
	if out.Observation != nil {
		t := out.Observation.Terminal
		v.Kind = t.Kind
		if t.Confirmed {
			v.Provider = "confirmed"
		} else if t.Attempted {
			v.Provider = "unconfirmed"
		}
	}
	v.EnqueueResult = out.EnqueueResult
	if v.Enqueue == "failed" {
		v.RunExitCode = &code
		v.Code = 9
	}
	return v
}

type outcomeRecord struct {
	Candidate   *ingress.Candidate `json:"candidate,omitempty"`
	AutoEnqueue bool               `json:"auto_enqueue,omitempty"`
	Version     int                `json:"version"`
	Store       string             `json:"store_root"`
	Source      string             `json:"source_root"`
	ID          string             `json:"run_id"`
	Attempt     uint64             `json:"attempt,omitempty"`
	State       string             `json:"state"`
	Selection   *RunTerminal       `json:"selection,omitempty"`
	Terminal    *RunTerminal       `json:"terminal,omitempty"`
}

func outcomeKey(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

// The effective runtime can serve many unrelated project and keyed ad hoc stores.
func outcomeDirectory(layout runtimepath.Layout, store string, create bool) (*os.Root, error) {
	dir, err := layout.OpenPhysicalRoot()
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"run-outcomes", outcomeKey(store)} {
		if create {
			if err = runtimepath.EnsurePrivateChild(dir, name); err == nil {
				err = syncOutcomeDirectory(dir)
			}
			if err != nil {
				_ = dir.Close()
				return nil, err
			}
		}
		info, err := dir.Lstat(name)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			_ = dir.Close()
			return nil, errors.Join(errors.New("invalid outcome directory"), err)
		}
		child, err := dir.OpenRoot(name)
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
		opened, err := child.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			_ = child.Close()
			return nil, errors.Join(errors.New("outcome directory replaced"), err)
		}
		dir = child
	}
	return dir, nil
}

type outcomeWriter struct {
	layout     runtimepath.Layout
	delivery   *delivery
	dir        *os.Root
	key        string
	record     outcomeRecord
	unlock     func()
	finish     func() error
	once       sync.Once
	publishErr error
}

func (p *PreparedDispatch) beginOutcome(ctx context.Context, id string) (*outcomeWriter, error) {
	inputs := p.service.deps.Adhoc.RuntimeInputs
	layout, err := inputs.Layout()
	if err != nil {
		return nil, err
	}
	dir, err := outcomeDirectory(layout, p.storeRoot, true)
	if err != nil {
		return nil, err
	}
	w := &outcomeWriter{layout: layout, dir: dir, key: outcomeKey(id), record: outcomeRecord{Version: 1, Store: p.storeRoot, Source: p.input.Root, ID: id, State: "running"}}
	lockCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	w.unlock, err = maintenance.LockCoordinatorFile(lockCtx, dir, w.key+".lock")
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	if _, err = dir.Lstat(w.key + ".json"); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = ErrDispatchReplay
		}
		return nil, errors.Join(err, w.close())
	}
	if p.input.Foreground {
		// The CLI publishes after Service.Dispatch has finalized its session.
		// Join that same lifetime until the last foreground write.
		_, w.finish, err = maintenance.StartHost(ctx, p.input.Root, "run-outcome", inputs)
		if err != nil {
			return nil, errors.Join(err, w.close())
		}
	}
	if err = w.save(); err != nil {
		return nil, errors.Join(err, w.close())
	}
	return w, nil
}

func (w *outcomeWriter) close() error {
	w.unlock()
	err := w.dir.Close()
	if w.finish != nil {
		err = errors.Join(err, w.finish())
	}
	return err
}

func (w *outcomeWriter) save() error {
	raw, err := json.Marshal(w.record)
	if err != nil {
		return err
	}
	if len(raw) > outcomeLimit {
		return errors.New("run outcome exceeds size limit")
	}
	tmp := ".outcome-" + uuid.NewString()
	file, err := w.dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = w.dir.Remove(tmp) }()
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = w.dir.Rename(tmp, w.key+".json"); err != nil {
		return err
	}
	return syncOutcomeDirectory(w.dir)
}

func syncOutcomeDirectory(dir *os.Root) error {
	parent, err := dir.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(parent.Sync(), parent.Close())
}

// selectOutcome runs after the authority and task cleanup defers. Keep the
// selection separate from the terminal display, which can include CLI errors.
func (w *outcomeWriter) selectOutcome(ctx context.Context, out *DispatchOutcome, runErr error) error {
	outcome, code := ClassifyOutcome(*out, runErr)
	view := out.TerminalView(outcome, code, runErr)
	w.record.State = "deciding"
	w.record.Selection = &view
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	enqueue := w.selectIngress(ctx, out)
	w.delivery = nil // The foreground publisher never needs the grant.
	if err := w.save(); err != nil {
		return errors.Join(err, w.close())
	}
	if enqueue != nil {
		enqueue()
	}
	if w.finish == nil {
		return w.publish(out.TerminalView(outcome, code, runErr))
	}
	out.publisher = w
	return nil
}

func (w *outcomeWriter) publish(view RunTerminal) error {
	w.once.Do(func() {
		w.record.State = "terminal"
		w.record.Terminal = &view
		w.publishErr = errors.Join(w.save(), w.close())
	})
	return w.publishErr
}

// PublishTerminal completes the foreground handoff. Direct submitters have
// already published before returning. A replay has no publication capability.
func (out DispatchOutcome) PublishTerminal(view RunTerminal) error {
	if out.publisher == nil {
		return nil
	}
	return out.publisher.publish(view)
}

// ErrRunUnknown means there is no outcome record in the selected runtime.
var ErrRunUnknown = errors.New("run_unknown")

func readOutcomeRecord(dir *os.Root, store, id string) (*outcomeRecord, error) {
	f, err := openOutcomeFile(dir, outcomeKey(id)+".json")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, outcomeLimit+1))
	if err != nil {
		return nil, err
	}
	var r outcomeRecord
	if err := jsonstrict.Decode(raw, &r, jsonstrict.WithMaxBytes(outcomeLimit)); err != nil {
		return nil, err
	}

	if r.Version != 1 || r.Store != store || r.ID != id {
		return nil, errors.New("run outcome binding mismatch")
	}
	if !r.valid() {
		return nil, errors.New("invalid run outcome")
	}
	return &r, nil
}

func (r *outcomeRecord) valid() bool {
	v, t := r.Selection, r.Terminal
	if r.State == "running" {
		return v == nil && t == nil && r.Candidate == nil && !r.AutoEnqueue
	}
	if v == nil || v.Enqueue != "" || !v.valid(r.Attempt) {
		return false
	}
	if r.Candidate != nil || r.AutoEnqueue {
		if v.Outcome != "completed" && v.Outcome != "escalated" {
			return false
		}
		if c := r.Candidate; c != nil && (c.Attempt < 1 || uint64(c.Attempt) != r.Attempt || c.RunID != r.ID || c.Kind != v.Kind || c.SourceRoot != r.Source || c.Project != r.Store) {
			return false
		}
	}
	if r.State == "deciding" {
		return t == nil
	}
	if r.State != "terminal" || t == nil || !t.valid(r.Attempt) || v.Kind != t.Kind || v.Provider != t.Provider || r.AutoEnqueue != (t.Enqueue != "") {
		return false
	}
	if t.Enqueue == ingress.Pending {
		c := r.Candidate
		if c == nil {
			return false
		}
		store := ingress.Store{Project: r.Store, Repository: c.Source.Repository}
		return t.EnqueueKey == store.Key(r.ID, c.Attempt)
	}
	return true
}

// ReadRunOutcome returns nil while the producer holds its lock. The probe must
// use only the supplied existing descriptor and leave it open for the reread.
func ReadRunOutcome(layout runtimepath.Layout, store, source, id string, busy func(*os.File) (bool, error)) (*RunTerminal, error) {
	dir, err := outcomeDirectory(layout, store, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrRunUnknown
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	key := outcomeKey(id)
	read := func() (*RunTerminal, error) {
		r, err := readOutcomeRecord(dir, store, id)
		if err != nil {
			return nil, err
		}
		if r.Source != source {
			return nil, errors.New("run outcome binding mismatch")
		}
		return r.Terminal, nil
	}
	view, err := read()
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrRunUnknown
	}
	if view != nil || err != nil {
		return view, err
	}
	lock, err := openOutcomeFile(dir, key+".lock")
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	if busy == nil {
		return nil, errors.New("missing run producer probe")
	}
	if held, err := busy(lock); held || err != nil {
		return nil, err
	}
	// The producer may have published between the read and the probe.
	view, err = read()
	if view == nil && err == nil {
		err = errors.New("run producer exited before publication")
	}
	return view, err
}

func openOutcomeFile(dir *os.Root, name string) (*os.File, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, errors.New("unsafe run outcome file")
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	// Atomic replacement can legitimately change the record inode during open.
	if err != nil || !opened.Mode().IsRegular() || opened.Mode().Perm() != 0600 {
		_ = f.Close()
		return nil, errors.Join(errors.New("invalid run outcome file"), err)
	}
	return f, nil
}

func (v RunTerminal) valid(attempt uint64) bool {
	if !v.validEnqueue() {
		return false
	}
	if v.RunExitCode != nil {
		v.Code = *v.RunExitCode
	}
	// These two recovery enums are the only unquoted diagnostic fields.
	if r := v.Recovery; r != nil {
		if r.BindingScan != "" && r.BindingScan != "unavailable" {
			return false
		}
		if r.WorkspaceScan != "" && r.WorkspaceScan != "incomplete" && r.WorkspaceScan != "unavailable" {
			return false
		}
	}
	if v.Dropped < 0 {
		return false
	}
	if v.CodeReviewStatus != "" && v.CodeReviewStatus != CodeReviewStatusNotPerformed {
		return false
	}
	switch v.Provider {
	case "confirmed", "unconfirmed":
		if attempt == 0 || v.Kind != executor.TerminalReportComplete && v.Kind != executor.TerminalReportFail && v.Kind != executor.TerminalReportEscalate {
			return false
		}
	case "none":
		if v.Kind != "" {
			return false
		}
	default:
		return false
	}
	switch v.Outcome {
	case "completed", "range_completed":
		return v.Code == 0 && v.Provider == "confirmed" && v.Kind == executor.TerminalReportComplete
	case "gate_refused":
		return v.Code == 1 && v.Provider == "confirmed" && v.Kind == executor.TerminalReportFail
	case "refused", "infrastructure_error":
		return v.Code == 2
	case "escalated":
		return v.Code == 3 && v.Provider == "confirmed" && v.Kind == executor.TerminalReportEscalate
	case "failed", "environment_problem", "execution_timeout", "run_timeout", "engine_rate_limited", "engine_unauthenticated":
		return v.Code == 5 && v.Provider == "confirmed" && v.Kind == executor.TerminalReportFail
	case "lease_lost":
		return v.Code == 6
	case "recovery_required":
		return v.Code == 7
	case "delivery_unconfirmed":
		return v.Code == 8
	case "interrupted":
		return v.Code == 130
	}
	return false
}
