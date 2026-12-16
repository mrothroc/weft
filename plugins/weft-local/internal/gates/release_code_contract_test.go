package gates

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain/reviewtest"
)

func contractFixture() releasecode.Evidence {
	return releasecode.Evidence{Version: 1, Provider: releasecode.Provider{ID: "arbitrary-provider", Source: "installed", Evaluator: "external", EvaluatorVersion: "1", PolicyVersion: "1"}, ProjectID: "project", ReleaseID: "release", AttemptID: "attempt", Complete: true, Reason: "complete evaluation", Root: "/repository", Commit: strings.Repeat("a", 40), Declared: []string{"file.txt"}, Files: []releasecode.File{{Path: "file.txt", SHA256: strings.Repeat("b", 64), Bytes: 2, ApplicableChecks: 1, CompletedChecks: 1}}, Guidance: "certify release"}
}
func contractInput(e releasecode.Evidence) ReleaseDeployInput {
	raw, _ := json.Marshal(e)
	return ReleaseDeployInput{ReleaseID: "release", CodeReview: CodeReviewEvidence{ActiveProvider: transport.PluginIdentity{PluginID: e.ID, DiscoverySource: e.Source}, Required: true, ProjectID: "project", LatestVerdict: "approved", LatestEvidenceJSON: string(raw), DeployRoot: e.Root, DeployCommit: strings.Repeat("a", 40)}}
}
func TestReleaseCodeEvidenceFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		mutate       func(*ReleaseDeployInput)
	}{
		{"absent", "no release-scoped", func(i *ReleaseDeployInput) { i.CodeReview.LatestVerdict = ""; i.CodeReview.LatestEvidenceJSON = "" }},
		{"needs_revision", "needs_revision", func(i *ReleaseDeployInput) { i.CodeReview.LatestVerdict = "needs_revision" }},
		{"incomplete", "incomplete", func(i *ReleaseDeployInput) {
			e, _ := releasecode.Decode(i.CodeReview.LatestEvidenceJSON)
			e.Complete = false
			b, _ := json.Marshal(e)
			i.CodeReview.LatestEvidenceJSON = string(b)
		}},
		{"missing_context", "host runtime context", func(i *ReleaseDeployInput) {
			i.CodeReview.ActiveProvider = transport.PluginIdentity{}
		}},
		{"different_discovery_source", "active review:code provider", func(i *ReleaseDeployInput) {
			i.CodeReview.ActiveProvider.DiscoverySource = "project"
		}},
		{"commit_mismatch", "commit/root mismatch", func(i *ReleaseDeployInput) { i.CodeReview.DeployCommit = strings.Repeat("c", 40) }},
		{"malformed", "invalid", func(i *ReleaseDeployInput) { i.CodeReview.LatestEvidenceJSON = "{" }},
		{"unknown_version", "unsupported evidence version", func(i *ReleaseDeployInput) {
			e, _ := releasecode.Decode(i.CodeReview.LatestEvidenceJSON)
			e.Version = 2
			b, _ := json.Marshal(e)
			i.CodeReview.LatestEvidenceJSON = string(b)
		}},
		{"scope", "scope", func(i *ReleaseDeployInput) { i.CodeReview.ProjectID = "different" }},
		{"read_error", "could not read latest release-scoped code review: storage unavailable", func(i *ReleaseDeployInput) {
			i.CodeReview.ReadError = "storage unavailable"
			i.CodeReview.LatestEvidenceJSON = "{"
		}},
		{"absent_read_error", "could not read latest release-scoped code review: storage unavailable", func(i *ReleaseDeployInput) {
			i.CodeReview.ReadError = "storage unavailable"
			i.CodeReview.LatestVerdict = ""
			i.CodeReview.LatestEvidenceJSON = ""
		}},
		{"roster", "partial", func(i *ReleaseDeployInput) {
			e, _ := releasecode.Decode(i.CodeReview.LatestEvidenceJSON)
			e.Files = nil
			b, _ := json.Marshal(e)
			i.CodeReview.LatestEvidenceJSON = string(b)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := contractInput(contractFixture())
			tc.mutate(&input)
			violations, _ := runCodeReviewEvidenceCheck(input)
			if !hasBlockingViolation(violations) {
				t.Fatalf("fail-closed %s guard admitted evidence: %+v", tc.name, violations)
			}
			if !strings.Contains(violations[0].Description, tc.reason) || !strings.Contains(violations[0].Description, "weft code review --project-id") {
				t.Fatalf("wrong refusal for %s: %+v", tc.name, violations)
			}
			description := violations[0].Description
			if tc.name == "needs_revision" || tc.name == "incomplete" {
				for _, want := range []string{"(reviewed " + strings.Repeat("a", 40) + ")", "--code-files '[\"file.txt\"]'", "--guidance 'certify release'"} {
					if !strings.Contains(description, want) {
						t.Fatalf("rerun lost recorded evidence for %s: missing %q in %s", tc.name, want, description)
					}
				}
			}
			if strings.Contains(tc.name, "read_error") && (strings.Contains(description, "has no release-scoped") || strings.Contains(description, "unexpected end of JSON")) {
				t.Fatalf("read failure masked as absence/JSON error: %s", description)
			}

		})
	}
	if got, _ := runCodeReviewEvidenceCheck(contractInput(contractFixture())); len(got) != 0 {
		t.Fatalf("complete external provider refused: %+v", got)
	}
}
func TestReleaseCodeRerunText(t *testing.T) {
	e := contractFixture()
	input := contractInput(e)
	want := "Code review does not certify deploy commit " + strings.Repeat("a", 40) + " (reviewed " + strings.Repeat("a", 40) + "). At that commit, re-run: weft code review --project-id project --release-id release --code-files '[\"file.txt\"]' --root '/repository' --guidance 'certify release'. Include the complete related file set in one review."
	if got := codeReviewRerun(input, e); got != want {
		t.Fatalf("rerun text: %q want %q", got, want)
	}
}

