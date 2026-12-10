package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestCLI_Knowledge_RelateAndList is the CL1 acceptance test: `weft knowledge
// relate` succeeds in local mode (creates a relationship via the proxy
// transport), `weft knowledge context` lists it back, and `weft knowledge get`
// exposes the retained target's retirement state to an old-ID citation reader.
func TestCLI_Knowledge_RelateAndList(t *testing.T) {
	db := e2eutil.TestDB(t)

	projectOut, projectErr, err := e2eutil.RunCLI(t, db,
		"projects", "create", "--name", "Knowledge Supersession CLI Project",
	)
	if err != nil {
		t.Fatalf("create project: %v\nstderr: %s", err, projectErr)
	}
	var project struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(projectOut), &project); err != nil {
		t.Fatalf("parse project create output %q: %v", projectOut, err)
	}

	createDecision := func(title, description string) string {
		t.Helper()
		stdout, stderr, createErr := e2eutil.RunCLI(t, db,
			"knowledge", "decide",
			"--project-id", project.ID,
			"--title", title,
			"--description", description,
			"--rationale", "CLI supersession e2e coverage",
			"--decided-by", "agent",
		)
		if createErr != nil {
			t.Fatalf("knowledge decide %q: %v\nstderr: %s", title, createErr, stderr)
		}
		var decision struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(stdout), &decision); err != nil {
			t.Fatalf("parse knowledge decide output %q: %v", stdout, err)
		}
		if decision.ID == "" {
			t.Fatalf("knowledge decide returned an empty ID: %q", stdout)
		}
		return decision.ID
	}

	oldID := createDecision("Original CLI Decision", "Body retained after CLI supersession")
	replacementID := createDecision("Replacement CLI Decision", "Current answer")

	// Create a supersession between existing decisions. The source is the
	// replacement and the target is the retained old decision.
	relateOut, stderr, err := e2eutil.RunCLI(t, db,
		"knowledge", "relate",
		"--source-id", replacementID,
		"--source-type", "decision",
		"--target-id", oldID,
		"--target-type", "decision",
		"--relation-type", "supersedes",
	)
	if err != nil {
		t.Fatalf("knowledge relate should succeed in local mode: %v\nstderr: %s", err, stderr)
	}

	var created struct {
		ID           string `json:"id"`
		SourceID     string `json:"source_id"`
		TargetID     string `json:"target_id"`
		RelationType string `json:"relation_type"`
	}
	if err := json.Unmarshal([]byte(relateOut), &created); err != nil {
		t.Fatalf("parse relate output %q: %v", relateOut, err)
	}
	if created.ID == "" {
		t.Errorf("relate should return a relationship ID, got: %q", relateOut)
	}
	if created.SourceID != replacementID || created.TargetID != oldID {
		t.Errorf("relate returned wrong endpoints, got: %q", relateOut)
	}
	if created.RelationType != "supersedes" {
		t.Errorf("relate returned wrong relation_type, got: %q", relateOut)
	}

	// List relationships for the source entity via context. The created
	// relationship must come back.
	contextOut, stderr, err := e2eutil.RunCLI(t, db,
		"knowledge", "context",
		"--entity-id", replacementID,
		"--entity-type", "decision",
	)
	if err != nil {
		t.Fatalf("knowledge context should succeed in local mode: %v\nstderr: %s", err, stderr)
	}
	var listed struct {
		Relationships []struct {
			ID           string `json:"id"`
			RelationType string `json:"relation_type"`
		} `json:"relationships"`
	}
	if err := json.Unmarshal([]byte(contextOut), &listed); err != nil {
		t.Fatalf("parse context output %q: %v", contextOut, err)
	}
	found := false
	for _, rel := range listed.Relationships {
		if rel.ID == created.ID {
			found = true
			if rel.RelationType != "supersedes" {
				t.Errorf("listed relationship has wrong relation_type: %q", contextOut)
			}
		}
	}
	if !found {
		t.Errorf("context should list the created relationship %s, got: %q", created.ID, contextOut)
	}

	// A reader holding only the old citation ID sees that the retained decision
	// is retired and can follow the forward pointer to the replacement.
	getOut, stderr, err := e2eutil.RunCLI(t, db,
		"knowledge", "get", "--decision-id", oldID,
	)
	if err != nil {
		t.Fatalf("knowledge get old decision should succeed: %v\nstderr: %s", err, stderr)
	}
	var oldDecision struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Description  string `json:"description"`
		Status       string `json:"status"`
		SupersededBy string `json:"superseded_by"`
	}
	if err := json.Unmarshal([]byte(getOut), &oldDecision); err != nil {
		t.Fatalf("parse knowledge get output %q: %v", getOut, err)
	}
	if oldDecision.ID != oldID || oldDecision.Title != "Original CLI Decision" ||
		oldDecision.Description != "Body retained after CLI supersession" {
		t.Errorf("knowledge get should return the retained old decision, got: %q", getOut)
	}
	if oldDecision.Status != "superseded" {
		t.Errorf("old decision status = %q, want superseded; output: %q", oldDecision.Status, getOut)
	}
	if oldDecision.SupersededBy != replacementID {
		t.Errorf("old decision superseded_by = %q, want %q; output: %q", oldDecision.SupersededBy, replacementID, getOut)
	}
}

