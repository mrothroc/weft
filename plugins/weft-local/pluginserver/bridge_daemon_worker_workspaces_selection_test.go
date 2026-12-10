package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	sdk "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestWorktreePruneNativeSelectionRecovery(t *testing.T) {
	for _, arm := range []string{"selected-only", "published-pending", "published-resolved"} {
		t.Run(arm, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			f.store.DB().SetMaxOpenConns(1)
			project, err := f.store.CreateProject(t.Context(), model.CreateProject{Name: "pruning"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := f.store.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "native recovery"})
			if err != nil {
				t.Fatal(err)
			}
			native := f.store.DecisionContextStore()
			worker := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "pruner", f.source, []string{"engine"})
			if err = worker.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: f.source, RawPayload: json.RawMessage(`{"required_engine":"engine","task_spec":{"prompt":"work"}}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := worker.LeaseTaskPreparedVersion(t.Context(), native, 2, func(context.Context, storage.Store, *sqlite.QueueLeaseRecord) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			ws := f.acquire(t, grant.Run.Lease, "ready", executor.WorktreeCleanupReady, task.ID, grant.Run.RunID)
			p, selection := nativePrunePublication(t, f, grant, ws.RootDir)
			ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: task.ID, Run: grant.Run, Lease: grant.Run.Lease, ExecutionID: selection.Authority.Worker.ExecutionID})
			backend := &service.DecisionPublicationBackend{Store: native, Worker: worker, Tasks: func(tx storage.Store) *service.TaskService {
				return service.NewTaskService(service.DepsFromFullStore(tx))
			}}
			if _, err = backend.SelectionAuthorize(ctx, selection); err != nil {
				t.Fatal(err)
			}
			if arm == "selected-only" {
				if err = worker.UpdateStatus(ctx, grant.LeaseToken, "failed"); err != nil {
					t.Fatal(err)
				}
			} else {
				receipt, e := backend.Publish(ctx, p)
				if e != nil {
					t.Fatal(e)
				}
				if arm == "published-resolved" {
					if err = native.WithTx(t.Context(), func(tx storage.Store) error {
						repo := tx.(storage.DecisionRepository)
						r, e := repo.ReadTaskDecision(t.Context(), receipt.Receipt.DecisionID)
						if e != nil {
							return e
						}
						previous := r.Decision.Revision
						now := time.Now().UTC()
						r.Decision.Revision += "-resolved"
						r.Decision.ResolvedAt = &now
						r.Decision.ResolvedBy = "operator"
						r.Decision.Answer = "done"
						return repo.ReplaceTaskDecision(t.Context(), previous, r)
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err = f.store.DB().Exec(`DROP TABLE pending_escalations`); err != nil {
				t.Fatal(err)
			}
			deadline, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err = pruneWorkerWorkspaces(deadline, native, f.source, f.runtime, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			requirePruneRoot(t, ws, arm != "published-resolved")
		})
	}
}

func nativePrunePublication(t *testing.T, f *workspacePruneFixture, grant *sqlite.QueueLeaseRecord, path string) (sdk.OutsideDecisionPublishParams, sdk.OutsideDecisionSelectionAuthorizeParams) {
	t.Helper()
	raw, err := os.ReadFile("../../../core/plugin/daemonproto/conformancetest/testdata/outside_decision/selection_authorize_request.json")
	if err != nil {
		t.Fatal(err)
	}
	selection, err := sdk.DecodeOutsideDecisionSelectionAuthorizeParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := f.store.DispatchAcceptanceContract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a := selection.Authority.Worker
	a.Run = grant.Run
	a.Lease = grant.Run.Lease
	a.LeaseToken = grant.LeaseToken
	a.Source.Admission = sdk.OutsideDecisionAdmissionIdentity{ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.source, ProviderAdmissionKey: grant.Run.ProviderAdmissionKey, RunID: grant.Run.RunID}
	a.Source.EntityRef = grant.TaskID
	a.Source.Attempt = grant.Run.Attempt
	a.Source.LeaseGeneration = grant.Run.Lease.Generation
	a.Source.LeaseReferenceDigest, err = sdk.OutsideDecisionLeaseDigest(contract.ProviderNamespace, grant.Run.Lease)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(executor.EscalationEvent{TaskID: grant.TaskID, Reason: "HUMAN_REVIEW_REQUESTED", Question: "Inspect workspace", Options: []string{}, Metadata: map[string]string{"worktree_path": path}})
	if err != nil {
		t.Fatal(err)
	}
	p := sdk.OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, Authority: selection.Authority, OutcomeID: selection.OutcomeID, SelectedEventID: selection.Event.EventID, Payload: payload}
	source := sdk.OutsideDecisionSourceFromWorker(a.Source)
	p.RequestDigest, err = sdk.OutsideDecisionPublicationDigest(source, p.OutcomeID, p.SelectedEventID, payload)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := executor.DecodeOutsideDecisionSelected(selection.Event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected.ProviderNamespace = contract.ProviderNamespace
	selected.EntityRef = grant.TaskID
	selected.RequestDigest = p.RequestDigest
	selected.SourceBinding, err = json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	selection.Event.Payload, err = json.Marshal(selected)
	if err != nil {
		t.Fatal(err)
	}
	selection.Event.RunID = grant.Run.RunID
	selection.Event.Attempt = grant.Run.Attempt
	selection.Event.LeaseGeneration = grant.Run.Lease.Generation
	selection.ExpectedProviderNamespace = contract.ProviderNamespace
	selection.PublicationDigest = p.RequestDigest
	selection.EventDigest, err = sdk.OutsideDecisionEventDigest(selection.Event)
	if err != nil {
		t.Fatal(err)
	}
	return p, selection
}
