package sqlite_test

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func (f *nativeSettlementFixture) publishNext(ctx context.Context) error {
	worker := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "fixture-worker", f.root, []string{"fixture"})
	grant, err := worker.LeaseTaskPreparedVersion(ctx, f.native, 2, func(context.Context, storage.Store, *sqlite.QueueLeaseRecord) error { return nil })
	if err != nil {
		return err
	}
	digest, err := daemonproto.OutsideDecisionLeaseDigest(f.namespace, grant.Run.Lease)
	if err != nil {
		return err
	}
	source := daemonproto.OutsideDecisionWorkerSource{Kind: "worker", Admission: daemonproto.OutsideDecisionAdmissionIdentity{ProviderNamespace: f.namespace, RepoRoot: f.root, ProviderAdmissionKey: grant.Run.ProviderAdmissionKey, RunID: grant.Run.RunID}, EntityRef: f.task, Attempt: grant.Run.Attempt, ExecutionID: "fixture-execution", LeaseGeneration: grant.Run.Lease.Generation, LeaseReferenceDigest: digest}
	src := daemonproto.OutsideDecisionSourceFromWorker(source)
	authority := daemonproto.OutsideDecisionAuthority{Kind: "worker", Worker: &daemonproto.OutsideDecisionWorkerAuthority{Source: source, Run: grant.Run, ExecutionID: source.ExecutionID, Lease: grant.Run.Lease, LeaseToken: grant.LeaseToken}}
	p := daemonproto.OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: f.namespace, Authority: authority, OutcomeID: uuid.NewString(), SelectedEventID: uuid.NewString()}
	p.Payload, err = json.Marshal(executor.EscalationEvent{TaskID: f.task, Reason: "HUMAN_REVIEW_REQUESTED", Question: "Next question", Options: []string{"retry"}, Metadata: map[string]string{}})
	if err != nil {
		return err
	}
	p.RequestDigest, err = daemonproto.OutsideDecisionPublicationDigest(src, p.OutcomeID, p.SelectedEventID, p.Payload)
	if err != nil {
		return err
	}
	body, err := json.Marshal(src)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(executor.OutsideDecisionSelection{OutcomeID: p.OutcomeID, OutcomeKind: executor.OutsideDecisionRequired, SourceBinding: body, ProviderNamespace: f.namespace, EntityRef: f.task, RequestDigest: p.RequestDigest, PayloadRef: "private-candidate"})
	if err != nil {
		return err
	}
	event := executor.RunEvent{SchemaVersion: 1, RunID: grant.Run.RunID, Attempt: grant.Run.Attempt, EventID: p.SelectedEventID, Producer: "worker", Sequence: 1, LeaseGeneration: grant.Run.Lease.Generation, Kind: executor.OutsideDecisionSelected, Timestamp: time.Now().UTC(), EvidenceLevel: "selected", Durability: "required", Payload: payload}
	eventDigest, err := daemonproto.OutsideDecisionEventDigest(event)
	if err != nil {
		return err
	}
	bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{Run: grant.Run, Lease: grant.Run.Lease, TaskID: f.task, ExecutionID: source.ExecutionID})
	backend := &service.DecisionPublicationBackend{Store: f.native, Worker: worker, Tasks: func(tx storage.Store) *service.TaskService { return f.tasks.InTransaction(tx) }}
	if _, err = backend.SelectionAuthorize(bound, daemonproto.OutsideDecisionSelectionAuthorizeParams{Version: 1, ExpectedProviderNamespace: f.namespace, Authority: authority, OutcomeID: p.OutcomeID, PublicationDigest: p.RequestDigest, Event: event, EventDigest: eventDigest}); err != nil {
		return err
	}
	_, err = backend.Publish(bound, p)
	return err
}
