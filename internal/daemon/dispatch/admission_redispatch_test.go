package dispatch_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/testutil/receiptprovider"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type admissionPredecessorEscalations struct{ *collaborators }

func (p admissionPredecessorEscalations) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
	pending, err := p.collaborators.ListPendingEscalations(ctx)
	for _, esc := range pending {
		esc.Metadata["run_id"] = "authoritative-prior-run"
	}
	return pending, err
}
func TestAdmissionRedispatchNewRunAndPredecessor(t *testing.T) {
	c := &collaborators{now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	resolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
	if err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(t.TempDir(), "daemon.db")
	mints := 0
	deps := dispatch.Deps{ProjectRoot: t.TempDir(), AdmissionJournal: admissionstore.New(journalPath), Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c}, Enqueuer: c, WorkSessionBeginner: c, ProcessResolver: resolver, EscalationProvider: &receiptprovider.Escalations{Source: admissionPredecessorEscalations{c}, Path: journalPath}, ConsumerLiveness: c, Liveness: consumerliveness.Policy{Now: func() time.Time { return c.now }}, MintRunID: func() string {
		mints++
		if mints == 1 {
			return "fresh-run-one"
		}
		return "fresh-run-two"
	}}
	input := dispatch.RedispatchInput{TaskID: "task", Model: "model", AdmissionKey: "redispatch-key"}
	p, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	replay, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	replayOut, replayErr := replay.Submit(t.Context())
	replay.FinalizeSession(t.Context())
	if replayErr != nil || replayOut.RunID != out.RunID {
		t.Fatalf("same occurrence replay=%+v err=%v", replayOut, replayErr)
	}
	if mints != 1 || out.RunID != "fresh-run-one" || out.AdmissionKey != input.AdmissionKey || len(c.requests) != 1 || c.requests[0].Run.PredecessorRunID != "authoritative-prior-run" || c.requests[0].Run.RunID == c.requests[0].Run.PredecessorRunID {
		t.Fatalf("redispatch lost new-run identity/predecessor: outcome=%+v mints=%d", out, mints)
	}
	input.AdmissionKey = "intentional-next-operation"
	deps.WorkSessionBeginner = &safetySessions{}
	// Exclusive preliminary ownership (AC8): an active transferred session excludes another occurrence in the same slot.
	_, blocked := dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	var wire *transport.ProtocolError
	if !errors.As(blocked, &wire) || wire.Details["error_kind"] != daemonproto.ErrorKindSessionReserved || mints != 1 || len(c.requests) != 1 {
		t.Fatalf("active slot not protected: %v mints=%d", blocked, mints)
	}
	c.receiptProvider().TerminalizeTransferred("task")
	// Exclusive preliminary ownership (AC8): terminal provider evidence frees the active slot while retaining its receipt.
	next, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer next.FinalizeSession(t.Context())
	nextOut, err := next.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if mints != 2 || nextOut.RunID == out.RunID {
		t.Fatal("intentional redispatch did not mint independent run")
	}
}
