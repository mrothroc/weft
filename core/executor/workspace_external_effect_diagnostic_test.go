package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/testutil/gitfake"
)

func diagnosticGitScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "git")
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Root close is cleanup; the fixture write is checked below.
	if err := files.WriteFile(filepath.Base(path), []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEffectErrorClassUsesSelectedEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want ExternalEffectErrorClass
	}{
		{"HTTPS authentication", &GitObservationError{refFailure: effectHTTPSAuth}, "authentication"},
		{"SSH authentication", &GitObservationError{refFailure: effectSSHAuth}, "authentication"},
		{"network", &GitObservationError{refFailure: effectNetwork}, "network"},
		{"redirect refused", &GitObservationError{refFailure: effectRedirectRefused}, "redirect_refused"},
		{"redirect policy unavailable", &GitObservationError{refFailure: effectRedirectPolicyUnavailable}, "redirect_policy_unavailable"},
		{"output limit", &GitObservationError{Status: "output_limit"}, "output_limit"},
		{"unclassified", errors.New("deadline"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := errors.Join(&effectEndpointFailure{err: tc.err}, context.DeadlineExceeded)
			if got := effectErrorClass(selectEffectEndpoint(cause), cause); got != tc.want {
				t.Errorf("class = %q, want %q", got, tc.want)
			}
			if got := effectErrorClass(nil, tc.err); got != "" {
				t.Errorf("non-endpoint error classified as %q", got)
			}
		})
	}
}

func TestEffectGitFailedCommandAttribution(t *testing.T) {
	git := diagnosticGitScript(t, "printf 'causal-marker\\n' >&2\nexit 23\n")
	ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
	_, err := effectGit(ctx, git, t.TempDir(), nil, "fsck", "--full", "--strict")
	var facts *GitObservationError
	if err == nil || err.Error() != "git observation failed" || !errors.As(err, &facts) || facts.Subcommand != "fsck" || facts.ExitCode == nil || *facts.ExitCode != 23 || !strings.Contains(facts.Stderr, "causal-marker") {
		t.Fatalf("failed observation discarded its cause: %v", err)
	}
}

func TestEffectDiagnosticWithholdsUnknown(t *testing.T) {
	if os.Getenv("EFFECT_DIAGNOSTIC_ISOLATED") != "1" {
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestEffectDiagnosticWithholdsUnknown$", "-test.v")
		cmd.Env = append(os.Environ(), "EFFECT_DIAGNOSTIC_ISOLATED=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated diagnostic proof: %v\n%s", err, out)
		}
		return
	}
	for _, complete := range []bool{false, true} {
		capture := execproc.NewCapture(256, nil)
		if complete {
			_, _ = capture.ReadFrom(strings.NewReader("unregistered-causal-prefix"))
		} else {
			_, _ = capture.Write([]byte("unregistered-causal-prefix"))
		}
		git := diagnosticGitScript(t, "exit 23\n")
		cmd := exec.CommandContext(t.Context(), git, "fsck", "--full", "--strict")
		commandErr := cmd.Run()
		ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
		cause := effectCommandFailure(ctx, cmd, capture, commandErr, false)
		var facts *GitObservationError
		if !errors.As(cause, &facts) || facts.ExitCode == nil || *facts.ExitCode != 23 || facts.Subcommand != "fsck" || facts.ArgvClass != "repository_integrity" {
			t.Fatalf("lost attribution head: %v", cause)
		}
		evidence := ExternalEffectEvidence{Reason: "baseline_unreadable"}
		outer := &ExternalEffectCheckError{Evidence: evidence, Err: cause}
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
		warnEffectCommandFailures(errors.Join(cause, errors.New("semantic failure")), evidence.Reason)
		slog.SetDefault(previous)
		question := effectTerminalQuestion("EXTERNAL_EFFECT_CHECK_UNAVAILABLE", evidence, outer)
		for _, text := range []string{facts.Stderr, logs.String(), question} {
			if strings.Contains(text, "unregistered-causal-prefix") != complete {
				t.Fatalf("completion=%t violated whole-excerpt gate: %q", complete, text)
			}
		}
		if cause.Error() != "git observation failed" || outer.Error() != evidence.diagnostic("EXTERNAL_EFFECT_CHECK_UNAVAILABLE") {
			t.Fatal("diagnostic projection changed a legacy message")
		}
		if facts.StderrComplete != complete || (!complete && facts.StderrWithheldReason != "capture_incomplete") || !strings.Contains(logs.String(), `"git_exit_code":23`) {
			t.Fatalf("bad completion/log facts: %+v log=%s", facts, logs.String())
		}
	}
}

