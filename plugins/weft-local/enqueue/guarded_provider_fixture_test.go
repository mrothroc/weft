package enqueue_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func guardedProviderFixture(t *testing.T, p *weftlocal.Plugin, s *sqlite.SQLiteStore) (hostproto.EnqueueParams, dispatch.EnqueueRequest) {
	t.Helper()
	root := t.TempDir()
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "guarded provider"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "guarded provider task"})
	if err != nil {
		t.Fatal(err)
	}
	ns, err := sqlite.NewSQLiteTaskLeaser(s.DB(), "fixture", []string{"codex", "engine"}).DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	backend, err := p.DaemonCapabilities().NewDispatchLifecycleBackend()
	if err != nil {
		t.Fatal(err)
	}
	grant, err := backend.Reserve(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: poolidentity.Key(), ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: root, AgentID: "daemon", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	req := dispatch.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RequiredEngine: "engine", Labels: map[string]string{"project_root": root}, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}}
	req.TaskSpec, err = json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]string{"work_session_id": grant.SessionID}}})
	if err != nil {
		t.Fatal(err)
	}
	b := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: root, AdmissionKey: req.AdmissionKey, ProviderAdmissionKey: req.AdmissionKey, RunID: req.Run.RunID, InputDigest: strings.Repeat("c", 64), TaskID: task.ID, SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: root}
	head, err := backend.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: b, Generation: "1", ClaimID: "claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: ns})
	if err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	return hostproto.EnqueueParams{RunContractVersion: 1, Request: request, AvailableExecutors: []string{"engine"}, ExpectedDedupNamespaceID: ns, LifecycleBinding: &b, LifecycleHandle: &head.Handle, AcceptanceEffectID: poolidentity.Key(), RequestDigest: digest, SessionOwnershipToken: grant.OwnershipToken}, req
}
