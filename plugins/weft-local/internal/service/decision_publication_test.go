package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type publicationHistory struct{ err error }

func (a *publicationHistory) AuthorizeDecisionHistory(context.Context, daemonproto.OutsideDecisionSource) error {
	return a.err
}
func TestDecisionPublicationSignedAdhoc(t *testing.T) {
	for _, arm := range []string{"active", "reserved", "stale", "ownership-lost"} {
		t.Run(arm, func(t *testing.T) { testDecisionPublicationSignedAdhoc(t, arm) })
	}
}
func testDecisionPublicationSignedAdhoc(t *testing.T, arm string) {
	i := conformancetest.NewAdhocIssuer(t)
	f, c := nativeAdhocFixture(t, i)
	s := c.Store.(*sqlite.SQLiteStore)
	native := s.DecisionContextStore()
	contract, err := native.DispatchAcceptanceContract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c.Store = native
	c.Attachment.ProviderNamespace = contract.ProviderNamespace
	var scope daemonproto.AdhocEffectScope
	if err = native.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		scope, e = sqlite.AdhocTaskScope(t.Context(), tx, c.Attachment, f.Scope.TaskRef)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"reserve", "activate"} {
		if arm == "reserved" && kind == "activate" {
			continue
		}
		r, e := c.Apply(t.Context(), i.Sign(t, i.Operation(scope, kind, kind)))
		if e != nil || r.Receipt.Phase == "refused" {
			t.Fatal(kind, r, e)
		}
	}
	event := executor.EscalationEvent{TaskID: scope.TaskRef, Reason: "HUMAN_REVIEW_REQUESTED", Question: "Which path?", Options: []string{"retry"}, Metadata: map[string]string{"outside_decision_outcome_id": "outcome", "outside_decision_selected_event_id": "selected", "worktree_path": "/retained/workspace"}}
	op := i.Operation(scope, "escalate", "publish")
	if arm == "ownership-lost" {
		other := "another-owner"
		if err = native.WithTx(t.Context(), func(tx storage.Store) error {
			_, e := c.TaskService(tx).InTransaction(tx).UpdateData(sqlite.AdhocMutationContext(t.Context(), op.BindingID), scope.TaskRef, service.TaskDataUpdate{Fields: service.TaskDataFields{LockedBy: &other}})
			return e
		}); err != nil {
			t.Fatal(err)
		}
	}

	command := daemonproto.TaskAdhocCommand{Message: event.Reason, Event: &event}
	if arm == "stale" {
		at := i.Now.Add(-time.Hour)
		command.ExpectedUpdatedAt = &at
	}
	op.Command, err = json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	signed := i.Sign(t, op)
	source := daemonproto.OutsideDecisionAdhocSource{Kind: "adhoc", ProviderNamespace: contract.ProviderNamespace, EntityRef: scope.TaskRef, RunID: op.Run.RunID, Attempt: op.Run.Attempt, ExecutionID: op.ExecutionID, LeaseGeneration: op.LeaseGeneration, LeaseReferenceDigest: op.LeaseFingerprint}
	p := daemonproto.OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, Authority: daemonproto.OutsideDecisionAuthority{Kind: "adhoc", Adhoc: &daemonproto.OutsideDecisionAdhocAuthority{Source: source, Effect: signed}}, OutcomeID: "outcome", SelectedEventID: "selected"}
	p.Payload, err = json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	src := daemonproto.OutsideDecisionSourceFromAdhoc(source)
	p.RequestDigest, err = daemonproto.OutsideDecisionPublicationDigest(src, p.OutcomeID, p.SelectedEventID, p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	auth := &publicationHistory{}
	b := &service.DecisionPublicationBackend{Store: native, Adhoc: c, Tasks: c.TaskService, History: auth}
	bad := p
	bad.Authority.Adhoc = &daemonproto.OutsideDecisionAdhocAuthority{Source: source, Effect: signed}
	bad.Authority.Adhoc.Effect.Reference.Signature = "forged"
	if _, err = b.Publish(t.Context(), bad); err == nil {
		t.Fatal("unsigned publication accepted")
	}
	if arm != "active" {
		if _, err = b.Publish(t.Context(), p); err == nil {
			t.Fatal("publication skipped active-owner/version validation")
		}
		var count int
		if err = s.DB().QueryRow(`SELECT count(*) FROM task_decisions`).Scan(&count); err != nil || count != 0 {
			t.Fatal("refusal published decision", count, err)
		}
		return
	}
	first, err := b.Publish(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	i.Now = i.Now.Add(2 * time.Hour)
	again, err := b.Publish(t.Context(), p)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatal("historical signed replay", err)
	}
	task, err := s.GetTask(t.Context(), scope.TaskRef)
	if err != nil || task.Status != model.TaskStatusEscalated {
		t.Fatal(task, err)
	}
	snapshot, err := b.Context(t.Context(), daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, RepoRoot: c.Root, EntityRef: scope.TaskRef})
	if err != nil || len(snapshot.Decisions) != 1 || snapshot.Decisions[0].WorktreePath != event.Metadata["worktree_path"] {
		t.Fatal(snapshot, err)
	}
	read := daemonproto.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: src}, OutcomeID: p.OutcomeID, RequestDigest: p.RequestDigest}
	auth.err = errors.New("reader denied")
	if _, err = b.PublicationRead(t.Context(), read); !errors.Is(err, auth.err) {
		t.Fatal("history bypass", err)
	}
	auth.err = nil
	result, err := b.PublicationRead(t.Context(), read)
	if err != nil || !result.Found || !reflect.DeepEqual(result.Receipts[0], first.Receipt) {
		t.Fatal(result, err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeOutsideDecisionPublicationReadResult(raw); err != nil {
		t.Fatal(err)
	}
}
