package cli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestExternalEffectRetainedLocations(t *testing.T) {
	evidence := executor.ExternalEffectEvidence{Scope: executor.ExternalEffectScope, Reason: "postcheck_unreadable", Branch: "refs/heads/weft/lease/fixture", Worktree: "/tmp/retained fixture/tree"}
	for _, cause := range []error{&executor.ExternalEffectRecoveryError{Evidence: evidence}, &executor.ExternalEffectViolationError{Evidence: evidence}} {
		var out bytes.Buffer
		_ = renderDispatchOutcome(&out, dispatch.DispatchOutcome{}, cause)
		for _, want := range []string{"external_effect=", evidence.Branch, "/tmp/retained fixture/tree", executor.ExternalEffectScope} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("operator output omitted %q: %s", want, out.String())
			}
		}
	}
}

func TestExternalEffectOutputAppendsErrorClass(t *testing.T) {
	evidence := executor.ExternalEffectEvidence{
		Scope:    executor.ExternalEffectScope,
		Reason:   "remote_baseline_unreadable",
		Branch:   "refs/heads/weft/lease/fixture",
		Worktree: "/tmp/retained fixture/tree",
	}
	unclassified := externalEffectOutput(&executor.ExternalEffectCheckError{Evidence: evidence})
	evidence.ErrorClass = executor.ExternalEffectErrorDeadline
	line := externalEffectOutput(&executor.ExternalEffectCheckError{Evidence: evidence})
	var scope, reason string
	if _, err := fmt.Sscanf(line, "external_effect=EXTERNAL_EFFECT_CHECK_UNAVAILABLE scope=%q reason=%q", &scope, &reason); err != nil || scope != evidence.Scope || reason != evidence.Reason {
		t.Errorf("private ad hoc output prefix failed to parse: %q (%v)", line, err)
	}
	if want := strings.TrimSuffix(unclassified, "\n") + " error_class=\"deadline\"\n"; line != want {
		t.Errorf("stdout = %q, want %q", line, want)
	}
}

func TestExternalEffectViolationRefOutput(t *testing.T) {
	cause := &executor.ExternalEffectViolationError{Evidence: executor.ExternalEffectEvidence{
		Scope:          executor.ExternalEffectScope,
		Reason:         "remote_ref_created",
		IgnoredChanges: 2,
		Changes: []executor.ExternalRefChange{
			{Ref: "refs/heads/lease-result"},
			{Ref: "refs/heads/second-result"},
		},
		UnattributedChanges: []executor.ExternalRefChange{
			{Ref: "refs/heads/sibling-result"},
			{Ref: "refs/tags/sibling-tag"},
		},
	}}
	var out bytes.Buffer
	_ = renderDispatchOutcome(&out, dispatch.DispatchOutcome{}, cause)
	line, _, _ := strings.Cut(out.String(), "\n")
	if !strings.HasPrefix(line, "external_effect=EXTERNAL_EFFECT_VIOLATION ") {
		t.Fatalf("missing external-effect violation line: %s", out.String())
	}
	for _, field := range []string{
		`reason="remote_ref_created"`,
		`ref="refs/heads/lease-result"`,
		`unattributed_refs="refs/heads/sibling-result,refs/tags/sibling-tag"`,
	} {
		if !strings.Contains(line, " "+field) {
			t.Errorf("external_effect line omitted %s: %s", field, line)
		}
	}
}

func TestExternalEffectUnattributedRefOnSettledObservation(t *testing.T) {
	result := dispatch.DispatchOutcome{Observation: &worker.RunObservation{
		Events: []executor.EventReceipt{{Accepted: true, Event: &executor.RunEvent{
			Kind:    "external_effect_observation",
			Payload: []byte(`{"scope":"configured_git_refs_v1","status":"unchanged","invocation":2,"unattributed_changes":[{"Ref":"refs/heads/sibling-result"}]}`),
		}}},
	}}
	var out bytes.Buffer
	_ = renderDispatchOutcome(&out, result, nil)
	want := `external_effect=unchanged scope="configured_git_refs_v1" invocation=2 unattributed_refs="refs/heads/sibling-result"`
	if !strings.Contains(out.String(), want+"\n") {
		t.Fatalf("settled observation omitted sibling ref: %s", out.String())
	}
}

func TestExternalEffectRecoveryNamesUnknownRefs(t *testing.T) {
	cause := &executor.ExternalEffectRecoveryError{Evidence: executor.ExternalEffectEvidence{
		Scope:             executor.ExternalEffectScope,
		Reason:            "attribution_unavailable",
		UnknownChanges:    1,
		UnknownRefChanges: []executor.ExternalRefChange{{Ref: "refs/heads/main"}},
	}}
	var out bytes.Buffer
	_ = renderDispatchOutcome(&out, dispatch.DispatchOutcome{}, cause)
	want := `reason="attribution_unavailable" retained_branch="" retained_worktree="" unknown_refs="refs/heads/main"`
	if !strings.Contains(out.String(), want+"\n") {
		t.Fatalf("recovery line omitted unknown ref: %s", out.String())
	}
}

func TestExternalEffectOutputNamesDeadline(t *testing.T) {
	deadline := time.Date(2026, 12, 7, 1, 2, 3, 400, time.UTC)
	evidence := executor.ExternalEffectEvidence{
		Scope: executor.ExternalEffectScope, Reason: "baseline_unreadable",
		ErrorClass: executor.ExternalEffectErrorDeadline, ObservationPhase: "baseline",
		ObservationRead: "object_inventory", ObservationDeadline: deadline,
	}
	line := externalEffectOutput(&executor.ExternalEffectCheckError{Evidence: evidence})
	for _, want := range []string{`error_class="deadline"`, "phase=baseline", "read=object_inventory", "deadline=" + deadline.Format(time.RFC3339Nano)} {
		if !strings.Contains(line, want) {
			t.Errorf("CLI error missing %q: %s", want, line)
		}
	}
}