func TestEffectDiagnosticCaptureGatesAndBounds(t *testing.T) {
	for _, tc := range []struct {
		policy   func(string) string
		limit    int64
		complete bool
		want     string
	}{
		{nil, 256, true, "missing_policy"},
		{func(string) string { return "Diagnostic unavailable: refused" }, 256, true, "policy_refused"},
		{func(s string) string { return s }, 2, true, "capture_overflow"},
		{func(s string) string { return s }, 256, false, "capture_incomplete"},
	} {
		capture := execproc.NewCapture(tc.limit, nil)
		if tc.complete {
			_, _ = capture.ReadFrom(strings.NewReader("private-causal-prefix"))
		} else {
			_, _ = capture.Write([]byte("private-causal-prefix"))
		}
		cmd := exec.Command("unexecuted", "cat-file", "--batch-all-objects")
		ctx := WithDiagnosticSanitizer(t.Context(), tc.policy)
		var facts *GitObservationError
		err := effectCommandFailure(ctx, cmd, capture, errors.New("raw /private/path"), false)
		if !errors.As(err, &facts) || facts.StderrWithheldReason != tc.want || facts.ExitCode != nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe gate: %+v %v", facts, err)
		}
	}
	for _, text := range []string{strings.Repeat("é", 5000), strings.Repeat("x", 5000) + "\xff"} {
		bounded, shortened := boundedEffectDiagnostic(text, 4096)
		if !shortened || len(bounded) > 4096 || !utf8.ValidString(bounded) {
			t.Fatal("invalid bounded diagnostic")
		}
	}
	_, _, args := effectCommandTemplate([]string{"-c", "private.setting=secret", "ls-remote", "--refs", "--", "https://user:password@host/private"})
	if strings.Contains(strings.Join(args, " "), "secret") || strings.Contains(strings.Join(args, " "), "password") || !strings.Contains(strings.Join(args, " "), "ls-remote") {
		t.Fatalf("unsafe argv: %q", args)
	}
}

func TestEffectQuestionBoundBeforeFinalization(t *testing.T) {
	for _, violation := range []bool{false, true} {
		code := 23
		facts := &GitObservationError{Subcommand: "fsck", ArgvClass: "repository_integrity", Status: "exited", ExitCode: &code, Stderr: strings.Repeat("é", 2200)}
		evidence := ExternalEffectEvidence{Reason: "baseline_unreadable", Worktree: strings.Repeat("w", 900)}
		var cause error = &ExternalEffectCheckError{Evidence: evidence, Err: facts}
		if violation {
			cause = &ExternalEffectViolationError{Evidence: evidence}
		}
		lease := newTestLease()
		var event EscalationEvent
		source := &MockTaskSource{EscalateFn: func(_ context.Context, _ string, e EscalationEvent) error { event = e; return nil }}
		f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: lease, Source: source})
		handled, err := FinalizeExternalEffect(t.Context(), f, lease, nil, cause)
		if !handled || !errors.Is(err, cause) || event.Question == "" || len(event.Question) > 512 || !utf8.ValidString(event.Question) {
			t.Fatalf("invalid frozen question: handled=%t error=%v question=%q", handled, err, event.Question)
		}
		if !violation && (!strings.Contains(event.Question, "git=fsck") || !strings.Contains(event.Question, "exit=23") || !strings.Contains(event.Question, "argv_class=repository_integrity")) {
			t.Fatalf("question lost head: %q", event.Question)
		}
	}
}

