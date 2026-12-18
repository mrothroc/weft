package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// GateInvocationStatus is the lifecycle of one recorded gate invocation.
type GateInvocationStatus string

const (
	// GateInvocationPending is recorded before dispatch.
	GateInvocationPending GateInvocationStatus = "PENDING"
	// GateInvocationRunning means the evaluator attached a session or reservation.
	GateInvocationRunning GateInvocationStatus = "RUNNING"
	// GateInvocationHumanBlocked holds a permanent refusal: no automatic
	// redispatch for the run until a newly admitted run replaces it.
	GateInvocationHumanBlocked GateInvocationStatus = "HUMAN_BLOCKED"
	// GateInvocationCompleted means the evaluator returned a result.
	GateInvocationCompleted GateInvocationStatus = "COMPLETED"
)

// GateInvocation is the stable identity of one gate evaluation within a run.
// It is persisted before dispatch so a crash, lease reclaim or resume recovers
// the same invocation instead of starting another one.
type GateInvocation struct {
	// ExplicitRunID is the certified run admission (TaskLease.Run.RunID).
	ExplicitRunID string `json:"explicit_run_id"`
	State         string `json:"state"`
	GateName      string `json:"gate_name"`
	// InputHash is GateInputHash of the checkpointed stage output bytes.
	InputHash string `json:"input_hash"`
	// DisputeDigest is GateDisputeDigest of the dispute request carried by
	// this evaluation, empty for ordinary evaluations. It participates in the
	// invocation identity so a dispute-enabled rerun cannot reuse the digest of
	// an ordinary dispatch over the same input.
	DisputeDigest string `json:"dispute_digest,omitempty"`
	InvocationID  string `json:"invocation_id"`
	// SessionID and ReservationID are opaque evaluator attachments.
	SessionID     string               `json:"session_id,omitempty"`
	ReservationID string               `json:"reservation_id,omitempty"`
	Status        GateInvocationStatus `json:"status"`
	// Refusal is the evaluator's canonical refusal payload, opaque to core.
	Refusal json.RawMessage `json:"refusal,omitempty"`
	// RefusedAt is stamped by the verifying store, never by the worker.
	RefusedAt *time.Time `json:"refused_at,omitempty"`
}

// InvocationScoper is implemented by a CheckpointStore that verifies
// invocation identity. The scope is the store's own isolation key, hashed
// first, so an identity minted for one scope never verifies in another.
// Forwarding wrappers must preserve the method and its absence.
type InvocationScoper interface {
	InvocationScope() string
}

// PreserveInvocationScope returns wrapper with inner's InvocationScoper, or
// wrapper unchanged when inner has none. A forwarding CheckpointStore uses it
// so wrapping neither drops nor invents a scope.
func PreserveInvocationScope(wrapper, inner CheckpointStore) CheckpointStore {
	scoper, ok := inner.(InvocationScoper)
	if !ok {
		return wrapper
	}
	return struct {
		CheckpointStore
		InvocationScoper
	}{wrapper, scoper}
}

// GateInvocationRefusal is implemented by a gate error that carries a
// permanent refusal requiring a human. The payload is recorded verbatim.
type GateInvocationRefusal interface {
	GateInvocationRefusal() json.RawMessage
}

var (
	// ErrGateInvocationIdentity reports that an identity cannot be minted or
	// found. It refuses dispatch rather than letting it run unrecorded.
	ErrGateInvocationIdentity = errors.New("gate invocation identity unavailable")
	// ErrGateInvocationConflict reports an attachment that would rebind an
	// already attached session or reservation.
	ErrGateInvocationConflict = errors.New("gate invocation attachment conflict")
	// ErrCheckpointRetained is a store's refusal to delete, under a worker's
	// lease, a checkpoint that holds a blocked gate invocation: the record is
	// what the human resolves against and it prevents redispatch.
	ErrCheckpointRetained = errors.New("checkpoint retained: holds a blocked gate invocation")
)

// GateInvocationPersistError reports that identity could not be persisted.
// Dispatch does not proceed without it.
type GateInvocationPersistError struct{ GateNames []string }

func (e *GateInvocationPersistError) Error() string {
	return fmt.Sprintf("gate invocation identity for %s was not persisted", strings.Join(e.GateNames, ","))
}

// GateInvocationBlockedError reports a held refusal. The run must escalate to
// a human; it is never retried, waived or redispatched automatically.
type GateInvocationBlockedError struct {
	Invocation GateInvocation
	// Cause is the refusal observed now; nil when the block was already held.
	Cause error
}

