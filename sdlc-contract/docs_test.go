package sdlccontract

import (
	"errors"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// expectedDocNames is the canonical shared SDLC doc-topic set this module
// publishes (planning + agent/lifecycle topics). Add to it ONLY when adding a
// new doc under docs/, and update the plugin callers (weft-local + cloud
// manifests + parity tests) in the same change.
var expectedDocNames = []string{
	"acceptance-criteria",
	"agent-onboarding",
	"agent-supervision",
	"dependency-management",
	"design-documents",
	"planning-workflow",
	"release-deploy-ceremony",
	"release-planning",
	"task-lifecycle",
}

func TestDocNames_ReturnsCanonicalSet(t *testing.T) {
	got := DocNames()
	if len(got) != len(expectedDocNames) {
		t.Fatalf("DocNames() returned %d entries, want %d: got=%v", len(got), len(expectedDocNames), got)
	}
	want := make([]string, len(expectedDocNames))
	copy(want, expectedDocNames)
	sort.Strings(want)
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("DocNames()[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}

func TestDocNames_ReturnsCopy(t *testing.T) {
	a := DocNames()
	a[0] = "MUTATED"
	b := DocNames()
	if b[0] == "MUTATED" {
		t.Fatalf("DocNames() returned shared backing array: subsequent call observed mutation")
	}
}

func TestDocs_ReturnsCopyWithDescriptions(t *testing.T) {
	docs := Docs()
	if len(docs) != len(expectedDocNames) {
		t.Fatalf("Docs() returned %d entries, want %d", len(docs), len(expectedDocNames))
	}
	for _, d := range docs {
		if d.Description == "" {
			t.Errorf("Docs() topic %q has empty description", d.Name)
		}
	}
	docs[0].Name = "MUTATED"
	if Docs()[0].Name == "MUTATED" {
		t.Fatalf("Docs() returned shared backing array: subsequent call observed mutation")
	}
}

func TestReadDoc_ReturnsNonEmptyForEachName(t *testing.T) {
	for _, name := range expectedDocNames {
		t.Run(name, func(t *testing.T) {
			data, err := ReadDoc(name)
			if err != nil {
				t.Fatalf("ReadDoc(%q) returned error: %v", name, err)
			}
			if len(data) == 0 {
				t.Fatalf("ReadDoc(%q) returned empty bytes", name)
			}
		})
	}
}

func TestReadDoc_UnknownName(t *testing.T) {
	_, err := ReadDoc("no-such-topic")
	if !errors.Is(err, ErrUnknownDoc) {
		t.Fatalf("ReadDoc(unknown) error = %v, want ErrUnknownDoc", err)
	}
}

// TestReleasePlanningDoc_SanityContent guards against a wrong-file move: the
// release-planning body names the WSJF prioritization scheme.
func TestReleasePlanningDoc_SanityContent(t *testing.T) {
	data, err := ReadDoc("release-planning")
	if err != nil {
		t.Fatalf("ReadDoc(release-planning): %v", err)
	}
	if !strings.Contains(string(data), "WSJF") {
		t.Fatalf("release-planning.md does not contain WSJF: %.120q", string(data))
	}
}

// TestReleasePlanningDoc_TrackerLayering pins the operator decision that weft
// sits BELOW a team tracker: one external ticket becomes one weft release (or
// epic), and weft neither imports tickets as tasks nor exports tasks as
// tickets. It also pins the sizing step (one release, a release train, or one
// ad hoc job), the ticket:<system>:<id> link convention with GitHub and Linear
// examples, and the release lookup command. These are literal wording guards:
// they assert presence, not what a runtime enforces.
func TestReleasePlanningDoc_TrackerLayering(t *testing.T) {
	data, err := ReadDoc("release-planning")
	if err != nil {
		t.Fatalf("ReadDoc(release-planning): %v", err)
	}
	flat := strings.Join(strings.Fields(strings.ToLower(string(data))), " ")
	for _, phrase := range []string{
		"weft sits below your team tracker",
		"one ticket becomes one weft release",
		"do not import tickets as tasks and do not export weft tasks as tickets",
		"**one release:** a single independently deployable increment",
		"**a release train:** an arc of releases",
		"**a one-off job:** work with no release plan",
		"plan size and execution are separate choices",
		"a bug ticket for a login redirect becomes one release",
		"one release per provider",
		"a one-off data backfill",
		"weft tasks dispatch --placement adhoc",
		"ticket:<system>:<id>",
		"ticket:github:owner/repo#123",
		"ticket:linear:abc-123",
		"weft releases list --label",
	} {
		if !strings.Contains(flat, phrase) {
			t.Errorf("release-planning.md is missing the anchor %q", phrase)
		}
	}
}

// TestReleasePlanningDoc_DeployReviewCost pins the release-size and
// deploy-review-cost section: one complete review must cover the release,
// task count does not predict review size, the cumulative byte and file-count
// measure compares against the reader's own provider report or refusal, a
// range-scoped review counts interleaved commits, and splitting follows the
// before-merge and merged-release rules. The capacity belongs to one provider
// and is not in this repository, so the section must state no byte figure: a
// copied number would drift from the provider it describes.
func TestReleasePlanningDoc_DeployReviewCost(t *testing.T) {
	data, err := ReadDoc("release-planning")
	if err != nil {
		t.Fatalf("ReadDoc(release-planning): %v", err)
	}
	const heading = "### Release Size and Deploy-Review Cost"
	body := string(data)
	start := strings.Index(body, "\n"+heading+"\n")
	if start < 0 {
		t.Fatalf("release-planning.md has no %q heading", heading)
	}
	section := body[start+1+len(heading):]
	if end := strings.Index(section, "\n#"); end >= 0 {
		section = section[:end]
	}
	flat := strings.Join(strings.Fields(strings.ToLower(section)), " ")
	if flat == "" {
		t.Fatalf("%q is empty", heading)
	}
	if strings.Contains(flat, "a few review calls") {
		t.Errorf("%q still says a release may need a few review calls", heading)
	}
	for _, phrase := range []string{
		"one complete release review must cover the release",
		"task count does not predict review size",
		"git diff <base> head | wc -c",
		"changed file count",
		"the limits named in your review provider's most recent size report or refusal",
		"take those limits from your own provider's report, never from a number in this doc",
		"incomplete result names the files it covered and the ones it did not",
		"know your provider's limits from the provider",
		"a range-scoped review counts every first-parent commit in its window, including interleaved commits from other releases",
		"split a release before its tasks merge",
		"never move a completed (merged) task between releases",
		"keep its tasks together and bring the size decision to the operator",
		"about 84 tasks over three weeks",
		"about 60 review calls",
	} {
		if !strings.Contains(flat, phrase) {
			t.Errorf("%q is missing the anchor %q", heading, phrase)
		}
	}
	if m := byteFigure.FindString(section); m != "" {
		t.Errorf("%q states a byte figure %q; the capacity must come from the reader's provider", heading, m)
	}
}

// byteFigure matches a size written as a number with a byte unit.
var byteFigure = regexp.MustCompile(`(?i)\b\d+(\.\d+)?\s*(b|kb|kib|mb|mib|gb|gib|bytes?)\b`)

// TestAgentAndLifecycleDocs_SanityContent guards against a wrong-file move for
// the four agent/lifecycle topics relocated into this module: each body's H1
// heading names the topic, so a swapped file is caught here rather than shipping
// mismatched bodies to both plugins.
func TestAgentAndLifecycleDocs_SanityContent(t *testing.T) {
	cases := map[string]string{
		"task-lifecycle":    "# Task Lifecycle",
		"agent-onboarding":  "# Agent Onboarding",
		"agent-supervision": "# Agent Supervision",
		"planning-workflow": "# Planning Workflow",
	}
	for name, heading := range cases {
		t.Run(name, func(t *testing.T) {
			data, err := ReadDoc(name)
			if err != nil {
				t.Fatalf("ReadDoc(%q): %v", name, err)
			}
			if !strings.Contains(string(data), heading) {
				t.Fatalf("%s.md does not contain heading %q: %.120q", name, heading, string(data))
			}
		})
	}
}

func TestAgentSupervisionDoc_OmitsObsoleteDeferralSentence(t *testing.T) {
	// make verify-bundled-package keeps the staged copy byte-identical to this canonical doc.
	data, err := ReadDoc("agent-supervision")
	if err != nil {
		t.Fatalf("ReadDoc(agent-supervision): %v", err)
	}
	const obsolete = "Until the deploy gate supports audited deferral"
	body := strings.Join(strings.Fields(string(data)), " ")
	for _, sentence := range []string{
		"File a decision request before asking in chat.",
		"If the operator answers another way, settle your own request by ID using their exact words.",
		"The Stop watcher wakes the idle asking session when a request is answered or cancelled.",
	} {
		if !strings.Contains(body, sentence) {
			t.Errorf("missing guidance %q", sentence)
		}
	}
	if strings.Contains(body, obsolete) {
		t.Errorf("agent-supervision.md contains obsolete deploy guidance %q", obsolete)
	}
}

// TestDesignDocumentsTopic_HasContextPrimerSubsection and its siblings were
// relocated here from plugins/weft-local/docs/design_documents_test.go when the
// design-documents body moved into this module (it is now the single source of
// truth). They pin the "Design Is Context Primer" subsection that
// cross-references the core agent-workflow-gates topic.
func TestDesignDocumentsTopic_HasContextPrimerSubsection(t *testing.T) {
	content := readDesignDocs(t)
	want := "## Design Is Context Primer"
	if !strings.Contains(content, want) {
		t.Errorf("design-documents.md missing %q heading", want)
	}
	// This data-only module pins the canonical invocation source. The host
	// documentation tests separately verify both rendered reader surfaces.
	if !strings.Contains(content, `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}`) {
		t.Errorf("design-documents.md missing cross-reference to agent-workflow-gates topic")
	}
}

// TestDesignDocumentsTopic_NamesRealEnforcement replaces a former
// TestDesignDocumentsTopic_NamesV9Enforcement, which REQUIRED this doc to
// carry the anchors of a "v9.1 enforcement: retroactive primers are
// rejected" subsection. That subsection described a check no shipped mode
// performs, so the old test did the worst thing a test can do: it locked in
// the defect, and would have failed anyone who corrected the prose.
// Corrected here.
//
// What is actually enforced: cloud refuses completion while a needs-design
// origin in durable status history has no later approved design and no
// audited clearance (enforced by the installed provider's design gate);
// weft-local gates admission at claim time from the governing process state
// (plugins/weft-local/internal/service/prerequisite_policy.go). Neither
// compares a primer's AttachedAt against the session's StartedAt.
func TestDesignDocumentsTopic_NamesRealEnforcement(t *testing.T) {
	// Collapse all runs of whitespace to single spaces before matching.
	// The doc is hard-wrapped, so a phrase assertion that is sensitive to
	// where the wrap lands is a false negative waiting to happen — the
	// prose would be correct and the test would still fail (it did, on the
	// first run of this test, for "absence is not evidence").
	lower := strings.Join(strings.Fields(strings.ToLower(readDesignDocs(t))), " ")

	// Positive half: the doc must still say what DOES block, per plugin, or
	// the correction just trades over-promising for silence.
	required := []struct {
		phrase string
		why    string
	}{
		{"approved_design_if_required", "weft-local's implementation-start design gate must be named"},
		{"prerequisite policy", "weft-local's real claim-time gate must be described"},
		{"absence is not evidence", "a missing provenance field must never be read as a pass"},
		{"agent-workflow-gates", "the canonical enforcement list lives in that topic"},
	}
	for _, r := range required {
		if !strings.Contains(lower, r.phrase) {
			t.Errorf("design-documents.md missing required truth anchor %q: %s", r.phrase, r.why)
		}
	}

	// Negative half: the retired promises. Restoring any of these re-creates
	// the reliance defect. If enforcement is ever genuinely implemented,
	// delete the specific entry IN THE SAME CHANGE that lands the code.
	forbidden := []struct {
		phrase string
		why    string
	}{
		{"attached to the work session before the session started", "no shipped mode performs this check"},
		{"is **retroactive** and rejected", "no completion gate rejects on attachment ordering"},
		{"aggregates the same check across every task", "the cloud release_shipped composite emits no provenance subcheck"},
	}
	for _, f := range forbidden {
		if strings.Contains(lower, strings.ToLower(f.phrase)) {
			t.Errorf("design-documents.md contains retired false assurance %q: %s", f.phrase, f.why)
		}
	}
}

func TestDesignDocumentsTopic_DiscourageSplittingAcrossAgents(t *testing.T) {
	content := readDesignDocs(t)
	lower := strings.ToLower(content)
	if !strings.Contains(lower, "do not split") && !strings.Contains(lower, "same agent designs") {
		t.Errorf("design-documents.md missing same-agent / non-split guidance")
	}
}

func readDesignDocs(t *testing.T) string {
	t.Helper()
	data, err := ReadDoc("design-documents")
	if err != nil {
		t.Fatalf("ReadDoc(design-documents): %v", err)
	}
	return string(data)
}

// TestReleasePlanningDoc_TrainSelectionGuidance pins the train-selection
// guidance: choosing a train is a decision made before a release is created,
// not a default. The defect it guards is a coordinator creating a new train by
// default because the choice was never framed as one. The instrument is the
// label-filtered release list; an unfiltered enumeration cannot answer the
// question because its pagination contract makes a truncated listing look
// complete.
func TestReleasePlanningDoc_TrainSelectionGuidance(t *testing.T) {
	data, err := ReadDoc("release-planning")
	if err != nil {
		t.Fatalf("ReadDoc(release-planning): %v", err)
	}
	// Collapse whitespace runs and lower-case both sides: the doc is
	// hard-wrapped, so a phrase assertion sensitive to where the wrap lands is
	// a false negative waiting to happen.
	text := strings.Join(strings.Fields(strings.ToLower(string(data))), " ")

	required := []struct {
		phrase string
		why    string
	}{
		{"existing train", "the doc must say to check for a train that already exists"},
		{"mildly prefer", "the calibration is mild preference, not a mandate"},
		{"ask the operator", "an ambiguous choice must be escalated, not defaulted"},
		{"not a prohibition", "a genuinely new arc still gets a new train"},
		{`"label" "\"train:<name>\""`, "the label-filtered list is the instrument named with the advice"},
		{"has_more", "the truncated-listing trap must be warned about"},
		{"returned count, not a total", "count and the array length are not a total"},
		{"unfiltered enumeration is not a substitute", "an unfiltered listing must be rejected as the query"},
	}
	for _, r := range required {
		if !strings.Contains(text, r.phrase) {
			t.Errorf("release-planning.md missing train-selection anchor %q: %s", r.phrase, r.why)
		}
	}
}