func TestEffectConfigNoMatchAndFailure(t *testing.T) {
	for _, status := range []string{"1", "7"} {
		git := diagnosticGitScript(t, "if [ \"$1\" = remote ]; then exit 0; fi\nprintf 'config-causal-marker\\n' >&2\nexit "+status+"\n")
		ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
		_, _, err := effectDestinations(ctx, git, t.TempDir())
		if status == "1" {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		var facts *GitObservationError
		if !errors.As(err, &facts) || facts.Subcommand != "config" || facts.ExitCode == nil || *facts.ExitCode != 7 || !strings.Contains(facts.Stderr, "config-causal-marker") {
			t.Fatalf("config failure: %v", err)
		}
	}
}

var _ io.Writer = (*execproc.Capture)(nil)

type effectForbiddenMetadata struct{ calls atomic.Int32 }

func (p *effectForbiddenMetadata) BeforeStart(context.Context, string) error {
	p.calls.Add(1)
	return errors.New("metadata consumed engine observer")
}
func (p *effectForbiddenMetadata) Register(context.Context, string) error {
	p.calls.Add(1)
	return errors.New("metadata consumed local collector")
}
func (p *effectForbiddenMetadata) Started(context.Context, execproc.ProcessIdentity) error {
	p.calls.Add(1)
	return errors.New("metadata consumed engine launch")
}
func (p *effectForbiddenMetadata) Finished(context.Context, execproc.ProcessEvidence) error {
	p.calls.Add(1)
	return errors.New("metadata consumed engine completion")
}
func (p *effectForbiddenMetadata) Capture(context.Context, int) (execproc.ProcessIdentity, error) {
	p.calls.Add(1)
	return execproc.ProcessIdentity{}, errors.New("metadata consumed identity probe")
}
func (p *effectForbiddenMetadata) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	p.calls.Add(1)
	return nil, errors.New("metadata consumed process census")
}
func (p *effectForbiddenMetadata) ProcessFailure(context.Context, error) error {
	p.calls.Add(1)
	return errors.New("metadata consumed engine failure")
}

func TestEffectMetadataPreservesOuterLaunchObligations(t *testing.T) {
	metadata := &effectForbiddenMetadata{}
	ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(execproc.WithProcessEvidenceCollector(t.Context(), metadata), metadata), metadata)
	ctx = WithDiagnosticSanitizers(ctx, DiagnosticSanitizers{Publication: func(s string) string { return s }, SharedProbe: func(s string) string { return s }})
	git := diagnosticGitScript(t, "if [ \"$1\" = remote ]; then exit 0; fi\nprintf 'causal-marker\\n' >&2\nexit 23\n")
	_, ordinary := effectGit(ctx, git, t.TempDir(), nil, "fsck", "--full", "--strict")
	_, _, config := effectDestinations(ctx, git, t.TempDir())
	probe := gitcompat.Check(ctx, git, t.TempDir(), nil)
	for _, err := range []error{ordinary, config, probe} {
		var start *execproc.StartFailureError
		var observation *execproc.ProcessObservationError
		if err == nil || errors.As(err, &start) || errors.As(err, &observation) {
			t.Fatalf("metadata acquired an engine proof: %v", err)
		}
	}
	if metadata.calls.Load() != 0 {
		t.Fatalf("metadata consumed outer obligations: calls=%d", metadata.calls.Load())
	}
}

func TestEffectDiagnosticNamedPolicyRoles(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		publicationCalls := 0
		publication := func(string) string { publicationCalls++; return "publication-private-suffix" }
		var ctx context.Context
		if legacy {
			ctx = WithDiagnosticSanitizer(t.Context(), publication)
		} else {
			ctx = WithDiagnosticSanitizers(t.Context(), DiagnosticSanitizers{Publication: publication, SharedProbe: func(string) string { return "strict-safe-marker" }})
		}
		git := diagnosticGitScript(t, "printf 'original-marker\\n' >&2\nexit 23\n")
		var facts *gitcompat.DiagnosticError
		err := gitcompat.Check(ctx, git, t.TempDir(), nil)
		if !errors.As(err, &facts) || facts.ExitCode == nil || *facts.ExitCode != 23 || publicationCalls != 0 || strings.Contains(err.Error(), "publication-private-suffix") {
			t.Fatalf("wrong policy role used for shared facts: %v calls=%d", err, publicationCalls)
		}
		if legacy && facts.StderrWithheldReason != "missing_strict_policy" {
			t.Fatalf("legacy policy inferred strict authority: %+v", facts)
		}
		if !legacy && facts.Stderr != "strict-safe-marker" {
			t.Fatalf("strict role missing: %+v", facts)
		}
	}
}

