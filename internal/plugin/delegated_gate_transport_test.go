package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin/plugintest/delegatedgate"
)

const delegatedFixtureBearer = "fixture-gate-ingress-secret"

func TestDelegatedGateChild(t *testing.T) {
	if endpoint, ok := delegatedgate.ChildEndpoint(os.Args); ok {
		if err := delegatedgate.Serve(t.Context(), os.Stdin, os.Stdout, os.Stderr, endpoint); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
}

func delegatedFixture(t *testing.T, endpoint string) (*ComponentRouter, *StdioTransport) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rt := NewRecoverableTransport(self, DefaultRecoveryConfig(), delegatedgate.ChildArgs("TestDelegatedGateChild", endpoint)...)
	manifest, err := ParseManifest([]byte(`
name: delegated-fixture
version: 1.0.0
transport: stdio
binary: fixture
components:
  review:
    enabled: true
    handles_gate_types: [declared, ordinary, diagnostic]
    config: {review_kind_by_type: {declared: [fixture-kind], ordinary: [fixture-kind], diagnostic: [fixture-kind]}}
    delegated_gate_methods:
      - method: evaluate
        gates: [declared, diagnostic]
`))
	if err != nil {
		t.Fatal(err)
	}
	pm := NewPluginManager()
	pm.LoadEmbeddedWithTransport(manifest, rt)
	t.Cleanup(func() { _ = rt.Close() })
	if err := pm.Activate(manifest.Name, []string{"review"}); err != nil {
		t.Fatal(err)
	}
	return NewComponentRouter(pm), rt.CurrentTransport()
}

func fixtureGateReader(ctx context.Context) (*wire.GateExecutionCredential, time.Time, context.Context, error) {
	return wire.NewGateExecutionCredential("task", delegatedFixtureBearer), time.Now().Add(time.Minute), ctx, nil
}

func TestDelegatedGateDeclarationAndAuthentication(t *testing.T) {
	endpoint := delegatedgate.NewEndpoint(t, "task", delegatedFixtureBearer)
	router, _ := delegatedFixture(t, endpoint.URL())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, name := range []string{"declared", "ordinary"} {
		evaluation, err := EvaluateGateComponent(ctx, router, "review", name, json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`), wire.GateCredentialReader(fixtureGateReader))
		if err != nil || evaluation == nil || !evaluation.Result.Passed {
			t.Fatalf("%s gate failed: %v", name, err)
		}
	}
	if endpoint.Authenticated() != 1 || endpoint.Attempts() != 1 || endpoint.ReviewKind() != "fixture-kind" {
		t.Fatal("only the declaring gate should authenticate")
	}
	session := delegatedgate.NewSessionEndpoint(t)
	sessionRouter, _ := delegatedFixture(t, session.SessionEndpoint())
	evaluation, err := EvaluateGateComponent(ctx, sessionRouter, "review", "declared", json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`))
	if err != nil || evaluation == nil || !evaluation.Result.Passed || session.Authenticated() != 1 {
		t.Fatalf("session-authenticated gate failed: %v", err)
	}
	_, err = EvaluateGateComponent(ctx, router, "review", "declared", json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`))
	if !isFixtureWorkerRefusal(err) || endpoint.Attempts() != 1 {
		t.Fatalf("worker-mode provider did not refuse an ordinary declared frame: %v", err)
	}
}

func isFixtureWorkerRefusal(err error) bool {
	var refusal *ProtocolError
	return errors.As(err, &refusal) && refusal.ErrorKind() == "worker_session_unavailable" &&
		refusal.Message == "fixture requires the declared acquisition credential"
}

func TestDelegatedGateOrdinaryEchoesBinding(t *testing.T) {
	router, _ := delegatedFixture(t, "")
	evaluation, err := EvaluateGateComponent(t.Context(), router, "review", "ordinary", json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`))
	if err != nil {
		t.Fatal(err)
	}
	if evaluation == nil || evaluation.Result == nil || !evaluation.Result.Passed || evaluation.Result.GateName != "ordinary" {
		t.Fatalf("want passing ordinary result, got %+v", evaluation)
	}
}