// Existing fingerprint tests provide a valid contract independent of their advisory SHAs.
func withCompleteReviewContract(out gate.StageOutput) gate.StageOutput {
	input := out.Data.(ReleaseDeployInput)
	if input.CodeReview.Required && input.CodeReview.LatestVerdict == "approved" {
		e := contractFixture()
		e.ReleaseID = input.ReleaseID
		e.Root, _ = filepath.EvalSymlinks(input.Resolution.Roots[0])
		e.Commit, _ = releasecode.Head(context.Background(), e.Root)
		a, v := reviewtest.Static(e, "gates")
		raw, _ := json.Marshal(v)
		input.CodeReview.ActiveProviderComponent = "gates"
		input.CodeReview.HasAttempts = true
		input.CodeReview.Attempts = []model.ReleaseReviewAttempt{a}
		input.CodeReview.AttemptResults = map[string]*model.ReviewResult{a.ResultID: {ID: a.ResultID, EvidenceJSON: string(raw), FindingsJSON: "[]", Verdict: v.Disposition, SourceSHA: input.CodeReview.LatestSourceSHA}}
		input.CodeReview.ProjectID = e.ProjectID
		input.CodeReview.ActiveProvider = transport.PluginIdentity{PluginID: e.ID, DiscoverySource: e.Source}
		input.CodeReview.LatestEvidenceJSON = string(raw)
		input.CodeReview.DeployRoot = e.Root
		input.CodeReview.DeployCommit = e.Commit
		out.Data = input
	}
	return out
}

func TestReleaseCodeRerunMissingReleasePlaceholder(t *testing.T) {
	if got := codeReviewRerun(ReleaseDeployInput{}, releasecode.Evidence{}); !strings.Contains(got, "--release-id <release-id> --code-files") {
		t.Fatalf("missing release placeholder: %s", got)
	}
}

func TestReleaseCodeEvidenceTrailingDeployRootSeparator(t *testing.T) {
	input := contractInput(contractFixture())
	input.CodeReview.DeployRoot += string(filepath.Separator)
	if got, _ := runCodeReviewEvidenceCheck(input); len(got) != 0 {
		t.Fatalf("equivalent deploy root refused: %+v", got)
	}
}

func TestReleaseCodeReviewInvalidApprovalStillWarnsOnStaleFingerprint(t *testing.T) {
	input := contractInput(contractFixture())
	input.CodeReview.DeployCommit = strings.Repeat("c", 40)
	input.CodeReview.ReleaseSourceSHA = "release"
	input.CodeReview.LatestSourceSHA = "review"
	violations, _ := runCodeReviewEvidenceCheck(input)
	if len(violations) != 2 || violations[0].Type != "code_review" || violations[1].Type != "code_review_stale" || !hasBlockingViolation(violations) {
		t.Fatalf("expected invalid review refusal and stale fingerprint warning, got %+v", violations)
	}
}
