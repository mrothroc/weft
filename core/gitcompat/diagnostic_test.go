package gitcompat

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/testutil/gitfake"
)

func TestFailedProbeHasCausalDiagnostic(t *testing.T) {
	g := gitfake.New(t, "printf 'probe-causal-marker\\n' >&2; exit 23", "exit 0")
	err := Check(t.Context(), g.Path, "", nil)
	var requirement *RequirementError
	if !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" {
		t.Fatalf("compatibility refusal changed: %v", err)
	}
	var facts *DiagnosticError
	if err.Error() != requirement.Error() || !errors.As(err, &facts) || facts.ArgvClass != "compatibility_probe" || facts.ExitCode == nil || *facts.ExitCode != 23 {
		t.Fatalf("failed probe lost command attribution: %v", err)
	}
}

func TestProbeDiagnosticWholeExcerptGate(t *testing.T) {
	for _, complete := range []bool{false, true} {
		ctx := WithCacheDiagnosticSanitizer(t.Context(), func(s string) string { return s })
		err := probeDiagnostic(ctx, execproc.Result{Class: execproc.ExitError, ExitCode: 23, Stderr: "unregistered-causal-prefix", StderrComplete: complete}, refusal("version_probe_failed", "unknown"))
		var facts *DiagnosticError
		if !errors.As(err, &facts) || facts.ExitCode == nil || *facts.ExitCode != 23 || strings.Contains(facts.Stderr, "unregistered-causal-prefix") != complete || err.Error() != refusal("version_probe_failed", "unknown").Error() {
			t.Fatalf("unsafe completion projection: %v", err)
		}
		if !complete && facts.StderrWithheldReason != "capture_incomplete" {
			t.Fatalf("unknown receipt: %+v", facts)
		}
	}
	for _, tc := range []struct {
		ctx    context.Context
		result execproc.Result
		reason string
	}{
		{t.Context(), execproc.Result{Class: execproc.ExitError, ExitCode: 23, StderrComplete: true}, "missing_strict_policy"},
		{WithCacheDiagnosticSanitizer(t.Context(), func(s string) string { return s }), execproc.Result{Class: execproc.ExitError, ExitCode: 23, StderrComplete: true, StderrTruncated: true, Stderr: "partial"}, "capture_overflow"},
	} {
		var facts *DiagnosticError
		err := probeDiagnostic(tc.ctx, tc.result, refusal("version_probe_failed", "unknown"))
		if !errors.As(err, &facts) || facts.StderrWithheldReason != tc.reason || strings.Contains(facts.Stderr, "partial") {
			t.Fatalf("unsafe gate: %v", err)
		}
	}
}

func TestProbeDiagnosticSharedCopiesAndOneProbe(t *testing.T) {
	g := gitfake.New(t, "printf 'strict-causal-marker\\n' >&2; exit 23", "exit 0")
	ctx := WithCacheDiagnosticSanitizer(t.Context(), func(s string) string { return strings.ReplaceAll(s, "strict", "safe") })
	first := Check(ctx, g.Path, "", nil)
	var initial *DiagnosticError
	if !errors.As(first, &initial) || !initial.StderrComplete || !strings.Contains(initial.Stderr, "safe-causal-marker") {
		t.Fatalf("strict facts missing: %v", first)
	}
	initial.Args[0] = "mutated"
	*initial.ExitCode = 1
	initial.Stderr = "mutated"
	var requirement *RequirementError
	if !errors.As(first, &requirement) {
		t.Fatal(first)
	}
	requirement.Reason = "mutated"
	for range 2 {
		var cached *DiagnosticError
		err := Check(ctx, g.Path, "", nil)
		if !errors.As(err, &cached) || cached.Args[0] != "--version" || cached.ExitCode == nil || *cached.ExitCode != 23 || cached.Stderr != "safe-causal-marker\n" {
			t.Fatalf("consumer mutated cache: %v", err)
		}
		if !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" {
			t.Fatal("refusal mutated through consumer")
		}
	}
	if got := g.Args(t); len(got) != 1 || got[0] != "--version" {
		t.Fatalf("extra probe: %q", got)
	}
}

func TestProbeDiagnosticMissingPolicyDoesNotReprobe(t *testing.T) {
	g := gitfake.New(t, "printf 'private-prefix\\n' >&2; exit 23", "exit 0")
	for _, ctx := range []context.Context{t.Context(), WithCacheDiagnosticSanitizer(t.Context(), func(s string) string { return s })} {
		var facts *DiagnosticError
		err := Check(ctx, g.Path, "", nil)
		if !errors.As(err, &facts) || facts.StderrWithheldReason != "missing_strict_policy" || strings.Contains(err.Error(), "private-prefix") {
			t.Fatalf("policy-less fact upgraded: %v", err)
		}
	}
	if len(g.Args(t)) != 1 {
		t.Fatal("missing policy changed negative caching")
	}
}

func TestProbeDiagnosticPreservesRefusalMessage(t *testing.T) {
	g := gitfake.New(t, "printf 'causal-marker\\n' >&2; exit 23", "exit 0")
	ctx := WithCacheDiagnosticSanitizer(t.Context(), func(s string) string { return s })
	for range 2 {
		err := Check(ctx, g.Path, "", nil)
		var facts *DiagnosticError
		var requirement *RequirementError
		if !errors.As(err, &facts) || !errors.As(err, &requirement) || err.Error() != requirement.Error() || facts.ExitCode == nil || *facts.ExitCode != 23 || !strings.Contains(facts.Stderr, "causal-marker") {
			t.Fatalf("refusal contract/typed facts: %v %#v", err, facts)
		}
	}
	if len(g.Args(t)) != 1 {
		t.Fatal("diagnostic changed probe count")
	}
}