func TestCLI_Knowledge_Search(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Reads require an existing store; initialize it without adding knowledge.
	if _, stderr, err := e2eutil.RunCLI(t, db, "projects", "create", "--name", "Empty Knowledge Corpus"); err != nil {
		t.Fatalf("initialize store: %v\nstderr: %s", err, stderr)
	}

	// Search reaches the plugin over the proxy transport and returns an empty
	// result set for a fresh store (no PROVIDER_UNAVAILABLE).
	stdout, stderr, err := e2eutil.RunCLI(t, db, "knowledge", "search", "--all-projects", "--query", "test")
	if err != nil {
		t.Fatalf("knowledge search should succeed in local mode: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "items") {
		t.Errorf("search output should contain a result envelope, got: %q", stdout)
	}
	var result struct {
		CorpusSize int    `json:"corpus_size"`
		Message    string `json:"message"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("search output should be JSON: %v; output: %q", err, stdout)
	}
	if result.CorpusSize != 0 || !strings.Contains(result.Message, "has not reached the search projection") {
		t.Errorf("search disclosure = corpus_size %d, message %q; want empty-corpus projection guidance", result.CorpusSize, result.Message)
	}
}

func TestCLI_Knowledge_History(t *testing.T) {
	root := e2eutil.InitializedProject(t)
	state := filepath.Join(root, ".weft")
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(state, "sdlc.db")

	// The canonical absent store has no history for the requested decision.
	stdout, stderr, err := e2eutil.RunCLIInDir(t, db, root, "knowledge", "history", "--decision-id", "dec-test-001")
	if err != nil {
		t.Fatalf("knowledge history should succeed in local mode: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "items") {
		t.Errorf("history output should contain an items envelope, got: %q", stdout)
	}
	var historyEnvelope struct {
		Items      []json.RawMessage `json:"items"`
		Pagination struct {
			HasMore bool `json:"has_more"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal([]byte(stdout), &historyEnvelope); err != nil {
		t.Fatalf("history output should be JSON: %v; output: %q", err, stdout)
	}
	if historyEnvelope.Items == nil {
		t.Errorf("history output should carry an items array, got: %q", stdout)
	}
	if historyEnvelope.Pagination.HasMore {
		t.Errorf("empty history should report has_more=false, got: %q", stdout)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("history should leave the store absent: %v", err)
	}
}

// TestCLI_Knowledge_Decide is the local-mode contract: knowledge.decide creates
// a decision in the local decision store (the same persistence path as
// decisions.create), then the decision is retrievable via knowledge search.
func TestCLI_Knowledge_Decide(t *testing.T) {
	db := e2eutil.TestDB(t)

	// Create a project first (decisions require a real project_id FK).
	projOut, projErr, err := e2eutil.RunCLI(t, db, "projects", "create", "--name", "Knowledge CLI Project")
	if err != nil {
		t.Fatalf("create project: %v\nstderr: %s", err, projErr)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(projOut), &proj); err != nil {
		t.Fatalf("project create output should be JSON, got %v for %q", err, projOut)
	}

	stdout, stderr, err := e2eutil.RunCLI(t, db,
		"knowledge", "decide",
		"--project-id", proj.ID,
		"--title", "Use PostgreSQL",
		"--description", "Choose PostgreSQL for persistence",
		"--rationale", "Better relational support",
		"--decided-by", "human",
		"--alternatives", "a,b",
	)
	if err != nil {
		t.Fatalf("knowledge decide should succeed in local mode: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "Use PostgreSQL") {
		t.Errorf("decide output should echo the created decision, got: %q", stdout)
	}

	var decision struct {
		ID           string
		Alternatives []string
	}
	if err := json.Unmarshal([]byte(stdout), &decision); err != nil {
		t.Fatal(err)
	}
	getOut, getErr, err := e2eutil.RunCLI(t, db, "knowledge", "get", "--decision-id", decision.ID)
	if err != nil {
		t.Fatalf("knowledge get: %v: %s", err, getErr)
	}
	var stored struct {
		Alternatives []string
	}
	if err := json.Unmarshal([]byte(getOut), &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Alternatives) != 2 || stored.Alternatives[0] != "a" || stored.Alternatives[1] != "b" {
		t.Fatalf("stored alternatives: %#v", stored.Alternatives)
	}

	// The decision persisted: knowledge search finds it.
	searchOut, searchErr, err := e2eutil.RunCLI(t, db, "knowledge", "search", "--project-id", proj.ID, "--query", "PostgreSQL")
	if err != nil {
		t.Fatalf("knowledge search after decide should succeed: %v\nstderr: %s", err, searchErr)
	}
	if !strings.Contains(searchOut, "Use PostgreSQL") {
		t.Errorf("search should find the decision created via knowledge decide, got: %q", searchOut)
	}
}

func TestCLI_Knowledge_Help(t *testing.T) {
	stdout, _, err := e2eutil.RunCLI(t, e2eutil.TestDB(t), "knowledge", "--help")
	if err != nil {
		t.Fatalf("knowledge --help failed: %v", err)
	}
	for _, sub := range []string{"decide", "get", "search", "relate", "context", "history"} {
		if !strings.Contains(stdout, sub) {
			t.Errorf("help should list subcommand %q, got: %q", sub, stdout)
		}
	}
	if strings.Contains(stdout, "patterns") {
		t.Errorf("help should NOT list the removed 'patterns' subcommand, got: %q", stdout)
	}
}

func TestCLI_KnowledgeRefusesRetiredFlags(t *testing.T) {
	db := e2eutil.TestDB(t)
	// Reach flag validation past the read guard with an initialized test store.
	if _, stderr, err := e2eutil.RunCLI(t, db, "projects", "create", "--name", "Retired Flag Validation"); err != nil {
		t.Fatalf("initialize store: %v\nstderr: %s", err, stderr)
	}
	// `--yes` stays retired: the compatibility flag is gone from the schema and
	// the plugin's parameter contract, so it must keep failing loudly.
	if _, stderr, err := e2eutil.RunCLI(t, db, "knowledge", "search", "--query", "probe", "--yes"); err == nil || !strings.Contains(stderr, "unknown flag: --yes") {
		t.Fatalf("expected nonzero named refusal for --yes: err=%v stderr=%s", err, stderr)
	}

	// This arm previously asserted that `--type` was refused with
	// "unknown flag: --type". That assertion was correct while the parameter
	// baseline in plugins/weft-local/internal/paramcontract/baseline.go still
	// suppressed knowledge.search.type (and knowledge.decide.type) from the
	// advertised schema. Retiring that suppression wired the parameter: the
	// handler's local knowledgeParams struct now tags
	// the field `type` instead of `decision_type`, so the flag is advertised and
	// must WORK. Asserting refusal would now be asserting the defect the task
	// fixed, so the arm is a positive control instead of a deletion.
	stdout, stderr, err := e2eutil.RunCLI(t, db, "knowledge", "search", "--all-projects", "--query", "probe", "--type", "technical")
	if err != nil {
		t.Fatalf("knowledge search --type should now succeed: err=%v stderr=%s", err, stderr)
	}
	if strings.Contains(stderr, "unknown flag") {
		t.Errorf("--type must be a real flag on knowledge search, got stderr: %s", stderr)
	}
	if stdout == "" {
		t.Errorf("knowledge search --type returned no output")
	}
}
