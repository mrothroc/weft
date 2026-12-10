package main

import "testing"

// TestWalker_KnowledgeAdapterProjectIDExemptionRemoved is the regression guard
// for the knowledge-search adapter neutralization: the wire-compat exemption
// that once let internal/pluginruntime/runtime_knowledge.go compose a
// "project_id" scope key was removed (the adapter now forwards the neutral
// "subject" key). This planted use mirrors the old adapter shape — a
// knowledge-surface file with a "project_id" map key and a projectID parameter
// and NO purity-allow marker — and MUST fail, proving the exemption is
// unnecessary and cannot silently creep back.
func TestWalker_KnowledgeAdapterProjectIDExemptionRemoved(t *testing.T) {
	src := `package fixture

func search(projectID string) map[string]any {
	return map[string]any{
		"action":     "search",
		"project_id": projectID,
	}
}
`
	dir := writeTempFile(t, "runtime_knowledge.go", src)
	got, err := lint(dir)
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	kinds := map[string]bool{}
	for _, v := range got {
		kinds[v.kind] = true
	}
	if !kinds["forbidden-knowledge-ontology-string"] {
		t.Fatalf("expected forbidden-knowledge-ontology-string for the planted project_id key, got %+v", got)
	}
	if !kinds["forbidden-knowledge-ontology-identifier"] {
		t.Fatalf("expected forbidden-knowledge-ontology-identifier for the planted projectID param, got %+v", got)
	}
}
