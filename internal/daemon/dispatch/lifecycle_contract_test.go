package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestLifecycleRefusalFormattingIsSafe(t *testing.T) {
	typedCause := &transport.ProtocolError{Code: transport.ProtocolCodeInternal, Message: "private-provider-diagnostic", Details: map[string]any{"error_kind": "run_contract_unavailable", "step": "run_contract dedup namespace", "cause_class": "auth"}}
	for _, cause := range []error{errors.New("private-provider-diagnostic"), typedCause} {
		err := NewProviderLifecycleUnavailable("provider", "contract", cause)
		var typed *ProviderLifecycleUnavailableError
		if !errors.As(err, &typed) {
			t.Fatal("missing typed lifecycle refusal")
		}
		for _, value := range []any{typed, *typed} {
			for _, format := range []string{"%v", "%+v", "%#v"} {
				if strings.Contains(fmt.Sprintf(format, value), "private-provider-diagnostic") {
					t.Fatalf("private cause escaped lifecycle refusal formatting (%s)", format)
				}
			}
		}
		if strings.Contains(err.Error(), "private-provider-diagnostic") {
			t.Fatal("private cause escaped rendered refusal")
		}
	}
}

type runOnlyQueue struct{ oldQueue }

func (*runOnlyQueue) ValidateRunContract(context.Context) error { return nil }

type lifecycleGateQueue struct {
	admissionQueue
	available bool
	failure   error
}

func (*lifecycleGateQueue) ValidateRunContract(context.Context) error { return nil }
func (q *lifecycleGateQueue) ValidateLifecycleContract(context.Context) error {
	if q.available {
		return nil
	}
	return q.failure
}

func TestLifecycleCapabilityBeforePreparation(t *testing.T) {
	for _, q := range []TaskEnqueuer{new(runOnlyQueue), &lifecycleGateQueue{failure: errors.New("private-provider-diagnostic")}} {
		sessions := new(admissionSessions)
		creator := new(countCreator)
		mints := 0
		s := NewService(Deps{ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: sessions, TaskCreator: creator, MintRunID: func() string { mints++; return "run" }})
		_, e := s.PrepareEnqueue(t.Context(), EnqueueInput{Prompt: "payload", Executor: "engine", ProjectID: "container"}, ConfigSnapshot{})
		var reason interface{ Reason() string }
		if !errors.As(e, &reason) || reason.Reason() != "provider_lifecycle_receipts_required" || sessions.count.Load() != 0 || creator.count != 0 || mints != 0 {
			t.Error("missing lifecycle capability did not refuse before preparation")
		}
		if e == nil || !strings.Contains(e.Error(), "weft dispatch-recovery") || strings.Contains(e.Error(), "private-provider-diagnostic") {
			t.Error("availability refusal lacks safe recovery guidance")
		}
	}
}

func TestLifecycleCapabilityRetainedOccurrenceAndAcceptedReplay(t *testing.T) {
	q := &lifecycleGateQueue{available: true, failure: errors.New("provider capability disappeared")}
	sessions := new(admissionSessions)
	s := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: sessions})
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "key"}
	p, e := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if e != nil {
		t.Fatal(e)
	}
	q.available = false
	_, e = p.Submit(t.Context())
	if !errors.Is(e, ErrOccurrenceNeedsRecovery) || len(q.requests) != 0 || len(sessions.abandoned) != 0 {
		t.Fatal("retained unsupported occurrence was submitted or compensated")
	}
	q.available = true
	p, e = s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Submit(t.Context()); e != nil {
		t.Fatal(e)
	}
	q.available = false
	p, e = s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Submit(t.Context()); e != nil || len(q.requests) != 1 {
		t.Fatal("durable acceptance did not retain read-only replay")
	}
}

