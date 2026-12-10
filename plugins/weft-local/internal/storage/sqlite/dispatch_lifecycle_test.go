package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type lifecycleTestPort interface {
	OpenDispatchLifecycle(context.Context, daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, error)
	ReadDispatchLifecycle(context.Context, daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchLifecycleReadResult, error)
	ApplyDispatchLifecycle(context.Context, daemonproto.DispatchLifecycleApplyParams, func(storage.Store) error) (daemonproto.DispatchLifecycleApplyResult, error)
}

func lifecyclePort(t *testing.T, s *SQLiteStore) lifecycleTestPort {
	t.Helper()
	p, ok := any(s).(lifecycleTestPort)
	if !ok {
		t.Fatal("missing transactional lifecycle port")
	}
	return p
}
func lifecycleFixture(t *testing.T) (*SQLiteStore, daemonproto.DispatchLifecycleOpenParams) {
	t.Helper()
	s := newTestStore(t)
	return s, lifecycleFixtureForRoot(t, s, s.projectRoot)
}

func lifecycleFixtureForRoot(t *testing.T, s *SQLiteStore, root string) daemonproto.DispatchLifecycleOpenParams {
	t.Helper()
	task := sessionTask(t, s)
	p := reservationParams(t, s, task.ID)
	p.Begin.RepoRoot = root
	r, err := s.ReserveDispatchSession(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "occurrence", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("a", 64), TaskID: task.ID, SessionID: r.SessionID, PreparationID: r.PreparationID, RepoRoot: root}, Generation: "1", ClaimID: "claim-one", OwnershipToken: r.OwnershipToken, ExpectedProviderNamespace: r.ProviderNamespace}
}
func lifecycleRead(p daemonproto.DispatchLifecycleOpenParams, h daemonproto.DispatchLifecycleHandle) daemonproto.DispatchLifecycleReadParams {
	return daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: p.Binding, Handle: h, ExpectedProviderNamespace: p.ExpectedProviderNamespace}
}
func lifecycleApply(t *testing.T, p daemonproto.DispatchLifecycleOpenParams, h daemonproto.DispatchLifecycleHandle, kind string) daemonproto.DispatchLifecycleApplyParams {
	t.Helper()
	c := daemonproto.DispatchLifecycleCommand{Kind: kind}
	if kind == "reopen" || kind == "restore" {
		actor, reason := hostproto.RedispatchClaimant, "retry frozen reason"
		c.Actor = &actor
		c.Reason = &reason
	}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(p.Binding, c)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: p.Binding, Handle: h, EffectID: "effect-" + kind, CommandDigest: digest, Command: c, ExpectedProviderNamespace: p.ExpectedProviderNamespace}
}
func TestDispatchLifecycleOpenFencesAndPinsBinding(t *testing.T) {
	s, p := lifecycleFixture(t)
	port := lifecyclePort(t, s)
	first, err := port.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := port.OpenDispatchLifecycle(t.Context(), p)
	if err != nil || replay != first {
		t.Fatalf("open replay changed handle: %v", err)
	}
	read, err := port.ReadDispatchLifecycle(t.Context(), lifecycleRead(p, first.Handle))
	if err != nil || read.Phase != "open" || len(read.Receipts) != 0 {
		t.Fatalf("coherent empty read: %v", err)
	}
	changed := p
	changed.ClaimID = "another"
	if _, err = port.OpenDispatchLifecycle(t.Context(), changed); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("same generation changed claim: %v", err)
	}
	if _, err = port.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, first.Handle, "seal_rejected"), nil); err != nil {
		t.Fatal(err)
	}
	changed = p
	changed.Generation = "2"
	changed.ClaimID = "next"
	second, err := port.OpenDispatchLifecycle(t.Context(), changed)
	if err != nil || second.Handle.Token == first.Handle.Token {
		t.Fatalf("refence failed: %v", err)
	}
	if _, err = port.ReadDispatchLifecycle(t.Context(), lifecycleRead(p, first.Handle)); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale read admitted: %v", err)
	}
	if _, err = port.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, first.Handle, "seal_rejected"), nil); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale apply admitted: %v", err)
	}
	if _, err = port.OpenDispatchLifecycle(t.Context(), p); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("old open unfenced: %v", err)
	}
}
func TestDispatchLifecycleAbandonReplayAndSuccessor(t *testing.T) {
	s, p := lifecycleFixture(t)
	port := lifecyclePort(t, s)
	opened, err := port.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	seal := lifecycleApply(t, p, opened.Handle, "seal_rejected")
	if _, err = port.ApplyDispatchLifecycle(t.Context(), seal, nil); err != nil {
		t.Fatal(err)
	}
	abandon := lifecycleApply(t, p, opened.Handle, "abandon")
	first, err := port.ApplyDispatchLifecycle(t.Context(), abandon, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(first.Receipt)
	if _, err = daemonproto.DecodeDispatchLifecycleReceipt(raw); err != nil {
		t.Fatalf("invalid closure receipt: %v", err)
	}
	replay, err := port.ApplyDispatchLifecycle(t.Context(), abandon, nil)
	again, _ := json.Marshal(replay)
	original, _ := json.Marshal(first)
	if err != nil || string(again) != string(original) {
		t.Fatalf("abandon replay changed history: %v", err)
	}
	// Lost acknowledgement recovery re-fences the ended session without reviving it.
	p.Generation = "2"
	p.ClaimID = "recovery"
	terminal, err := port.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	read, err := port.ReadDispatchLifecycle(t.Context(), lifecycleRead(p, terminal.Handle))
	if err != nil || read.Phase != "rejected" || len(read.Receipts) != 2 {
		t.Fatalf("terminal recovery: %v", err)
	}
	nextReserve := reservationParams(t, s, p.Binding.TaskID)
	nextReserve.PreparationID = "successor-preparation"
	next, err := s.ReserveDispatchSession(t.Context(), nextReserve)
	if err != nil {
		t.Fatal(err)
	}
	successor := p
	successor.Generation = "3"
	successor.ClaimID = "successor"
	successor.Binding.RunID = "successor-run"
	successor.Binding.PreparationID = next.PreparationID
	successor.Binding.SessionID = next.SessionID
	successor.OwnershipToken = next.OwnershipToken
	successor.Binding.ProviderAdmissionKey = "successor-key"
	if _, err = port.OpenDispatchLifecycle(t.Context(), successor); err != nil {
		t.Fatalf("successor cannot open after actual abandon: %v", err)
	}
	p.Generation = "4"
	p.ClaimID = "stale-return"
	_, err = port.OpenDispatchLifecycle(t.Context(), p)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("old terminal candidate must be typed fenced: %v", err)
	}
}
func TestDispatchLifecycleReceiptFailureRollsBackClosure(t *testing.T) {
	s, p := lifecycleFixture(t)
	port := lifecyclePort(t, s)
	opened, err := port.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = port.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, opened.Handle, "seal_rejected"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`CREATE TRIGGER refuse_receipt BEFORE INSERT ON dispatch_lifecycle_receipts BEGIN SELECT RAISE(ABORT,'injected receipt failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = port.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, opened.Handle, "abandon"), nil); err == nil {
		t.Fatal("receipt failure ignored")
	}
	ws, err := s.GetWorkSession(t.Context(), p.Binding.SessionID)
	if err != nil || ws.Status != model.WorkSessionStatusActive {
		t.Fatalf("receipt failure committed closure: %v", err)
	}
	var state string
	if err = s.db.QueryRow(`SELECT state FROM dispatch_session_reservations WHERE preparation_id=?`, p.Binding.PreparationID).Scan(&state); err != nil || state != "bound" {
		t.Fatalf("receipt failure retired reservation: %v", err)
	}
}

func TestDispatchLifecycleStrictBeforeWriterAndExactReceiptIdentity(t *testing.T) {
	s, p := lifecycleFixture(t)
	port := lifecyclePort(t, s)
	invalid := p
	invalid.Generation = "01"
	if _, err := port.OpenDispatchLifecycle(t.Context(), invalid); err == nil {
		t.Fatal("noncanonical generation admitted")
	}
	wrong := p
	wrong.OwnershipToken = "foreign-token"
	if _, err := port.OpenDispatchLifecycle(t.Context(), wrong); err == nil {
		t.Fatal("foreign reservation token admitted")
	}
	var heads int
	if err := s.db.QueryRow(`SELECT count(*) FROM dispatch_lifecycle_handles`).Scan(&heads); err != nil || heads != 0 {
		t.Fatalf("invalid open persisted authority: %v", err)
	}
	opened, err := port.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	seal := lifecycleApply(t, p, opened.Handle, "seal_rejected")
	if _, err = port.ApplyDispatchLifecycle(t.Context(), seal, nil); err != nil {
		t.Fatal(err)
	}
	changed := seal
	changed.EffectID = "different-effect"
	if _, err = port.ApplyDispatchLifecycle(t.Context(), changed, nil); err == nil {
		t.Fatal("same kind replaced immutable effect identity")
	}
	// An effect ID cannot be reused for a different valid command.
	changed = lifecycleApply(t, p, opened.Handle, "abandon")
	changed.EffectID = seal.EffectID
	if _, err = port.ApplyDispatchLifecycle(t.Context(), changed, nil); err == nil {
		t.Fatal("effect ID changed command")
	}
	snapshot, err := port.ReadDispatchLifecycle(t.Context(), lifecycleRead(p, opened.Handle))
	if err != nil || snapshot.Phase != "rejecting" || len(snapshot.Receipts) != 1 {
		t.Fatalf("refusal changed evidence: %v", err)
	}
}

func TestDispatchLifecycleRestartRetainsFenceAndReceipts(t *testing.T) {
	s, p := lifecycleFixture(t)
	port := lifecyclePort(t, s)
	opened, err := port.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	seal, err := port.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, opened.Handle, "seal_rejected"), nil)
	if err != nil {
		t.Fatal(err)
	}
	path, root := s.dbPath, s.projectRoot
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	cold := lifecyclePort(t, reopened)
	read, err := cold.ReadDispatchLifecycle(t.Context(), lifecycleRead(p, opened.Handle))
	if err != nil || len(read.Receipts) != 1 || read.Receipts[0].EffectID != seal.Receipt.EffectID {
		t.Fatalf("restart lost acknowledged effect: %v", err)
	}
	p.Generation = "2"
	p.ClaimID = "cold-recovery"
	current, err := cold.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cold.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, opened.Handle, "seal_rejected"), nil); err == nil {
		t.Fatal("cold stale duplicate was acknowledged")
	}
	read, err = cold.ReadDispatchLifecycle(t.Context(), lifecycleRead(p, current.Handle))
	if err != nil || read.Receipts[0].AppliedGeneration != "1" {
		t.Fatalf("refence rewrote historical receipt: %v", err)
	}
}

func TestDispatchLifecycleStaleApplyBeforeDuplicateOrMutation(t *testing.T) {
	for _, kind := range []string{"seal_rejected", "abandon"} {
		t.Run(kind, func(t *testing.T) {
			s, p := lifecycleFixture(t)
			port := lifecyclePort(t, s)
			opened, err := port.OpenDispatchLifecycle(t.Context(), p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = port.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, opened.Handle, "seal_rejected"), nil); err != nil {
				t.Fatal(err)
			}
			p.Generation = "2"
			p.ClaimID = "refenced"
			if _, err = port.OpenDispatchLifecycle(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			_, err = port.ApplyDispatchLifecycle(t.Context(), lifecycleApply(t, p, opened.Handle, kind), nil)
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
				t.Errorf("stale %s must refuse before duplicate/effect: %v", kind, err)
			}
			session, err := s.GetWorkSession(t.Context(), p.Binding.SessionID)
			if err != nil || session.Status != model.WorkSessionStatusActive {
				t.Fatalf("stale handle committed session effect: %v", err)
			}
		})
	}
}