func (e *GateInvocationBlockedError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("gate %q invocation blocked pending a human: %v", e.Invocation.GateName, e.Cause)
	}
	return fmt.Sprintf("gate %q invocation blocked pending a human", e.Invocation.GateName)
}

func (e *GateInvocationBlockedError) Unwrap() error { return e.Cause }

// GateInvocationEscalationQuestion is the human-facing text for a held block.
func GateInvocationEscalationQuestion(e *GateInvocationBlockedError) string {
	return fmt.Sprintf("Gate %q was refused and needs a human. Resolve the cause, then admit a new run; this run will not redispatch it.", e.Invocation.GateName)
}

// GateInvocationEscalationMetadata names the blocked invocation.
func GateInvocationEscalationMetadata(e *GateInvocationBlockedError) map[string]string {
	return map[string]string{
		"reason": EscalationReasonGateInvocationBlocked, "gate_name": e.Invocation.GateName,
		"invocation_id": e.Invocation.InvocationID, "explicit_run_id": e.Invocation.ExplicitRunID,
	}
}

// GateInvocationID returns the SHA-256 hex identity of one evaluation. Each
// UTF-8 value is prefixed by its unsigned 8-byte big-endian byte length, so
// no two distinct tuples share an encoding.
func GateInvocationID(scope, taskID, state, gateName, inputHash, runID string) string {
	return hashGateInvocationParts(scope, taskID, state, gateName, inputHash, runID)
}

// GateInvocationIDWithDispute extends the stable six-part invocation identity
// with the canonical dispute request digest. The digest is appended only when
// present, so ordinary evaluations keep the exact coordinator-parity vectors
// produced by GateInvocationID.
func GateInvocationIDWithDispute(scope, taskID, state, gateName, inputHash, runID, disputeDigest string) string {
	if disputeDigest == "" {
		return GateInvocationID(scope, taskID, state, gateName, inputHash, runID)
	}
	return hashGateInvocationParts(scope, taskID, state, gateName, inputHash, runID, disputeDigest)
}

func hashGateInvocationParts(parts ...string) string {
	var data []byte
	for _, part := range parts {
		data = binary.BigEndian.AppendUint64(data, uint64(len(part)))
		data = append(data, part...)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// GateInputHash returns the SHA-256 hex of checkpointed stage output bytes.
func GateInputHash(stageOutput []byte) string {
	sum := sha256.Sum256(stageOutput)
	return hex.EncodeToString(sum[:])
}

type gateInvocationEntry struct {
	invocation GateInvocation
	sent       bool
}

// GateInvocationLedger is one run's invocation record. Checkpoints carry only
// Pending entries; acknowledged history stays with the store.
type GateInvocationLedger struct {
	mu      sync.Mutex
	entries []gateInvocationEntry
}

// NewGateInvocationLedger seeds a ledger with invocations already stored.
func NewGateInvocationLedger(stored []GateInvocation) *GateInvocationLedger {
	l := &GateInvocationLedger{}
	for _, inv := range stored {
		l.entries = append(l.entries, gateInvocationEntry{invocation: cloneGateInvocation(inv), sent: true})
	}
	return l
}

// Pending returns invocations not yet acknowledged by a successful save.
func (l *GateInvocationLedger) Pending() []GateInvocation {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []GateInvocation
	for _, e := range l.entries {
		if !e.sent {
			out = append(out, cloneGateInvocation(e.invocation))
		}
	}
	return out
}

// Acknowledge marks entries saved, unless they changed after the snapshot.
func (l *GateInvocationLedger) Acknowledge(saved []GateInvocation) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range saved {
		if i := l.indexLocked(s.InvocationID); i >= 0 && sameGateInvocation(l.entries[i].invocation, s) {
			l.entries[i].sent = true
		}
	}
}

// Stored returns every invocation the ledger knows, for recovery reads.
func (l *GateInvocationLedger) Stored() []GateInvocation {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]GateInvocation, 0, len(l.entries))
	for _, e := range l.entries {
		out = append(out, cloneGateInvocation(e.invocation))
	}
	return out
}

func (l *GateInvocationLedger) indexLocked(id string) int {
	for i, e := range l.entries {
		if e.invocation.InvocationID == id {
			return i
		}
	}
	return -1
}

func (l *GateInvocationLedger) blockLocked(runID string) (GateInvocation, bool) {
	for _, e := range l.entries {
		if e.invocation.ExplicitRunID == runID && e.invocation.Status == GateInvocationHumanBlocked {
			return cloneGateInvocation(e.invocation), true
		}
	}
	return GateInvocation{}, false
}

