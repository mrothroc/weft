// Package reviewtest builds static V2 fixtures for deploy consumers.
package reviewtest

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

func Static(e releasecode.Evidence, component string) (model.ReleaseReviewAttempt, releasecode.EvidenceV2) {
	digest, err := reviewchain.DefaultPolicy().Digest()
	if err != nil {
		panic(err)
	}
	owner := reviewer.Provider{PluginID: e.ID, DiscoverySource: e.Source, Component: component}
	id := reviewer.Reviewer{ID: "static", TrustKind: "deterministic", Owner: owner, Provider: owner, AdapterVersion: "1", ConfigSHA256: strings.Repeat("b", 64)}
	f := e.Files[0]
	q, err := reviewchain.BuildRequest(reviewchain.ReleaseScope{ProjectID: e.ProjectID, ReleaseID: e.ReleaseID, BaseRef: strings.Repeat("a", 40), HeadCommit: e.Commit, Root: e.Root, TaskIDs: []string{"task"}, Guidance: "fixture", PolicySHA256: digest, Files: []reviewer.File{{Status: "A", Path: f.Path, Bytes: f.Bytes, SHA256: f.SHA256}}}, id)
	if err != nil {
		panic(err)
	}
	hash := q.InputID
	q.InputID = ""
	raw, _ := json.Marshal(q)
	a := model.ReleaseReviewAttempt{ProjectID: e.ProjectID, ReleaseID: e.ReleaseID, Slot: id.ID, AttemptID: "attempt", State: model.ReleaseReviewAttemptFinalized, ResultID: "result", PolicySHA256: digest, RequestJSON: raw, RequestSHA256: hash, InputDigest: hash, OwnerPluginID: e.ID, OwnerSource: e.Source, OwnerComponent: component, ConfigSHA256: id.ConfigSHA256, AdapterVersion: "1"}
	v := releasecode.EvidenceV2{Version: 2, ProjectID: e.ProjectID, ReleaseID: e.ReleaseID, Slot: id.ID, AttemptID: a.AttemptID, Owner: releasecode.Tuple(owner), Provider: releasecode.Tuple(owner), RequestSHA256: hash, PolicySHA256: digest, Adapter: releasecode.Adapter{Version: "1", ConfigSHA256: id.ConfigSHA256}, Complete: true, Summary: "checked", TrustKind: id.TrustKind, ReviewerID: "rules", Coverage: releasecode.Coverage{Structural: true, Applicable: 1, Completed: 1}, Disposition: releasecode.DispositionStructural}
	return a, v
}

func Record(t *testing.T, store storage.Store, e releasecode.Evidence, component, sha string, findings []releasecode.EvidenceFinding) (*model.ReviewResult, string) {
	t.Helper()
	ctx := t.Context()
	port := store.(storage.ReleaseReviewStore)
	a, v := Static(e, component)
	attempt, err := port.AdmitReleaseReviewAttempt(ctx, model.AdmitReleaseReviewAttempt{ProjectID: e.ProjectID, ReleaseID: e.ReleaseID, Slot: a.Slot, OwnerPluginID: e.ID, OwnerSource: e.Source, OwnerComponent: component, AdapterVersion: "1", ConfigSHA256: a.ConfigSHA256, PolicySHA256: a.PolicySHA256})
	if err != nil {
		t.Fatal(err)
	}
	v.AttemptID = attempt.AttemptID
	if _, err := port.BindReleaseReviewAttemptScope(ctx, v.AttemptID, a.RequestJSON, a.InputDigest); err != nil {
		t.Fatal(err)
	}
	v.Findings = findings
	if len(findings) > 0 {
		v.Disposition = releasecode.DispositionNeedsRevision
	}
	v.Normalize()
	evidence, _ := json.Marshal(v)
	data, _ := json.Marshal(v.Findings)
	row, err := port.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{AttemptID: v.AttemptID, Verdict: v.Disposition, FindingsJSON: string(data), EvidenceJSON: string(evidence), SourceSHA: sha})
	if err != nil {
		t.Fatal(err)
	}
	return row, v.AttemptID
}
