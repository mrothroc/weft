//go:build darwin || linux

package worker

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gitcompat"
)

// The returned outcome retains the original observation tree. Read only its
// publication-safe facts, without changing reporting or capturing global logs.
func hardeningResultGitDiagnostics(err error) string {
	var unavailable *executor.ExternalEffectCheckError
	var handled *executor.HandledRunError
	if !errors.As(err, &unavailable) && (!errors.As(err, &handled) || handled.Reason != "EXTERNAL_EFFECT_CHECK_UNAVAILABLE") {
		return ""
	}
	var observations []string
	appendFacts := func(subcommand, class, status string, exit *int, stderr string, complete, truncated bool, withheld string) {
		code := "unknown"
		if exit != nil {
			code = fmt.Sprint(*exit)
		}
		observations = append(observations, fmt.Sprintf("{subcommand=%q argv_class=%q status=%q exit_code=%s stderr=%q complete=%t truncated=%t withheld=%q}", subcommand, class, status, code, stderr, complete, truncated, withheld))
	}
	var visit func(error)
	visit = func(cause error) {
		switch typed := cause.(type) {
		case *executor.GitObservationError:
			appendFacts(typed.Subcommand, typed.ArgvClass, typed.Status, typed.ExitCode, typed.Stderr, typed.StderrComplete, typed.StderrTruncated, typed.StderrWithheldReason)
			// effectProbeFailure copies the probe facts into this carrier. Descending
			// into its DiagnosticError would print the same observation twice.
			return
		case *gitcompat.DiagnosticError:
			appendFacts(typed.Subcommand, typed.ArgvClass, typed.Status, typed.ExitCode, typed.Stderr, typed.StderrComplete, typed.StderrTruncated, typed.StderrWithheldReason)
			return
		case interface{ Unwrap() []error }:
			for _, child := range typed.Unwrap() {
				visit(child)
			}
		case interface{ Unwrap() error }:
			visit(typed.Unwrap())
		}
	}
	visit(err)
	if len(observations) == 0 {
		return "git_observations=<no typed command facts in returned error>"
	}
	return "git_observations=[" + strings.Join(observations, "; ") + "]"
}

func TestWorkerHardeningResultGitAttribution(t *testing.T) {
	exit := 8
	first := &executor.GitObservationError{Subcommand: "fsck", ArgvClass: "repository_integrity", Status: "exited", ExitCode: &exit, Stderr: "redacted-causal-marker", StderrComplete: true}
	second := &executor.GitObservationError{Subcommand: "ls-remote", ArgvClass: "ref_advertisement", Status: "start_failed", Stderr: "<stderr withheld: capture_incomplete>", StderrTruncated: true, StderrWithheldReason: "capture_incomplete"}
	probeExit := 23
	probe := &gitcompat.DiagnosticError{Subcommand: "--version", ArgvClass: "compatibility_probe", Status: "exited", ExitCode: &probeExit, Stderr: "redacted-probe-marker", StderrComplete: true}
	// The check carrier's Error method deliberately renders only its evidence;
	// all three command observations live underneath it, as in the real runner.
	cause := &executor.ExternalEffectCheckError{Err: errors.Join(first, fmt.Errorf("advertisement: %w", second), probe)}
	result := errors.Join(&executor.HandledRunError{Reason: "EXTERNAL_EFFECT_CHECK_UNAVAILABLE"}, cause)
	returned := make(chan hardeningResultExit, 1)
	returned <- hardeningResultExit{Worker: 7, Err: result}
	got := hardeningResultCohort(t.Context(), map[string]string{"pending": "fixture"}, make(chan string), returned)
	if !errors.Is(got, cause) {
		t.Fatalf("diagnostic printing lost original error: %v", got)
	}
	var reachable *executor.GitObservationError
	if !errors.As(got, &reachable) || reachable != first {
		t.Fatalf("cohort discarded typed observation: %v", got)
	}
	text := got.Error()
	for _, want := range []string{
		"result worker 7 returned before cohort barrier", "EXTERNAL_EFFECT_CHECK_UNAVAILABLE",
		`subcommand="fsck" argv_class="repository_integrity" status="exited" exit_code=8 stderr="redacted-causal-marker" complete=true truncated=false withheld=""`,
		`subcommand="ls-remote" argv_class="ref_advertisement" status="start_failed" exit_code=unknown stderr="<stderr withheld: capture_incomplete>" complete=false truncated=true withheld="capture_incomplete"`,
		`subcommand="--version" argv_class="compatibility_probe" status="exited" exit_code=23 stderr="redacted-probe-marker" complete=true truncated=false withheld=""`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in cohort diagnostics: %s", want, text)
		}
	}
	if strings.Count(text, "subcommand=") != 3 {
		t.Fatalf("observations lost or duplicated: %s", text)
	}
	if got := hardeningResultGitDiagnostics(errors.New("ordinary failure")); got != "" {
		t.Fatalf("unrelated error changed: %q", got)
	}
	missing := hardeningResultGitDiagnostics(&executor.HandledRunError{Reason: "EXTERNAL_EFFECT_CHECK_UNAVAILABLE"})
	if !strings.Contains(missing, "no typed command facts") {
		t.Fatalf("absent cause was silent: %q", missing)
	}
}
