package releasecode

import (
	"encoding/json"
	"strings"
	"testing"
)

// historicalV1Row is a literal stored V1 release evidence row, captured before
// the V2 contract existed. Decoding and validating it must not change.
const historicalV1Row = `{"evidence_version":1,"provider_id":"weft-local","source_tier":"bundled","evaluator_kind":"static","evaluator_version":"1","policy_version":"2","project_id":"p","release_id":"r","attempt_id":"a1","complete":true,"root":"/repository","reviewed_commit_sha":"` + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + `","declared_files":["file.txt"],"evaluated_files":[{"path":"file.txt","bytes":0,"sha256":"` + "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" + `","applicable_checks":1,"completed_checks":1}],"reason":"complete evaluation","guidance":"","focus":"","actor":"evaluator/system","score":0}`

func TestHistoricalV1DecodeUnchanged(t *testing.T) {
	e, err := Decode(historicalV1Row)
	if err != nil {
		t.Fatalf("decode V1 row: %v", err)
	}
	if e.Version != 1 || e.ProjectID != "p" || e.ReleaseID != "r" || !e.Complete {
		t.Fatalf("unexpected V1 decode: %+v", e)
	}
	if err := e.Validate("p", "r"); err != nil {
		t.Fatalf("validate V1 row: %v", err)
	}
}

func completeV2() EvidenceV2 {
	return EvidenceV2{
		Version:       Version2,
		AttemptID:     "attempt-1",
		Slot:          "static",
		ProjectID:     "p",
		ReleaseID:     "r",
		RequestSHA256: strings.Repeat("a", 64),
		PolicySHA256:  strings.Repeat("b", 64),
		Owner:         Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"},
		Provider:      Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"},
		Adapter:       Adapter{Version: "1", ConfigSHA256: strings.Repeat("c", 64)},
		ReviewerID:    "weft-local-static",
		TrustKind:     "deterministic",
		Summary:       "static checks complete",
		Disposition:   DispositionStructural,
		Complete:      true,
		Coverage:      Coverage{Structural: true, Applicable: 3, Completed: 3},
		Findings:      []EvidenceFinding{},
	}
}

func TestEvidenceV2Validate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*EvidenceV2)
		verify string
		want   bool
	}{
		{"accept", func(e *EvidenceV2) {}, DispositionStructural, true},
		{"wrong_version", func(e *EvidenceV2) { e.Version = 1 }, DispositionStructural, false},
		{"missing_request_digest", func(e *EvidenceV2) { e.RequestSHA256 = "" }, DispositionStructural, false},
		{"missing_policy_digest", func(e *EvidenceV2) { e.PolicySHA256 = "nope" }, DispositionStructural, false},
		{"verdict_mismatch", func(e *EvidenceV2) {}, DispositionApproved, false},
		{"bad_coverage_partial", func(e *EvidenceV2) { e.Coverage.Completed = 1 }, DispositionStructural, false},
		{"bad_coverage_zero", func(e *EvidenceV2) { e.Coverage.Applicable = 0; e.Coverage.Completed = 0 }, DispositionStructural, false},
		{"unknown_disposition", func(e *EvidenceV2) { e.Disposition = "maybe" }, "", false},
		{"missing_summary", func(e *EvidenceV2) { e.Summary = "" }, DispositionStructural, false},
		{"missing_identity", func(e *EvidenceV2) { e.ReviewerID = "" }, DispositionStructural, false},
		{"missing_adapter", func(e *EvidenceV2) { e.Adapter = Adapter{} }, DispositionStructural, false},
		{"bad_owner", func(e *EvidenceV2) { e.Owner.Component = "" }, DispositionStructural, false},
		{"bad_provider", func(e *EvidenceV2) { e.Provider.DiscoverySource = "invented" }, DispositionStructural, false},
		{"unknown_severity", func(e *EvidenceV2) {
			e.Findings = []EvidenceFinding{{Severity: "BLOCKER", File: "a.txt", Message: "m"}}
		}, DispositionStructural, false},
		{"external_structural", func(e *EvidenceV2) { e.TrustKind = "external" }, DispositionStructural, false},
		// With judged coverage, the trust-kind rule is the only check that
		// refuses a structural pass from a non-deterministic reviewer.
		{"external_structural_judged_coverage", func(e *EvidenceV2) { e.TrustKind = "external"; e.Coverage = Coverage{} }, DispositionStructural, false},
		{"human_structural_judged_coverage", func(e *EvidenceV2) { e.TrustKind = "human"; e.Coverage = Coverage{} }, DispositionStructural, false},
		{"structured_cannot_be_unable", func(e *EvidenceV2) {
			e.Disposition = DispositionUnable
		}, DispositionUnable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := completeV2()
			tc.change(&e)
			err := e.Validate("p", "r", tc.verify)
			if got := err == nil; got != tc.want {
				t.Fatalf("Validate = %v, want accept=%t", err, tc.want)
			}
		})
	}
}

