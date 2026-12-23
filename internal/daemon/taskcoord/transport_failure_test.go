package taskcoord

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func transportFixture(t *testing.T) (*Adapter, *adhoclease.EffectAttachment) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	journal := admissionstore.New(path)
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "key", Digest: "digest", Placement: "adhoc", FrozenRequest: json.RawMessage(`{}`)}, func() string { return "fixture-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtime, "")
	if err != nil {
		t.Fatal(err)
	}
	authorityConfig := adhoclease.Config{Path: path, Layout: layout, IssuerDirectory: filepath.Join(t.TempDir(), "issuer")}
	store, err := adhoclease.Open(t.Context(), authorityConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	sourcePath := filepath.Join(root, "source")
	if err := os.Mkdir(sourcePath, 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.EvalSymlinks(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := store.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: source, TaskRef: "fixture-task", TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := store.RequestTaskBinding(t.Context(), grant, "plugin", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := adhoclease.OpenEffectAttachment(t.Context(), path, layout, authorityConfig.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := attachment.Close(); err != nil {
			t.Error(err)
		}
	})
	bootstrap, err := store.ReferenceBootstrap(t.Context(), "plugin")
	if err != nil {
		t.Fatal(err)
	}
	return &Adapter{Bootstrap: bootstrap, Authority: store, Grant: grant, Binding: binding, Scope: daemonproto.AdhocEffectScope{Audience: "plugin", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", TaskRef: grant.TaskRef, TaskLifetime: "lifetime", TaskGeneration: "1", SourceRoot: grant.SourceRoot}}, attachment
}

type unformattableTransportError struct{ formatted *bool }

func (e *unformattableTransportError) Error() string {
	*e.formatted = true
	return "private-nested-bearer"
}

func (e *unformattableTransportError) GoString() string { return e.Error() }

type nestedTransportError struct{ cause error }

func (*nestedTransportError) Error() string   { return "private-wrapper-signature" }
func (e *nestedTransportError) Unwrap() error { return e.cause }

func TestAdhocReferenceNestedCausesSanitizedBeforePersistence(t *testing.T) {
	a, attachment := transportFixture(t)
	p, err := a.Request("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	formatted := false
	leaf := &unformattableTransportError{formatted: &formatted}
	cause := &nestedTransportError{cause: errors.Join(context.DeadlineExceeded, leaf)}
	outcome := a.retainAfterTransportFailure(t.Context(), p, cause, nil)
	db, err := sql.Open("sqlite", attachment.Locator())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var diagnostic string
	if err = db.QueryRowContext(t.Context(), `SELECT last_error FROM adhoc_task_bindings WHERE binding_id=?`, a.Binding.ID).Scan(&diagnostic); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{diagnostic, outcome.Error(), fmt.Sprintf("%#v", outcome), fmt.Sprintf("%#v", sanitizeDiagnostic(cause))} {
		if strings.Contains(text, "private-") {
			t.Fatalf("nested secret persisted/rendered: %q", text)
		}
	}
	if formatted {
		t.Fatal("unknown nested error formatter invoked")
	}
	if !errors.Is(outcome, context.DeadlineExceeded) {
		t.Fatal("safe typed deadline classification lost")
	}
}

type restartTransportError struct{}

func (*restartTransportError) Error() string               { return "private-owner-cause" }
func (*restartTransportError) DaemonRestartRequired() bool { return true }

func TestAdhocReferenceNestedRestartClassificationSurvivesRedaction(t *testing.T) {
	a, _ := transportFixture(t)
	p, err := a.Request("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	outcome := a.retainAfterTransportFailure(t.Context(), p, errors.Join(context.DeadlineExceeded, &restartTransportError{}), nil)
	var restart interface{ DaemonRestartRequired() bool }
	if !errors.As(outcome, &restart) || !restart.DaemonRestartRequired() {
		t.Fatal("redaction masked the daemon restart latch")
	}
	if strings.Contains(outcome.Error(), "private-") {
		t.Fatal("restart cause leaked")
	}
}

func TestTransportFailureHoldIsBoundedAndFencesLateEffects(t *testing.T) {
	a, attachment := transportFixture(t)
	a.SettlementBudget = executor.TerminalDrainBudget
	request, err := a.Request("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	entered, proceed := make(chan struct{}), make(chan struct{})
	committed := make(chan json.RawMessage, 1)
	transportErr := errors.New("transport caller expired")
	a.Call = func(_ context.Context, _ string, raw json.RawMessage) (json.RawMessage, error) {
		p, e := daemonproto.DecodeAdhocEffectParams(raw)
		if e != nil {
			return nil, e
		}
		keys, e := a.Authority.ReferenceKeys(t.Context(), a.Scope.Audience)
		if e != nil {
			return nil, e
		}
		verified, e := daemonproto.AuthenticateAdhocEffectReference(p, daemonproto.AdhocEffectTrust{Scope: a.Scope, Keys: keys})
		if e != nil {
			return nil, e
		}
		go func() {
			close(entered)
			<-proceed
			if e := verified.FirstUseAt(time.Now().UTC(), 0); e != nil {
				committed <- nil
				return
			}
			receipt, e := daemonproto.NewAdhocEffectReceipt(p, "reserved", "")
			if e != nil {
				committed <- nil
				return
			}
			response, e := json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
			if e != nil {
				committed <- nil
				return
			}
			committed <- response
		}()
		<-entered
		return nil, transportErr
	}
	_, err = a.Execute(t.Context(), request)
	if !errors.Is(err, transportErr) {
		t.Fatal("transport identity lost:", err)
	}
	var recovery *TaskBindingRecoveryError
	if !errors.As(err, &recovery) {
		t.Fatal("missing typed recovery result")
	}
	assertBindingPhase(t, a, attachment.Locator(), "requested")
	if err = a.Authority.Fence(t.Context(), a.Grant); err == nil {
		t.Fatal("retirement overtook live provider right")
	}
	late, e := a.Request("reserve", struct{}{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.Execute(t.Context(), late); e == nil {
		t.Fatal("new reference admitted after loss")
	}
	close(proceed)
	response := <-committed
	if len(response) == 0 {
		t.Fatal("previously admitted provider right could not commit")
	}
	original, e := a.Authority.ReadIssuedTaskEffect(t.Context(), a.Grant, request.Operation.OperationID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.acknowledge(t.Context(), original, response); e != nil {
		t.Fatal(e)
	}
	if e = a.Authority.Fence(t.Context(), a.Grant); e != nil {
		t.Fatal(e)
	}
	assertBindingPhase(t, a, attachment.Locator(), "held")
}
func TestTransportFailureHoldsFreeGateAndFencesLateEffects(t *testing.T) {
	a, attachment := transportFixture(t)
	request, err := a.Request("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	transportErr := errors.New("transport failed")
	a.Call = func(context.Context, string, json.RawMessage) (json.RawMessage, error) { return nil, transportErr }
	_, err = a.Execute(t.Context(), request)
	if !errors.Is(err, transportErr) {
		t.Fatal("transport identity lost:", err)
	}
	var recovery *TaskBindingRecoveryError
	if !errors.As(err, &recovery) || recovery.BindingID != a.Binding.ID || recovery.OperationID != request.Operation.OperationID {
		t.Fatalf("transport failure lost binding recovery identity: %v", err)
	}
	assertBindingPhase(t, a, attachment.Locator(), "requested")
	if err = a.Authority.Fence(t.Context(), a.Grant); err == nil {
		t.Fatal("unreachable provider permitted hard retirement")
	}
}

func assertBindingPhase(t *testing.T, a *Adapter, locator, want string) {
	t.Helper()
	db, err := sql.Open("sqlite", locator)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var phase string
	if err := db.QueryRowContext(t.Context(), "SELECT phase FROM adhoc_task_bindings WHERE binding_id=?", a.Binding.ID).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase != want {
		t.Fatalf("binding phase=%s want=%s", phase, want)
	}
}

func TestAdhocReferenceTypedRefusalSurvivesRedaction(t *testing.T) {
	const secret = "private-protocol-cause"
	original := daemonproto.AdhocReferenceFailure("adhoc_reference_cross_lease")
	original.Message = secret
	original.Details["private"] = secret
	safe := sanitizeDiagnostic(fmt.Errorf("private wrapper: %w", original))
	var pe *transport.ProtocolError
	if !errors.As(safe, &pe) || pe.ErrorKind() != "adhoc_reference_cross_lease" {
		t.Fatal("redaction discarded the typed refusal")
	}
	raw, err := json.Marshal(pe)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(fmt.Sprintf("%#v", safe), secret) {
		t.Fatal("typed diagnostic forwarded raw evidence")
	}
	if !errors.Is(safe, original) {
		t.Fatal("redaction lost private identity matching")
	}
}

// The test cut-off prevents a broken recursive walker from exhausting the
// process stack; a correct bounded traversal never reaches the cut-off.
type countedRecoveryCycle struct {
	next   error
	visits *int
}

func (*countedRecoveryCycle) Error() string { return "private cyclic cause" }
func (c *countedRecoveryCycle) Unwrap() error {
	(*c.visits)++
	if *c.visits > 64 {
		return nil
	}
	return c.next
}
func TestSafeDiagnosticProviderUnavailableNotConflict(t *testing.T) {
	unavailable := sanitizeDiagnostic(daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable"))
	if unavailable == nil || !strings.Contains(unavailable.Error(), "adhoc_reference_provider_unavailable") {
		t.Fatalf("diagnostic does not name provider unavailability: %v", unavailable)
	}
	if strings.Contains(unavailable.Error(), "protocol_conflict") {
		t.Fatalf("provider unavailability mislabeled as conflict: %v", unavailable)
	}
	var refusal *transport.ProtocolError
	if !errors.As(unavailable, &refusal) || refusal.ErrorKind() != "adhoc_reference_provider_unavailable" {
		t.Fatalf("typed provider unavailability lost: %v", refusal)
	}

	reused := sanitizeDiagnostic(daemonproto.AdhocReferenceFailure("adhoc_reference_reused"))
	if reused == nil || !strings.Contains(reused.Error(), "protocol_conflict") || !strings.Contains(reused.Error(), "adhoc_reference_reused") {
		t.Fatalf("genuine conflict lost its classification: %v", reused)
	}
	refusal = nil
	if !errors.As(reused, &refusal) || refusal.ErrorKind() != "adhoc_reference_reused" {
		t.Fatalf("typed conflict refusal lost: %v", refusal)
	}
}

func TestAdhocReferenceCyclicRecoveryCauseIsBounded(t *testing.T) {
	visits := 0
	cycle := &TaskBindingRecoveryError{BindingID: "binding", OperationID: "operation"}
	cycle.Err = &countedRecoveryCycle{next: cycle, visits: &visits}
	safe := sanitizeDiagnostic(cycle)
	if safe == nil || visits > 64 || strings.Contains(fmt.Sprintf("%#v", safe), "Err:") {
		t.Fatalf("cyclic traversal escaped bound: visits=%d", visits)
	}
	visits = 0
	if cycle.DaemonRestartRequired() || visits > 64 {
		t.Fatalf("cyclic classification escaped bound: visits=%d", visits)
	}
}
