package sqlite_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/outcomefacts"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type publicationPrincipal struct{}

func (publicationPrincipal) AuthorizeDecisionHistory(context.Context, daemonproto.OutsideDecisionSource) error {
	return nil
}
func TestDecisionPublicationNativeProtocol(t *testing.T) {
	conformancetest.RunOutsideDecisionBoundary(t, func(t *testing.T, method string) (json.RawMessage, func([]byte) (json.RawMessage, error)) {
		native, worker, p, selection, ctx := sqlite.PublicationFixtureForTest(t)
		b := &service.DecisionPublicationBackend{Store: native, Worker: worker, History: publicationPrincipal{}, Tasks: func(tx storage.Store) *service.TaskService {
			return service.NewTaskService(service.DepsFromFullStore(tx))
		}}
		source := daemonproto.OutsideDecisionSourceFromWorker(p.Authority.Worker.Source)
		var request any
		if method != daemonproto.MethodOutsideDecisionContract && method != daemonproto.MethodOutsideDecisionSelectionAuthorize {
			if _, err := b.SelectionAuthorize(ctx, selection); err != nil {
				t.Fatal(err)
			}
		}
		if method == daemonproto.MethodOutsideDecisionContext || method == daemonproto.MethodOutsideDecisionInventory || method == daemonproto.MethodOutsideDecisionPublicationRead {
			if _, err := b.Publish(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		switch method {
		case daemonproto.MethodOutsideDecisionContract:
			request = daemonproto.OutsideDecisionContractParams{Version: 1}
		case daemonproto.MethodOutsideDecisionContext:
			request = daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, RepoRoot: native.WorkflowProjectRoot(), EntityRef: source.Entity()}
		case daemonproto.MethodOutsideDecisionInventory:
			request = daemonproto.OutsideDecisionInventoryParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, RepoRoot: native.WorkflowProjectRoot(), Filter: "pending", Limit: 1}
		case daemonproto.MethodOutsideDecisionPublish:
			request = p
		case daemonproto.MethodOutsideDecisionSelectionAuthorize:
			request = selection
		case daemonproto.MethodOutsideDecisionSelectionRead:
			request = daemonproto.OutsideDecisionSelectionReadParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: source}, OutcomeID: p.OutcomeID, EventID: p.SelectedEventID, EventDigest: selection.EventDigest}
		case daemonproto.MethodOutsideDecisionPublicationRead:
			request = daemonproto.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: source}, OutcomeID: p.OutcomeID, RequestDigest: p.RequestDigest}
		}
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return raw, func(raw []byte) (json.RawMessage, error) {
			request, err := daemonproto.DecodeOutsideDecisionRequest(method, raw)
			if err != nil {
				return nil, err
			}
			var result any
			switch q := request.(type) {
			case daemonproto.OutsideDecisionContractParams:
				result, err = b.Contract(ctx, q)
			case daemonproto.OutsideDecisionContextParams:
				result, err = b.Context(ctx, q)
			case daemonproto.OutsideDecisionInventoryParams:
				result, err = b.Inventory(ctx, q)
			case daemonproto.OutsideDecisionPublishParams:
				result, err = b.Publish(ctx, q)
			case daemonproto.OutsideDecisionSelectionAuthorizeParams:
				result, err = b.SelectionAuthorize(ctx, q)
			case daemonproto.OutsideDecisionSelectionReadParams:
				result, err = b.SelectionRead(ctx, q)
			case daemonproto.OutsideDecisionPublicationReadParams:
				result, err = b.PublicationRead(ctx, q)
			}
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		}
	})
}

type pinnedPublicationOwner struct {
	*service.DecisionPublicationBackend
	namespace string
}

func (o pinnedPublicationOwner) PinnedNamespace() string { return o.namespace }
func TestDecisionPublicationSelectedOnlyCoreRecovery(t *testing.T) {
	native, worker, p, selection, ctx := sqlite.PublicationFixtureForTest(t)
	backend := &service.DecisionPublicationBackend{Store: native, Worker: worker, History: publicationPrincipal{}, Tasks: func(tx storage.Store) *service.TaskService {
		return service.NewTaskService(service.DepsFromFullStore(tx))
	}}
	facts := outcomefacts.New(filepath.Join(t.TempDir(), "daemon.db"))
	owner := pinnedPublicationOwner{backend, p.ExpectedProviderNamespace}
	sink, err := outcomefacts.NewSink(facts, owner, p.Authority, func(context.Context, string) (json.RawMessage, error) { return p.Payload, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sink.Deliver(ctx, selection.Event); err != nil {
		t.Fatal(err)
	}
	events, err := facts.Facts(t.Context(), selection.Event.RunID)
	if err != nil || len(events) != 1 || events[0].Kind != executor.OutsideDecisionSelected {
		t.Fatal("selected-only fact", events, err)
	}
	published, err := backend.Publish(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	// A process can lose the publication reply. Independent readback, rather than
	// an expired grant or a second pause, proves the immutable confirmation.
	read, err := owner.PublicationRead(t.Context(), daemonproto.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Reader: daemonproto.OutsideDecisionHistoryReader{Source: daemonproto.OutsideDecisionSourceFromWorker(p.Authority.Worker.Source)}, OutcomeID: p.OutcomeID, RequestDigest: p.RequestDigest})
	if err != nil || !read.Found || read.Receipts[0] != published.Receipt {
		t.Fatal("publication readback", read, err)
	}
	events, err = facts.Facts(t.Context(), selection.Event.RunID)
	if err != nil || len(events) != 1 {
		t.Fatal("publication invented core confirmation", events, err)
	}
	receiptBytes, err := json.Marshal(published.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	receiptDigest, err := daemonproto.DispatchRequestDigest(receiptBytes)
	if err != nil {
		t.Fatal(err)
	}
	confirmation, err := json.Marshal(executor.OutsideDecisionConfirmation{OutcomeID: p.OutcomeID, SelectedEventID: p.SelectedEventID, SelectedRequestDigest: p.RequestDigest, ProviderNamespace: p.ExpectedProviderNamespace, DecisionID: published.Receipt.DecisionID, PublicationReceiptID: published.Receipt.ReceiptID, PublicationReceiptDigest: receiptDigest, AcknowledgedAt: published.Receipt.AcknowledgedAt})
	if err != nil {
		t.Fatal(err)
	}
	event := selection.Event
	event.EventID = "confirmed-event"
	event.Kind = executor.OutsideDecisionDeliveryConfirmed
	event.Sequence++
	event.EvidenceLevel = "confirmed"
	event.Payload = confirmation
	importer, err := outcomefacts.NewImporter(facts, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = importer.ReconcileConfirmation(t.Context(), event, ""); err != nil {
		t.Fatal(err)
	}
	events, err = facts.Facts(t.Context(), selection.Event.RunID)
	if err != nil || len(events) != 2 {
		t.Fatal("confirmed recovery", events, err)
	}

}