func TestEvidenceV2JudgedCoverage(t *testing.T) {
	e := completeV2()
	e.Disposition = DispositionApproved
	e.TrustKind = "external"
	e.ReviewerID = "codex-reviewer"
	e.Model = "review-model"
	e.Summary = "judged"
	e.Coverage = Coverage{}
	if err := e.Validate("p", "r", DispositionApproved); err != nil {
		t.Fatalf("judged verdict rejected: %v", err)
	}
	// A judged verdict that claims structural counts is refused.
	e.Coverage = Coverage{Structural: true, Applicable: 1, Completed: 1}
	if err := e.Validate("p", "r", DispositionApproved); err == nil {
		t.Fatal("judged verdict with structural coverage accepted")
	}
}

func TestEvidenceV2Inability(t *testing.T) {
	e := EvidenceV2{
		Version:       Version2,
		AttemptID:     "attempt-2",
		Slot:          "codex",
		ProjectID:     "p",
		ReleaseID:     "r",
		RequestSHA256: strings.Repeat("a", 64),
		PolicySHA256:  strings.Repeat("b", 64),
		Owner:         Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"},
		Provider:      Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"},
		Adapter:       Adapter{Version: "1", ConfigSHA256: strings.Repeat("c", 64)},
		Disposition:   DispositionUnable,
		Reason:        "reviewer timed out",
		Findings:      []EvidenceFinding{},
	}
	// An inability may lack a verified identity or model.
	if err := e.Validate("p", "r", DispositionUnable); err != nil {
		t.Fatalf("inability rejected: %v", err)
	}
	e.Reason = ""
	if err := e.Validate("p", "r", DispositionUnable); err == nil {
		t.Fatal("inability without a reason accepted")
	}
	e.Reason = "timed out"
	e.Findings = []EvidenceFinding{{Severity: "HIGH", File: "a.txt", Message: "m"}}
	if err := e.Validate("p", "r", DispositionUnable); err == nil {
		t.Fatal("inability with findings accepted")
	}
}