// GateDispatchRequest describes one gate dispatch. Save persists a checkpoint
// carrying the ledger's Pending invocations and acknowledges them on success.
type GateDispatchRequest struct {
	Store     CheckpointStore
	TaskID    string
	RunID     string
	State     string
	GateNames []string
	// Input is the stage output exactly as the checkpoint stores it.
	Input json.RawMessage
	// Disputes is the actual dispute request carried by this dispatch, if any.
	Disputes []GateDispute
	Save     func(context.Context) bool
}

// GateDispatch is one recorded dispatch. A nil dispatch records nothing.
type GateDispatch struct {
	ledger *GateInvocationLedger
	ids    map[string]string
	order  []string
	save   func(context.Context) bool
}

type gateDispatchKey struct{}

// BeginDispatch records identity before a gate dispatch. A store that is not
// an InvocationScoper records nothing and returns a nil dispatch. A scoper
// with an empty scope, or a missing run, refuses dispatch. A held block for
// the run refuses with GateInvocationBlockedError. An existing invocation for
// the same evaluation is reused unchanged; a new one is persisted before the
// returned context is used for dispatch.
func (l *GateInvocationLedger) BeginDispatch(ctx context.Context, req GateDispatchRequest) (context.Context, *GateDispatch, error) {
	scoper, ok := req.Store.(InvocationScoper)
	if !ok || l == nil {
		return ctx, nil, nil
	}
	scope := scoper.InvocationScope()
	switch {
	case strings.TrimSpace(scope) == "":
		return ctx, nil, fmt.Errorf("%w: checkpoint store verifies identity but has no scope", ErrGateInvocationIdentity)
	case strings.TrimSpace(req.RunID) == "":
		return ctx, nil, fmt.Errorf("%w: task %s has no admitted run", ErrGateInvocationIdentity, req.TaskID)
	case strings.TrimSpace(req.State) == "" || len(req.GateNames) == 0:
		return ctx, nil, fmt.Errorf("%w: dispatch has no state or gate", ErrGateInvocationIdentity)
	}
	inputHash := GateInputHash(req.Input)
	disputeDigest := GateDisputeDigest(req.Disputes)
	d := &GateDispatch{ledger: l, ids: map[string]string{}, save: req.Save}
	l.mu.Lock()
	if held, blocked := l.blockLocked(req.RunID); blocked {
		l.mu.Unlock()
		return ctx, nil, &GateInvocationBlockedError{Invocation: held}
	}
	unsaved := false
	for _, name := range req.GateNames {
		id := GateInvocationIDWithDispute(scope, req.TaskID, req.State, name, inputHash, req.RunID, disputeDigest)
		d.ids[name] = id
		d.order = append(d.order, id)
		i := l.indexLocked(id)
		if i < 0 {
			l.entries = append(l.entries, gateInvocationEntry{invocation: GateInvocation{
				ExplicitRunID: req.RunID, State: req.State, GateName: name, InputHash: inputHash,
				DisputeDigest: disputeDigest, InvocationID: id, Status: GateInvocationPending,
			}})
			i = len(l.entries) - 1
		}
		unsaved = unsaved || !l.entries[i].sent
	}
	l.mu.Unlock()
	if unsaved && (req.Save == nil || !req.Save(ctx)) {
		return ctx, nil, &GateInvocationPersistError{GateNames: append([]string(nil), req.GateNames...)}
	}
	return context.WithValue(ctx, gateDispatchKey{}, d), d, nil
}

// Finish records the dispatch outcome. A result completes its invocations. A
// GateInvocationRefusal blocks them, is persisted best-effort, and returns
// GateInvocationBlockedError. Any other error leaves them for reuse.
func (d *GateDispatch) Finish(ctx context.Context, err error) error {
	if d == nil {
		return err
	}
	if err == nil {
		d.update(func(inv *GateInvocation) bool {
			if inv.Status == GateInvocationPending || inv.Status == GateInvocationRunning {
				inv.Status = GateInvocationCompleted
				return true
			}
			return false
		})
		return nil
	}
	var refusal GateInvocationRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	payload := bytes.Clone(refusal.GateInvocationRefusal())
	if !json.Valid(payload) {
		payload = nil
	}
	var first GateInvocation
	d.update(func(inv *GateInvocation) bool {
		if inv.Status == GateInvocationCompleted {
			return false
		}
		inv.Status, inv.Refusal = GateInvocationHumanBlocked, bytes.Clone(payload)
		if first.InvocationID == "" {
			first = cloneGateInvocation(*inv)
		}
		return true
	})
	if first.InvocationID == "" {
		first = d.current(d.order[0])
	}
	if d.save == nil || !d.save(ctx) {
		slog.Warn("gate invocation block was not persisted; the store retains the refusal it observed",
			"gate", first.GateName, "invocation_id", first.InvocationID)
	}
	return &GateInvocationBlockedError{Invocation: first, Cause: err}
}

