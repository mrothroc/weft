//go:build unix

package gateevidence_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/evidencefixture"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

func TestVerificationManagedRunEvidence(t *testing.T) {
	runEvidenceFourArms(t, gatecatalog.Verification)
}

func TestAcceptanceCheckManagedRunEvidence(t *testing.T) {
	runEvidenceFourArms(t, gatecatalog.AcceptanceCheck)
	t.Run("real_committed_change_with_no_named_paths", func(t *testing.T) {
		observed, runErr := runEvidenceManaged(t, gatecatalog.AcceptanceCheck, "Committed the requested result locally.", true,
			"strutil.Reverse reverses multi-byte inputs by rune.")
		if len(observed.evaluations) != 1 {
			t.Fatalf("want one acknowledged acceptance evaluation, got %+v", observed.evaluations)
		}
		record := observed.evaluations[0]
		if record.Outcome != executor.GateEvaluationOutcomeNotApplicable || record.Passed || record.EvaluatedPass != nil ||
			record.PolicyAction != "continue" || !strings.HasPrefix(record.GateReason, "AC not evaluated.") || len(record.Violations) != 0 {
			body, err := json.Marshal(record)
			t.Fatalf("want a non-passing acceptance skip, got %s (encode error: %v)", body, err)
		}
		var handled *executor.HandledRunError
		if observed.err != nil || !observed.result.IsNotApplicable() || !observed.result.PermitsAdvance() ||
			observed.result.EvaluationSkipped || observed.result.Reason != record.GateReason {
			t.Fatalf("want a valid applicability verdict through the protocol: %+v protocolErr=%v", observed.result, observed.err)
		}
		if !errors.As(runErr, &handled) || handled.Reason != executor.EscalationReasonNoEvaluatedGatePass {
			t.Fatalf("want %s after the acceptance-only edge continued, got %v", executor.EscalationReasonNoEvaluatedGatePass, runErr)
		}
	})
}

func TestAcceptanceCheckManagedGoEvidence(t *testing.T) {
	runEvidenceEnvironment(t)
	for _, name := range []string{"TestAnswer", "TestReverse"} {
		t.Run(name, func(t *testing.T) {
			observed, err := runEvidenceStore(t, "adhoc", gatecatalog.AcceptanceCheck, "Committed the requested result locally.", true, nil, true, name+" covers multi-byte inputs. go test ./... exits 0.")
			if observed.err != nil || len(observed.evaluations) != 1 {
				t.Fatalf("gate before verdict: %v, %v", observed.err, err)
			}
			row := observed.evaluations[0]
			want := name == "TestAnswer"
			if row.Passed != want || row.Outcome == executor.GateEvaluationOutcomeNotApplicable || !strings.Contains(row.GateReason, name) || want && (err != nil || row.EvaluatedPass == nil || !*row.EvaluatedPass) {
				t.Fatalf("unexpected acceptance audit: %+v, %v", row, err)
			}
		})
	}
}

func TestAcceptanceCheckAdhocNoChange(t *testing.T) {
	runEvidenceEnvironment(t)
	for _, changed := range []bool{false, true} {
		artifact := runEvidenceBlock(evidencefixture.ValidRunEvidencePayload)
		if changed {
			artifact = "Committed the requested result locally."
		}
		observed, err := runEvidenceManagedAtPlacement(t, "adhoc", gatecatalog.AcceptanceCheck, artifact, changed, "Update result/answer.txt.")
		if err != nil || observed.complete.WorkspaceResultRef == nil || observed.complete.NoChange == changed {
			t.Fatalf("ad hoc result changed=%t: Complete=%+v error=%v", changed, observed.complete, err)
		}
	}
}

func TestDocsCurrentManagedRunEvidence(t *testing.T) {
	runEvidenceFourArms(t, gatecatalog.DocsCurrent)
}