func TestSafeLifecycleDiagnosticRedaction(t *testing.T) {
	const fixed = "provider lifecycle capability unavailable"
	const marker = "X_MARKER_9f3"
	for _, tc := range []struct {
		name  string
		cause error
		want  string
	}{
		{"protocol-conflict", &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: marker}, fixed + " (refused: " + transport.ProtocolCodeConflict + ")"},
		{"typed-refusal", &daemonproto.SchedulerAcquisitionFencedError{Reason: marker, TaskID: marker}, fixed + " (refused: " + daemonproto.ErrorKindLifecycleFenced + ")"},
		{"unknown-code", &transport.ProtocolError{Code: marker, Message: marker}, fixed},
		{"untyped", errors.New(marker), fixed},
		// A deadline leads neutrally, and the still-true capability segment follows
		// without exposing the wrapped untrusted message.
		{"provider-deadline", context.DeadlineExceeded, "deadline exceeded (" + fixed + ")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Keep the actual cause in the chain, including an untrusted wrapper message.
			cause := fmt.Errorf("wrapped %s: %w", marker, tc.cause)
			got := SafeLifecycleDiagnostic(cause)
			if got.Error() != tc.want {
				t.Errorf("diagnostic = %q, want %q", got.Error(), tc.want)
			}
			for _, format := range []string{"%v", "%+v", "%#v"} {
				if strings.Contains(fmt.Sprintf(format, got), marker) {
					t.Errorf("marker escaped %s", format)
				}
			}
			if strings.Contains(got.(fmt.GoStringer).GoString(), marker) {
				t.Error("marker escaped GoString")
			}
			encoded, err := json.Marshal(got)
			if err != nil || strings.Contains(string(encoded), marker) {
				t.Errorf("unsafe JSON diagnostic: %s, %v", encoded, err)
			}
			if !errors.Is(got, tc.cause) {
				t.Error("Is lost original cause")
			}
			var wire *transport.ProtocolError
			if errors.As(got, &wire) != errors.As(cause, &wire) {
				t.Error("As changed")
			}
			if errors.Unwrap(got) != nil {
				t.Error("raw cause exposed")
			}
		})
	}
	if SafeLifecycleDiagnostic(nil) != nil {
		t.Error("nil changed")
	}
	restart := fmt.Errorf("wrapped: %w", &rangeRestartLatch{})
	if SafeLifecycleDiagnostic(restart) != restart {
		t.Error("restart passthrough changed")
	}
}

// A source-reservation contention may name its boundary. A bare or wrapped
// deadline may not: SafeLifecycleDiagnostic serves every lifecycle caller, so it
// names only the deadline. Contention stays distinct from a bare expiry, and a
// genuinely unavailable capability keeps the capability lead.
func TestLifecycleDiagnosticForDeadlinedReserveNamesDeadline(t *testing.T) {
	const unavailable = "provider lifecycle capability unavailable"
	const deadline = "deadline exceeded"
	for _, tc := range []struct {
		name  string
		cause error
		lead  string
	}{
		{"bare-deadline", context.DeadlineExceeded, deadline},
		{"wrapped-deadline", fmt.Errorf("reserve wait: %w", context.DeadlineExceeded), deadline},
		{"contention", &sqliteguard.ReservationContentionError{Err: context.DeadlineExceeded}, "source reservation busy until deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SafeLifecycleDiagnostic(tc.cause)
			if !strings.HasPrefix(got.Error(), tc.lead) {
				t.Fatalf("diagnostic = %q; want first segment %q", got.Error(), tc.lead)
			}
			if !strings.Contains(got.Error(), unavailable) {
				t.Fatalf("diagnostic = %q; want the still-true capability segment to follow", got.Error())
			}
		})
	}
	// A non-reserve caller (settlement, scheduler transfer, plugin route) reaches
	// the same helper with a bare deadline; it must not claim a source boundary.
	t.Run("non-reserve-deadline", func(t *testing.T) {
		got := SafeLifecycleDiagnostic(fmt.Errorf("settlement read: %w", context.DeadlineExceeded))
		if !strings.HasPrefix(got.Error(), deadline) {
			t.Fatalf("diagnostic = %q; want first segment %q", got.Error(), deadline)
		}
		if strings.Contains(got.Error(), "source reservation") {
			t.Fatalf("non-reserve deadline claimed a source reservation: %q", got.Error())
		}
	})
	// Positive control: a reserve refused because the capability really is
	// unavailable is not a deadline and keeps the capability lead.
	t.Run("capability-unavailable", func(t *testing.T) {
		got := SafeLifecycleDiagnostic(errors.New("provider lifecycle capability absent"))
		if got.Error() != unavailable {
			t.Fatalf("diagnostic = %q; want %q", got.Error(), unavailable)
		}
	})
}

type lifecycleDeadlineQueue struct {
	admissionQueue
	submit func(context.Context) error
}