func TestDelegatedGateIngressRedactsCredential(t *testing.T) {
	router, stdio := delegatedFixture(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	progress := make(chan string, 4)
	ctx = WithProgress(ctx, func(value string) { progress <- value })
	_, err := EvaluateGateComponent(ctx, router, "review", "diagnostic", json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`), wire.GateCredentialReader(fixtureGateReader))
	var refusal *ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != "fixture_diagnostic" {
		t.Fatal("fixture did not emit diagnostic refusal")
	}
	details, _ := json.Marshal(refusal.Details)
	if strings.Contains(err.Error()+string(details), delegatedFixtureBearer) || !strings.Contains(err.Error(), secretRedactionMarker) {
		t.Fatal("delegated bearer escaped error ingress")
	}
	select {
	case message := <-progress:
		if strings.Contains(message, delegatedFixtureBearer) || !strings.Contains(message, "fixture progress") {
			t.Fatal("progress was not safely retained")
		}
	case <-ctx.Done():
		t.Fatal("missing progress observation")
	}
	if err := GracefulShutdown(stdio); err != nil {
		t.Fatal(err)
	}
	if stderr := string(stdio.Stderr()); strings.Contains(stderr, delegatedFixtureBearer) || !strings.Contains(stderr, "fixture stderr") {
		t.Fatal("stderr was not safely retained")
	}
}

func TestDelegatedGateRefusesCredentialAfterWriteWait(t *testing.T) {
	router, stdio := delegatedFixture(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ordinary, revoke := context.WithCancel(ctx)
	defer revoke()
	if err := stdio.writeMu.LockContext(ctx); err != nil {
		t.Fatal(err)
	}
	admitted := make(chan struct{}, 1)
	result := make(chan error, 1)
	go func() {
		_, err := EvaluateGateComponent(ctx, router, "review", "diagnostic", json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`), func(context.Context) (*wire.GateExecutionCredential, time.Time, context.Context, error) {
			if ordinary.Err() != nil {
				return nil, time.Time{}, nil, nil
			}
			select {
			case admitted <- struct{}{}:
			default:
			}
			return wire.NewGateExecutionCredential("task", delegatedFixtureBearer), time.Now().Add(time.Minute), ordinary, nil
		})
		result <- err
	}()
	select {
	case <-admitted:
	case <-ctx.Done():
		stdio.writeMu.Unlock()
		t.Fatal("credential send did not reach the write wait")
	}
	revoke()
	stdio.writeMu.Unlock()
	var refusal *ProtocolError
	if err := <-result; !errors.As(err, &refusal) || refusal.ErrorKind() != "worker_session_unavailable" {
		t.Fatalf("revoked credential was not refused before the write: %v", err)
	}
}

func TestDelegatedGateHTTPManifestRefused(t *testing.T) {
	_, err := ParsePackageManifest([]byte(`{"name":"fixture","version":"1","entry_point":"http://127.0.0.1","transport":"http","components":{"review":{"enabled":true,"delegated_gate_methods":[{"method":"evaluate","gates":["declared"]}]}}}`))
	if err == nil {
		t.Fatal("HTTP manifest accepted delegated delivery")
	}
}

func TestDelegatedGateOrdinaryFieldsRejectCredential(t *testing.T) {
	router, _ := delegatedFixture(t, "")
	for _, name := range []string{"ordinary", "diagnostic"} {
		evidence, _ := json.Marshal(map[string]string{"project_data": delegatedFixtureBearer, "review_kind": "fixture-kind"})
		_, err := EvaluateGateComponent(t.Context(), router, "review", name, evidence, fixtureGateReader)
		var refusal *ProtocolError
		if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || strings.Contains(err.Error(), delegatedFixtureBearer) {
			t.Fatal("ordinary gate fields admitted or exposed a credential")
		}
	}
}

