package daemoncontract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// prepareGuardedStdioAdmission uses real reserve/open handlers. Tests of retired
// methods must not use this helper to hide an unfenced mutation call.
func prepareGuardedStdioAdmission(t *testing.T, h daemonStdioSession, req mcp.EnqueueRequest) (hostproto.EnqueueParams, mcp.EnqueueRequest) {
	t.Helper()
	project, err := h.projSvc.Create(t.Context(), model.CreateProject{Name: "guarded stdio"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.taskSvc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "guarded stdio task"})
	if err != nil {
		t.Fatal(err)
	}
	req.TaskID = task.ID
	if req.Labels == nil {
		req.Labels = map[string]string{}
	}
	req.Labels["project_root"] = h.root
	ns, err := sqlite.NewSQLiteTaskLeaser(h.store.DB(), "fixture", []string{"codex", "engine"}).DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	grantRaw := servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkSessionReserve, daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: poolidentity.Key(), ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: h.root, AgentID: "daemon", ExecutionSource: "enqueue", Metadata: map[string]string{}}}))
	grant, err := daemonproto.DecodeWorkSessionReserveResult(grantRaw)
	if err != nil {
		t.Fatal(err)
	}
	var input map[string]any
	if err = json.Unmarshal(req.TaskSpec, &input); err != nil {
		t.Fatal(err)
	}
	contextValue, ok := input["context"].(map[string]any)
	if !ok {
		contextValue = map[string]any{}
	}
	extra, ok := contextValue["extra"].(map[string]any)
	if !ok {
		extra = map[string]any{}
	}
	extra["work_session_id"] = grant.SessionID
	contextValue["extra"] = extra
	input["context"] = contextValue
	req.TaskSpec, err = json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: h.root, AdmissionKey: req.AdmissionKey, ProviderAdmissionKey: req.AdmissionKey, RunID: req.Run.RunID, InputDigest: strings.Repeat("b", 64), TaskID: task.ID, SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: h.root}
	openedRaw := servertest.MustResultBytes(t, h.Call(daemonproto.MethodDispatchLifecycleOpen, daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: ns}))
	opened, err := daemonproto.DecodeDispatchLifecycleOpenResult(openedRaw)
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
	return hostproto.EnqueueParams{RunContractVersion: 1, Request: request, AvailableExecutors: []string{req.RequiredEngine}, ExpectedDedupNamespaceID: ns, LifecycleBinding: &binding, LifecycleHandle: &opened.Handle, AcceptanceEffectID: poolidentity.Key(), RequestDigest: digest, SessionOwnershipToken: grant.OwnershipToken}, req
}