func (d *GateDispatch) update(change func(*GateInvocation) bool) {
	d.ledger.mu.Lock()
	defer d.ledger.mu.Unlock()
	for _, id := range d.order {
		if i := d.ledger.indexLocked(id); i >= 0 && change(&d.ledger.entries[i].invocation) {
			d.ledger.entries[i].sent = false
		}
	}
}

func (d *GateDispatch) current(id string) GateInvocation {
	d.ledger.mu.Lock()
	defer d.ledger.mu.Unlock()
	if i := d.ledger.indexLocked(id); i >= 0 {
		return cloneGateInvocation(d.ledger.entries[i].invocation)
	}
	return GateInvocation{}
}

// GateInvocationFromContext returns the recorded invocation for gateName in
// the current dispatch, so an evaluator can re-attach to it.
func GateInvocationFromContext(ctx context.Context, gateName string) (GateInvocation, bool) {
	d, ok := ctx.Value(gateDispatchKey{}).(*GateDispatch)
	if !ok {
		return GateInvocation{}, false
	}
	id, ok := d.ids[gateName]
	if !ok {
		return GateInvocation{}, false
	}
	return d.current(id), true
}

// AttachGateInvocation records the evaluator's session and reservation for
// gateName and persists them before the evaluator proceeds. An attachment
// never rebinds a different non-empty value.
func AttachGateInvocation(ctx context.Context, gateName, sessionID, reservationID string) error {
	d, ok := ctx.Value(gateDispatchKey{}).(*GateDispatch)
	if !ok {
		return fmt.Errorf("%w: no recorded dispatch", ErrGateInvocationIdentity)
	}
	id, ok := d.ids[gateName]
	if !ok {
		return fmt.Errorf("%w: gate %q is not in this dispatch", ErrGateInvocationIdentity, gateName)
	}
	var conflict error
	d.ledger.mu.Lock()
	i := d.ledger.indexLocked(id)
	inv := &d.ledger.entries[i].invocation
	switch {
	case inv.Status == GateInvocationHumanBlocked:
		conflict = &GateInvocationBlockedError{Invocation: cloneGateInvocation(*inv)}
	case (inv.SessionID != "" && sessionID != "" && inv.SessionID != sessionID) ||
		(inv.ReservationID != "" && reservationID != "" && inv.ReservationID != reservationID):
		conflict = fmt.Errorf("%w: gate %q", ErrGateInvocationConflict, gateName)
	default:
		changed := false
		if inv.SessionID == "" && sessionID != "" {
			inv.SessionID, changed = sessionID, true
		}
		if inv.ReservationID == "" && reservationID != "" {
			inv.ReservationID, changed = reservationID, true
		}
		if inv.Status == GateInvocationPending {
			inv.Status, changed = GateInvocationRunning, true
		}
		if changed {
			d.ledger.entries[i].sent = false
		}
	}
	unsaved := !d.ledger.entries[i].sent
	d.ledger.mu.Unlock()
	if conflict != nil {
		return conflict
	}
	if unsaved && (d.save == nil || !d.save(ctx)) {
		return &GateInvocationPersistError{GateNames: []string{gateName}}
	}
	return nil
}

func cloneGateInvocation(in GateInvocation) GateInvocation {
	in.Refusal = bytes.Clone(in.Refusal)
	if in.RefusedAt != nil {
		at := *in.RefusedAt
		in.RefusedAt = &at
	}
	return in
}

func cloneGateInvocations(in []GateInvocation) []GateInvocation {
	if in == nil {
		return nil
	}
	out := make([]GateInvocation, len(in))
	for i, inv := range in {
		out[i] = cloneGateInvocation(inv)
	}
	return out
}

func sameGateInvocation(a, b GateInvocation) bool {
	if !bytes.Equal(a.Refusal, b.Refusal) || (a.RefusedAt == nil) != (b.RefusedAt == nil) ||
		(a.RefusedAt != nil && !a.RefusedAt.Equal(*b.RefusedAt)) {
		return false
	}
	return a.ExplicitRunID == b.ExplicitRunID && a.State == b.State && a.GateName == b.GateName &&
		a.InputHash == b.InputHash && a.DisputeDigest == b.DisputeDigest && a.InvocationID == b.InvocationID && a.SessionID == b.SessionID &&
		a.ReservationID == b.ReservationID && a.Status == b.Status
}