func runEvidenceFourArms(t *testing.T, name string) {
	t.Helper()
	runEvidenceEnvironment(t)
	var committedAC []string
	if name == gatecatalog.AcceptanceCheck {
		committedAC = []string{"Update result/answer.txt."}
	}
	t.Run("empty", func(t *testing.T) {
		observed, runErr := runEvidenceManaged(t, name, "", false)
		if observed.err != nil {
			t.Fatalf("empty run failed at protocol/harness instead of a verdict: %v", observed.err)
		}
		if observed.result.Passed {
			t.Fatalf("empty managed run unexpectedly approved by %s (no payload; no commits since allocation)", name)
		}
		if !runEvidenceHasViolation(observed.result, "completion_evidence", "") {
			t.Fatalf("empty run refusal omitted completion_evidence: %+v; runErr=%v", observed.result, runErr)
		}
	})
	// A managed run that committed a real change must not also declare no
	// change; the contradiction refuses through the same evidence path.
	t.Run("committed_change_with_no_change_block", func(t *testing.T) {
		observed, runErr := runEvidenceManaged(t, name, runEvidenceBlock(evidencefixture.ValidRunEvidencePayload), true, committedAC...)
		if observed.err != nil {
			t.Fatalf("contradicted run failed at protocol/harness instead of a verdict: %v", observed.err)
		}
		if observed.result.Passed {
			t.Fatalf("committed change with a no-change block unexpectedly approved by %s: %+v", name, observed.result)
		}
		const message = "managed run committed changes but also printed a no-change block: remove the <weft-no-change> block when the task's files changed"
		if !runEvidenceHasViolation(observed.result, "completion_evidence", message) {
			t.Fatalf("contradicted run refusal omitted the contradiction message at %s: %+v; runErr=%v", name, observed.result, runErr)
		}
	})
	t.Run("valid_no_change", func(t *testing.T) {
		observed, runErr := runEvidenceManaged(t, name, runEvidenceBlock(evidencefixture.ValidRunEvidencePayload), false)
		if observed.err != nil || !observed.result.Passed || runErr != nil {
			t.Fatalf("valid no-change payload was not accepted by %s: passed=%t protocolErr=%v runErr=%v", name, observed.result.Passed, observed.err, runErr)
		}
		if observed.complete.NoChange != (name == gatecatalog.AcceptanceCheck) || observed.complete.WorkspaceResultRef == nil {
			t.Fatalf("Complete for %s did not preserve the validated no-change outcome: %+v", name, observed.complete)
		}
	})
	t.Run("malformed_or_empty", func(t *testing.T) {
		for _, invalid := range runEvidenceInvalidArtifacts() {
			t.Run(invalid.name, func(t *testing.T) {
				observed, runErr := runEvidenceManaged(t, name, invalid.artifact, invalid.change)
				var protocol *transport.ProtocolError
				if observed.err != nil {
					if !errors.As(observed.err, &protocol) || protocol.Details["error_kind"] != "malformed_evidence" {
						t.Fatalf("invalid payload failed outside its evidence contract: protocolErr=%v runErr=%v", observed.err, runErr)
					}
					if strings.Contains(protocol.Message, "strict-json-v1 upgrade required") {
						t.Fatalf("malformed no-change block reported as a strict-json upgrade: %v", protocol.Message)
					}
					if invalid.rule != "" {
						if !strings.Contains(protocol.Message, "<weft-no-change>") {
							t.Fatalf("malformed no-change block error did not name the block: %v", protocol.Message)
						}
						if !strings.Contains(protocol.Message, invalid.rule) {
							t.Fatalf("malformed no-change block error omitted strict rule %q: %v", invalid.rule, protocol.Message)
						}
					}
					return
				}
				if observed.result.Passed {
					t.Fatalf("malformed/empty no-change payload unexpectedly approved by %s: case=%s", name, invalid.name)
				}
			})
		}
	})
	t.Run("malformed_block_with_commit_is_correctable", func(t *testing.T) {
		for _, tc := range []struct{ name, payload, rule string }{
			{"unknown_field", strings.TrimSuffix(evidencefixture.ValidRunEvidencePayload, "}") + `,"extra":"ignore"}`, "unknown_field"},
			{"placeholder_name", strings.Replace(evidencefixture.ValidRunEvidencePayload, "Inspect answer.txt", "placeholder", 1), ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				observed, runErr := runEvidenceManaged(t, name, runEvidenceBlock(tc.payload), true, committedAC...)
				if observed.err != nil {
					t.Fatalf("malformed block beside committed work failed outside a verdict at %s: %v", name, observed.err)
				}
				if observed.result.Passed {
					t.Fatalf("malformed block beside committed work unexpectedly approved by %s: %+v", name, observed.result)
				}
				if !runEvidenceHasViolation(observed.result, "completion_evidence", "") ||
					!strings.Contains(fmt.Sprint(observed.result.Violations), "malformed no-change block") {
					t.Fatalf("malformed block beside committed work lacked a correctable completion_evidence finding at %s: %+v runErr=%v", name, observed.result, runErr)
				}
				violationText := fmt.Sprint(observed.result.Violations)
				if strings.Contains(violationText, "strict-json-v1 upgrade required") {
					t.Fatalf("malformed block beside committed work kept the strict-json upgrade text: %v", violationText)
				}
				if !strings.Contains(violationText, "<weft-no-change>") {
					t.Fatalf("malformed block beside committed work did not name the block: %v", violationText)
				}
				if tc.rule != "" && !strings.Contains(violationText, tc.rule) {
					t.Fatalf("malformed block beside committed work omitted strict rule %q: %v", tc.rule, violationText)
				}
				if runErr == nil {
					t.Fatalf("malformed block beside committed work was not rejected by %s", name)
				}
			})
		}
	})
	for _, mention := range []struct{ name, output string }{
		{"prose", "No <weft-no-change> block: this task required the change above."},
		{"backticks", "No `<weft-no-change>` block: this task required the change above."},
	} {
		t.Run("committed_inline_"+mention.name, func(t *testing.T) {
			observed, runErr := runEvidenceManaged(t, name, mention.output, true, committedAC...)
			if observed.err != nil || !observed.result.Passed || runErr != nil {
				t.Fatalf("committed change with inline mention refused by %s: output=%q passed=%t protocolErr=%v runErr=%v", name, mention.output, observed.result.Passed, observed.err, runErr)
			}
			if name == gatecatalog.AcceptanceCheck && (!observed.result.IsEvaluatedPass() || !strings.Contains(observed.result.Reason, "Compared 1 named path")) {
				t.Fatalf("committed change lacked checked-path evidence: %+v", observed.result)
			}
		})
	}
	t.Run("real_committed_change", func(t *testing.T) {
		observed, runErr := runEvidenceManaged(t, name, "Committed the requested result locally.", true, committedAC...)
		if observed.err != nil || !observed.result.Passed || runErr != nil {
			t.Fatalf("real committed change was not accepted by %s: passed=%t protocolErr=%v runErr=%v", name, observed.result.Passed, observed.err, runErr)
		}
		if name == gatecatalog.AcceptanceCheck && (!observed.result.IsEvaluatedPass() || !strings.Contains(observed.result.Reason, "Compared 1 named path")) {
			t.Fatalf("real committed change lacked checked-path evidence: %+v", observed.result)
		}
		if observed.complete.NoChange || observed.complete.WorkspaceResultRef == nil {
			t.Fatalf("committed result mislabeled as no-change: %+v", observed.complete)
		}
	})
}