func (q *lifecycleDeadlineQueue) SubmitGuarded(ctx context.Context, params hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	return hostproto.EnqueueResult{}, GuardedSubmissionFailure(q.submit(ctx), params)
}

func TestLifecycleDiagnosticPreparationDeadlineProvenance(t *testing.T) {
	const unavailable = "provider lifecycle capability unavailable"
	providerDeadline := fmt.Errorf("private provider timeout: %w", context.DeadlineExceeded)
	for _, tc := range []struct {
		name      string
		budget    time.Duration
		caller    time.Duration
		immediate error
		want      string
	}{
		{name: "host", budget: time.Second, want: "preparation deadline exceeded (" + unavailable + ")"},
		{name: "provider", budget: time.Minute, immediate: providerDeadline, want: unavailable},
		{name: "provider-bare", budget: time.Minute, immediate: context.DeadlineExceeded, want: unavailable},
		{name: "caller", budget: time.Minute, caller: time.Second, want: unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queue := &lifecycleDeadlineQueue{submit: func(ctx context.Context) error {
				if err := ctx.Err(); err != nil {
					t.Fatalf("submission started with expired context: %v", err)
				}
				if tc.immediate != nil {
					return tc.immediate
				}
				<-ctx.Done()
				if ctx.Err() != context.DeadlineExceeded {
					t.Fatalf("submission context did not report DeadlineExceeded: %v", ctx.Err())
				}
				return context.Cause(ctx)
			}}
			s := NewService(Deps{
				ProjectRoot: t.TempDir(), Enqueuer: queue,
				ProcessResolver: fixtureresolver.New(t), PreparationTimeout: tc.budget,
			})
			p, err := s.PrepareEnqueue(t.Context(), EnqueueInput{
				TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine",
			}, ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer p.FinalizeSession(t.Context())
			ctx := t.Context()
			if tc.caller != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.caller)
				defer cancel()
			}
			_, err = p.Submit(ctx)
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
				errors.Is(err, ErrAdmissionRejected) || errors.Is(err, ErrOccurrenceNeedsRecovery) ||
				ClassifySubmission(err) != SubmissionUnknown ||
				(tc.immediate != nil && !errors.Is(err, tc.immediate)) {
				t.Fatalf("submission classification changed: %v", err)
			}
			var diagnostic *lifecycleDiagnostic
			if !errors.As(err, &diagnostic) {
				t.Fatalf("missing lifecycle diagnostic: %v", err)
			}
			if got := diagnostic.Error(); got != tc.want {
				t.Errorf("diagnostic = %q, want %q", got, tc.want)
			}
		})
	}
}

// Check declarations rather than a second list of wire string literals, so new
// constants cannot silently fall outside the diagnostic's closed vocabulary.
func TestSafeLifecycleDiagnosticCodeVocabularyCoverage(t *testing.T) {
	fset := token.NewFileSet()
	allow, err := parser.ParseFile(fset, "../daemonproto/known_protocol_codes.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body *ast.BlockStmt
	for _, decl := range allow.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "IsKnownProtocolCode" {
			body = fn.Body
		}
	}
	if body == nil {
		t.Fatal("missing closed vocabulary function")
	}
	refs := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := n.X.(*ast.Ident); ok {
				refs[pkg.Name+"."+n.Sel.Name] = true
			}
		case *ast.Ident:
			refs[n.Name] = true
		}
		return true
	})
	for _, pkg := range []struct{ dir, qualifier, prefix string }{
		{"../../../core/plugin/transport", "transport.", "ProtocolCode"},
		{"../../../core/plugin/daemonproto", "publicproto.", "Code"},
		{"../daemonproto", "", "Code"},
	} {
		files, err := filepath.Glob(pkg.dir + "/*.go")
		if err != nil || len(files) == 0 {
			t.Fatalf("vocabulary sources %s: files=%d error=%v", pkg.dir, len(files), err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				group, ok := decl.(*ast.GenDecl)
				if !ok || group.Tok != token.CONST {
					continue
				}
				for _, spec := range group.Specs {
					for _, name := range spec.(*ast.ValueSpec).Names {
						if strings.HasPrefix(name.Name, pkg.prefix) && !refs[pkg.qualifier+name.Name] {
							t.Errorf("%s: %s missing from closed protocol code vocabulary", path, name.Name)
						}
					}
				}
			}
		}
	}
}