func TestEffectQuestionByteBoundary(t *testing.T) {
	status := 23
	facts := &GitObservationError{Subcommand: "fsck", ArgvClass: "repository_integrity", Status: "exited", ExitCode: &status}
	evidence := ExternalEffectEvidence{Reason: "baseline_unreadable"}
	cause := &ExternalEffectCheckError{Evidence: evidence, Err: facts}
	base := effectTerminalQuestion("EXTERNAL_EFFECT_CHECK_UNAVAILABLE", evidence, cause)
	for _, size := range []int{511, 512, 513} {
		facts.Stderr = strings.Repeat("x", size-len(base))
		question := effectTerminalQuestion("EXTERNAL_EFFECT_CHECK_UNAVAILABLE", evidence, cause)
		want := size
		if want > 512 {
			want = 512
		}
		if len(question) != want || !utf8.ValidString(question) || !strings.Contains(question, "argv_class=repository_integrity status=exited exit=23") {
			t.Fatalf("question boundary %d: %q (%d)", size, question, len(question))
		}
	}
}

func TestEffectLegacyMessagesKeepTypedAttribution(t *testing.T) {
	for _, kind := range []string{"exit", "start", "config", "canceled", "deadline", "output_limit"} {
		t.Run(kind, func(t *testing.T) {
			ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
			git := diagnosticGitScript(t, "if [ \"$1\" = remote ]; then exit 0; fi\nprintf 'causal-marker\\n' >&2\nexit 23\n")
			root := t.TempDir()
			want, sub := "git observation failed", "fsck"
			var err error
			var contextCause error
			switch kind {
			case "start":
				_, err = effectGit(ctx, filepath.Join(root, "absent"), root, nil, "fsck")
			case "config":
				_, _, err = effectDestinations(ctx, git, root)
				want = "git destination configuration unavailable"
				sub = "config"
			case "canceled":
				c, cancel := context.WithCancel(ctx)
				cancel()
				contextCause = context.Canceled
				_, err = effectGit(c, git, root, nil, "fsck")
				want = contextCause.Error()
			case "deadline":
				c, cancel := context.WithDeadline(ctx, time.Time{})
				defer cancel()
				contextCause = context.DeadlineExceeded
				_, err = effectGit(c, git, root, nil, "fsck")
				want = contextCause.Error()
			case "output_limit":
				git = diagnosticGitScript(t, "exit 0\n")
				c, cancel := context.WithCancel(ctx)
				defer cancel()
				cmd, _, capture := effectGitCommand(c, git, root, nil, "fsck")
				if runErr := cmd.Run(); runErr != nil {
					t.Fatal(runErr)
				}
				cancel()
				err = effectCommandFailure(c, cmd, capture, nil, true)
				want = "git observation exceeded byte limit"
			default:
				_, err = effectGit(ctx, git, root, nil, "fsck", "--full", "--strict")
			}
			var facts *GitObservationError
			if err == nil || err.Error() != want || !errors.As(err, &facts) || facts.Subcommand != sub {
				t.Fatalf("legacy message/typed facts: want=%q got=%v facts=%#v", want, err, facts)
			}
			for _, target := range []error{exec.ErrNotFound, os.ErrNotExist, os.ErrPermission, context.Canceled, context.DeadlineExceeded} {
				if errors.Is(err, target) != errors.Is(contextCause, target) {
					t.Fatalf("legacy classification changed for %v: %v", target, err)
				}
			}
			var requirement *gitcompat.RequirementError
			if errors.As(err, &requirement) {
				t.Fatal("operational failure became compatibility verdict")
			}
			if kind == "exit" || kind == "config" {
				if facts.ExitCode == nil || *facts.ExitCode != 23 || !strings.Contains(facts.Stderr, "causal-marker") {
					t.Fatalf("typed cause missing: %#v", facts)
				}
				question := effectTerminalQuestion("EXTERNAL_EFFECT_CHECK_UNAVAILABLE", ExternalEffectEvidence{Reason: "baseline_unreadable"}, err)
				if !strings.Contains(question, "git="+sub) || !strings.Contains(question, "exit=23") || !strings.Contains(question, "causal-marker") {
					t.Fatalf("projection lost typed cause: %q", question)
				}
			}
			evidence := ExternalEffectEvidence{Reason: "baseline_unreadable"}
			outer := &ExternalEffectCheckError{Evidence: evidence, Err: err}
			if outer.Error() != evidence.diagnostic("EXTERNAL_EFFECT_CHECK_UNAVAILABLE") || !errors.As(outer, &facts) {
				t.Fatalf("outer contract changed: %v", outer)
			}
		})
	}
}