type runEvidenceInvalidArtifact struct {
	name, artifact string
	change         bool
	// rule is the strict-json rule a malformed block payload trips. It is empty
	// for semantic refusals and structural marker errors.
	rule string
}

func runEvidenceInvalidArtifacts() []runEvidenceInvalidArtifact {
	checks := make([]string, 33)
	for i := range checks {
		checks[i] = `{"name":"check-` + strconv.Itoa(i) + `","result":"observed"}`
	}
	invalid := []struct{ name, payload, rule string }{
		{"empty_object", `{}`, ""},
		{"null", `null`, ""},
		{"invalid_json", `{"version":`, "syntax"},
		{"blank_reason", `{"version":1,"reason":"  ","checks":[{"name":"inspect","result":"observed"}]}`, ""},
		{"excessive_check_count", `{"version":1,"reason":"Already correct","checks":[` + strings.Join(checks, ",") + `]}`, ""},
		{"duplicate_check_names", `{"version":1,"reason":"Already correct","checks":[{"name":"inspect","result":"observed"},{"name":" inspect ","result":"observed"}]}`, ""},
		{"empty_checks", `{"version":1,"reason":"Already correct","checks":[]}`, ""},
		{"blank_check_result", `{"version":1,"reason":"Already correct","checks":[{"name":"inspect","result":" "}]}`, ""},
		{"wrong_version_type", `{"version":"1","reason":"Already correct","checks":[{"name":"inspect","result":"observed"}]}`, "conversion"},
		{"unsupported_version", `{"version":2,"reason":"Already correct","checks":[{"name":"inspect","result":"observed"}]}`, ""},
		{"unknown_field", strings.TrimSuffix(evidencefixture.ValidRunEvidencePayload, "}") + `,"extra":true}`, "unknown_field"},
		{"placeholder_name", strings.Replace(evidencefixture.ValidRunEvidencePayload, "Inspect answer.txt", "placeholder", 1), ""},
		{"duplicate_key", strings.Replace(evidencefixture.ValidRunEvidencePayload, `"version":1`, `"version":1,"version":1`, 1), "exact_duplicate"},
		{"oversized_reason", strings.Replace(evidencefixture.ValidRunEvidencePayload, "Investigation found the existing answer correct.", strings.Repeat("r", 4097), 1), ""},
		{"oversized_payload", strings.Replace(evidencefixture.ValidRunEvidencePayload, "Investigation found the existing answer correct.", strings.Repeat("r", 16385), 1), ""},
	}
	artifacts := make([]runEvidenceInvalidArtifact, 0, len(invalid)+6)
	for _, entry := range invalid {
		artifacts = append(artifacts, runEvidenceInvalidArtifact{name: entry.name, artifact: runEvidenceBlock(entry.payload), rule: entry.rule})
	}
	valid := runEvidenceBlock(evidencefixture.ValidRunEvidencePayload)
	return append(artifacts,
		runEvidenceInvalidArtifact{name: "empty_body", artifact: runEvidenceBlock(""), rule: "syntax"},
		runEvidenceInvalidArtifact{name: "adjacent_markers", artifact: "<weft-no-change>\n</weft-no-change>", rule: "syntax"},
		runEvidenceInvalidArtifact{name: "prose_body", artifact: runEvidenceBlock("No changes were needed."), rule: "syntax"},
		runEvidenceInvalidArtifact{name: "incomplete_block", artifact: "<weft-no-change>\n" + evidencefixture.ValidRunEvidencePayload},
		runEvidenceInvalidArtifact{name: "repeated_block", artifact: valid + "\n" + valid},
		runEvidenceInvalidArtifact{name: "nonterminal_block", artifact: valid + "\nTrailing answer."},
	)
}