func TestFindingsNormalizeUncategorized(t *testing.T) {
	e := completeV2()
	e.Findings = []EvidenceFinding{{Severity: "HIGH", File: "a.txt", Message: "m", Category: ""}}
	e.Normalize()
	if e.Findings[0].Category != UncategorizedCategory {
		t.Fatalf("category = %q, want %q", e.Findings[0].Category, UncategorizedCategory)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeReviewEvidence(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Findings[0].Category != UncategorizedCategory {
		t.Fatalf("stored category = %q", decoded.Findings[0].Category)
	}
}

func TestEvidenceFindingRefStability(t *testing.T) {
	object := json.RawMessage(`{"severity":"HIGH",  "file":"a.txt", "message":"m"}`)
	ref, err := EvidenceFindingRef("codex", "attempt-9", "result-7", 2, object)
	if err != nil {
		t.Fatal(err)
	}
	want := "v2:codex:attempt-9:v1:result-7:2:" + Hash([]byte(`{"severity":"HIGH","file":"a.txt","message":"m"}`))
	if ref != want {
		t.Fatalf("ref = %q, want %q", ref, want)
	}
	spaced := json.RawMessage("{\n  \"severity\": \"HIGH\",\n  \"file\": \"a.txt\",\n  \"message\": \"m\"\n}")
	again, err := EvidenceFindingRef("codex", "attempt-9", "result-7", 2, spaced)
	if err != nil {
		t.Fatal(err)
	}
	if again != ref {
		t.Fatalf("ref not stable under whitespace change: %q vs %q", again, ref)
	}
}

func staticRefusalV2() EvidenceV2 {
	e := completeV2()
	e.ReviewerID = "weft-local-static"
	e.Summary = "static checks found blocking findings"
	e.Disposition = DispositionNeedsRevision
	e.Coverage = Coverage{Structural: true, Applicable: 2, Completed: 2}
	e.Findings = []EvidenceFinding{{Severity: "HIGH", File: "a.go", Message: "blocking"}}
	return e
}

// A deterministic reviewer records structural_precondition_passed on a complete
// pass and a needs_revision/rejected refusal with its completed structural
// counts; only external and human reviewers may approve.
func TestEvidenceV2DeterministicRefusalAccepted(t *testing.T) {
	refusal := staticRefusalV2()
	if err := refusal.Validate("p", "r", DispositionNeedsRevision); err != nil {
		t.Fatalf("deterministic needs_revision refused: %v", err)
	}
	rejected := refusal
	rejected.Disposition = DispositionRejected
	if err := rejected.Validate("p", "r", DispositionRejected); err != nil {
		t.Fatalf("deterministic rejected refused: %v", err)
	}
}

func TestEvidenceV2DeterministicCannotApprove(t *testing.T) {
	e := completeV2()
	e.Disposition = DispositionApproved
	e.Coverage = Coverage{}
	if err := e.Validate("p", "r", DispositionApproved); err == nil {
		t.Fatal("deterministic approval accepted")
	}
}

func inabilityV2() EvidenceV2 {
	return EvidenceV2{
		Version:       Version2,
		AttemptID:     "attempt-2",
		Slot:          "codex",
		ProjectID:     "p",
		ReleaseID:     "r",
		RequestSHA256: strings.Repeat("a", 64),
		PolicySHA256:  strings.Repeat("b", 64),
		Owner:         Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"},
		Provider:      Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"},
		Adapter:       Adapter{Version: "1", ConfigSHA256: strings.Repeat("c", 64)},
		Disposition:   DispositionUnable,
		Reason:        "reviewer timed out",
		Findings:      []EvidenceFinding{},
	}
}

func TestEvidenceV2InabilityRejectsReusedFrom(t *testing.T) {
	e := inabilityV2()
	e.ReusedFrom = "result-1"
	if err := e.Validate("p", "r", DispositionUnable); err == nil {
		t.Fatal("inability with reused_from accepted")
	}
}

func TestEvidenceV2ReusedFromFormat(t *testing.T) {
	e := staticRefusalV2()
	e.ReusedFrom = "  result-1  "
	if err := e.Validate("p", "r", DispositionNeedsRevision); err == nil {
		t.Fatal("untrimmed reused_from accepted")
	}
	e.ReusedFrom = "result-1"
	if err := e.Validate("p", "r", DispositionNeedsRevision); err != nil {
		t.Fatalf("trimmed reused_from rejected: %v", err)
	}
}

func TestEvidenceFindingRefRejectsBadIdentity(t *testing.T) {
	object := json.RawMessage(`{"severity":"HIGH","file":"a.go","message":"m"}`)
	if _, err := EvidenceFindingRef("codex", "attempt", "", 1, object); err == nil {
		t.Fatal("empty result id accepted")
	}
	if _, err := EvidenceFindingRef("codex", "attempt", "result-1", 0, object); err == nil {
		t.Fatal("zero finding index accepted")
	}
}