func TestEffectLegacySemanticMessagesKeepTypedAttribution(t *testing.T) {
	for _, target := range []string{"format", "shallow", "final_identity"} {
		t.Run(target, func(t *testing.T) {
			_, root, _ := worktreeCharacterizationRepo(t)
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("DIAGNOSTIC_REAL_GIT", realGit)
			t.Setenv("DIAGNOSTIC_IDENTITY_COUNT", filepath.Join(t.TempDir(), "seen"))
			flag, want := "--show-object-format", "object format unavailable"
			if target == "shallow" {
				flag, want = "--is-shallow-repository", "incomplete shallow graph"
			}
			body := "for arg do if [ \"$arg\" = " + flag + " ]; then printf 'causal-marker\\n' >&2; exit 23; fi; done\nexec \"$DIAGNOSTIC_REAL_GIT\" \"$@\""
			if target == "final_identity" {
				want = "object repository changed during observation"
				body = "for arg do if [ \"$arg\" = --git-common-dir ]; then if [ -f \"$DIAGNOSTIC_IDENTITY_COUNT\" ]; then printf 'causal-marker\\n' >&2; exit 23; fi; : > \"$DIAGNOSTIC_IDENTITY_COUNT\"; fi; done\nexec \"$DIAGNOSTIC_REAL_GIT\" \"$@\""
			}
			g := gitfake.New(t, gitfake.Version("2.36.0"), body)
			ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
			snapshot := &effectSnapshot{git: g.Path, env: os.Environ()}
			reader := &effectGraphReader{snapshot: snapshot}
			switch target {
			case "final_identity":
				_, _, _, err = reader.inventory(ctx, root)
			default:
				_, _, err = reader.identity(ctx, root)
			}
			var facts *GitObservationError
			if err == nil || err.Error() != want || !errors.As(err, &facts) || facts.ExitCode == nil || *facts.ExitCode != 23 || !strings.Contains(facts.Stderr, "causal-marker") {
				t.Fatalf("semantic message/typed facts: want=%q got=%v facts=%#v", want, err, facts)
			}
		})
	}
}

func TestEffectLegacyConfigurationByteLimit(t *testing.T) {
	chunk := strings.Repeat("x", 8192)
	git := diagnosticGitScript(t, "if [ \"$1\" = remote ]; then exit 0; fi\ni=0\nwhile [ \"$i\" -lt 1025 ]; do printf '%s' '"+chunk+"'; i=$((i+1)); done\n")
	_, _, err := effectDestinations(t.Context(), git, t.TempDir())
	var facts *GitObservationError
	if err == nil || err.Error() != "git configuration exceeded byte limit" || !errors.As(err, &facts) || facts.Subcommand != "config" || facts.Status != "output_limit" || facts.ExitCode == nil || *facts.ExitCode != 0 {
		t.Fatalf("configuration limit contract/attribution: %v %#v", err, facts)
	}
}

func TestEffectLegacyOpaqueBoundaryKeepsDiscardedCausesOpaque(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cmd := exec.Command("unexecuted", "rev-parse", "--show-object-format")
	original := effectCommandFailure(ctx, cmd, execproc.NewCapture(256, nil), context.Canceled, false)
	for _, message := range []string{"git destination configuration unavailable", "git configuration exceeded byte limit", "object format unavailable", "incomplete shallow graph", "object repository changed during observation"} {
		err := effectDiagnosticMessage(original, message)
		var facts *GitObservationError
		if err.Error() != message || errors.Is(err, context.Canceled) || !errors.As(err, &facts) || facts.Status != "canceled" {
			t.Fatalf("opaque boundary restored a discarded cause: %v %#v", err, facts)
		}
	}
}