func runEvidenceHasViolation(result gate.GateResult, kind, description string) bool {
	for _, v := range result.Violations {
		if v.Type == kind && (description == "" || v.Description == description) {
			return true
		}
	}
	return false
}

func TestNonManagedGateVerdictsCarryStandaloneLabel(t *testing.T) {
	runEvidenceEnvironment(t)
	for _, name := range []string{gatecatalog.Verification, gatecatalog.AcceptanceCheck, gatecatalog.DocsCurrent} {
		surfaces := []string{"protocol", "local", "orchestrator"}
		if name == gatecatalog.DocsCurrent {
			surfaces = []string{"protocol", "typed"}
		}
		for _, surface := range surfaces {
			for _, passed := range []bool{true, false} {
				suffix := "prior_rejected"
				if passed {
					suffix = "prior_passed"
				}
				t.Run(name+"/"+surface+"/"+suffix, func(t *testing.T) {
					root := runEvidenceSource(t)
					if name == gatecatalog.DocsCurrent {
						runEvidenceInitializeGit(t, root, false)
					}
					switch {
					case !passed && name == gatecatalog.Verification:
						runEvidenceWrite(t, root, "answer.go", "package answer\nthis cannot compile\n")
					case !passed && name == gatecatalog.AcceptanceCheck:
						runEvidenceInitializeGit(t, root, false)
					case !passed && name == gatecatalog.DocsCurrent:
						runEvidenceWrite(t, root, "docs/proof.md", "<!-- weft:generated id=proof -->\nstale\n<!-- /weft:generated id=proof -->\n")
					}
					result := runEvidenceStandalone(t, name, surface, root)
					if result.Passed != passed {
						t.Fatalf("non-managed prior verdict changed: gate=%s surface=%s passed=%t want=%t violations=%+v", name, surface, result.Passed, passed, result.Violations)
					}
					if name == gatecatalog.AcceptanceCheck && passed && (!result.EvaluationSkipped || result.IsEvaluatedPass()) {
						t.Fatalf("standalone environment skip produced evaluated acceptance evidence: %+v", result)
					}
					t.Logf("characterization: non-managed %s/%s retains prior passed=%t verdict", name, surface, passed)
					labels := 0
					for _, violation := range result.Violations {
						if violation.Type == "standalone_check_verdict" && violation.Description == "standalone check verdict, not evidence of work" {
							labels++
							if violation.Severity != "INFO" {
								t.Errorf("standalone label severity=%q want INFO", violation.Severity)
							}
						}
					}
					if labels != 1 {
						t.Errorf("non-managed %s/%s verdict omitted unique standalone label: count=%d passed=%t violations=%+v", name, surface, labels, result.Passed, result.Violations)
					}
				})
			}
		}
	}
}