func TestDelegatedGateWithoutNegotiatedSupport(t *testing.T) {
	tpt := NewStdioTransport("unused")
	_, err := tpt.sendDelegatedGate(t.Context(), &Request{Params: json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`)}, fixtureGateReader, nil)
	var refusal *ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != "delegated_gate_protocol_unsupported" {
		t.Fatal("child without negotiation was treated as delegated-capable")
	}
}

func TestDelegatedGateUsesOnlySelectedOwnersDeclaration(t *testing.T) {
	router, _ := delegatedFixture(t, "")
	selected := NewEmbeddedTransport()
	t.Cleanup(func() { _ = selected.Close() })
	var calls int
	if err := selected.RegisterHandler("review", "evaluate", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		calls++
		if strings.Contains(string(params), delegatedFixtureBearer) {
			t.Fatal("ordinary dispatch contained a bearer")
		}
		return json.RawMessage(`{"passed":true,"gate_name":"declared"}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	manifest, err := ParseManifest([]byte(`{"name":"higher-ranked","version":"1","transport":"stdio","binary":"fixture","components":{"review":{"enabled":true,"config":{"review_kind_by_type":{"declared":["fixture-kind"]}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	router.manager.LoadDiscoveredWithTransport(DiscoveredPlugin{Manifest: manifest, Source: SourceProject}, selected)
	evaluation, err := EvaluateGateComponent(t.Context(), router, "review", "declared", json.RawMessage(`{"project_data":{},"review_kind":"fixture-kind"}`), fixtureGateReader)
	if err != nil || evaluation == nil || !evaluation.Result.Passed || calls != 1 {
		t.Fatalf("losing owner's declaration influenced the selected provider: %v", err)
	}
}

func TestDelegatedGateRefusesWithoutAuthority(t *testing.T) {
	for _, state := range []string{"missing", "empty-token", "released", "lost", "expired", "settled", "accepted", "past-deadline"} {
		t.Run(state, func(t *testing.T) {
			stdio := NewStdioTransport("unused")
			stdio.delegatedGateSupport.Store(true)
			// A pipe records writes without starting a child. A refusal must leave it empty.
			pipe, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := pipe.Close(); err != nil {
					t.Errorf("closing gate fixture pipe: %v", err)
				}
			})
			stdio.stdin = writer
			var loss *executor.LeaseLostError
			read := func(ctx context.Context) (*wire.GateExecutionCredential, time.Time, context.Context, error) {
				switch state {
				case "released", "settled", "accepted":
					closed, cancel := context.WithCancel(ctx)
					cancel()
					return wire.NewGateExecutionCredential("task", delegatedFixtureBearer), time.Now().Add(time.Minute), closed, nil
				case "lost", "expired":
					reason := executor.LeaseLossOwnerMismatch
					if state == "expired" {
						reason = executor.LeaseLossExpired
					}
					loss = &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: reason}}
					return nil, time.Time{}, nil, loss
				case "past-deadline":
					return wire.NewGateExecutionCredential("task", delegatedFixtureBearer), time.Now().Add(-time.Second), ctx, nil
				default:
					return nil, time.Time{}, nil, nil
				}
			}
			var reader wire.GateCredentialReader = read
			if state == "missing" {
				reader = nil
			}
			decl := map[string][]string{"evaluate": {"declared"}}
			req := &Request{Method: "evaluate", Params: json.RawMessage(`{"gate_name":"declared"}`)}
			ctx, cancel := context.WithTimeout(wire.WithRequiredGateCredential(t.Context()), time.Second)
			defer cancel()
			_, err = sendRoutedInvocation(ctx, "fixture", req, &gateInvocation{name: "declared", reader: reader}, stdio, decl, func() error { return nil })
			_ = writer.Close()
			var refusal *ProtocolError
			if !errors.As(err, &refusal) || refusal.Code != "UNAUTHORIZED" || refusal.ErrorKind() != "worker_session_unavailable" {
				t.Errorf("declaring gate did not return the authority refusal: %v", err)
			}
			if loss != nil && !errors.Is(err, loss) {
				t.Errorf("declaring gate lost the typed lease cause: %v", err)
			}
			var b [1]byte
			if n, _ := pipe.Read(b[:]); n != 0 {
				t.Fatal("pool authority refusal sent a gate frame")
			}
		})
	}
}