func TestManagedAcceptanceWithoutFilePathsRefusesEmptyProduction(t *testing.T) {
	runEvidenceEnvironment(t)
	observed, _ := runEvidenceManaged(t, gatecatalog.AcceptanceCheck, "", false, "Confirm the existing behavior is correct.")
	if observed.err != nil {
		t.Fatalf("registered gate failed before verdict: %v", observed.err)
	}
	raw, err := json.Marshal(observed.input)
	if err != nil {
		t.Fatal(err)
	}
	var input coreworker.WorkflowGateInput
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	if !input.WorkspaceManaged || input.WorkspaceSnapshot == nil || input.WorkspaceSnapshot.ResultRef.BaseCommit != input.WorkspaceSnapshot.ResultRef.HeadCommit || input.Artifact != "" || input.Acceptance != "Confirm the existing behavior is correct." {
		t.Fatalf("fixture did not supply an empty managed snapshot and path-free AC: %+v", input)
	}
	results := map[string]gate.GateResult{"gates.evaluate": observed.result}
	runner := runtimegates.NewAcceptanceCheckGateRunner(input.Root)
	local, err := runner.RunLocal(t.Context(), gatecatalog.AcceptanceCheck, gate.StageOutput{Data: input})
	if err != nil || local == nil {
		t.Fatalf("RunLocal: %v", err)
	}
	results["RunLocal"] = *local
	result, handled, err := runner.AsLocalGateFunc()(t.Context(), gatecatalog.AcceptanceCheck, input)
	if err != nil || !handled || result == nil {
		t.Fatalf("AsLocalGateFunc: handled=%t err=%v", handled, err)
	}
	results["AsLocalGateFunc"] = gate.GateResult{Passed: result.Passed, Violations: result.Violations}
	for surface, result := range results {
		t.Run(surface, func(t *testing.T) {
			if result.Passed || !runEvidenceHasViolation(result, "completion_evidence", "") {
				t.Errorf("managed empty interval unexpectedly approved at %s with path-free acceptance: %+v", surface, result)
			}
		})
	}
}
