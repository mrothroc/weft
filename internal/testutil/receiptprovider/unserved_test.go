package receiptprovider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// A bare New provider is a lifecycle-only fixture: New leaves settlement nil
// (provider.go) and only OpenSettlement or restore allocates it. Every
// settlement writer and reader therefore has to refuse explicitly instead of
// dereferencing the missing ledger.

func pendingFixture() daemonproto.DispatchPendingEscalation {
	return daemonproto.DispatchPendingEscalation{ID: "decision", TaskID: "task", Revision: "pending-r1", Question: "question", Options: []string{}, Metadata: map[string]string{}}
}

// readFixture builds parameters that decode cleanly, so a refusal can only come
// from the missing settlement store and not from parameter validation.
func readFixture(p *Provider) daemonproto.DispatchLifecycleReadParams {
	return daemonproto.DispatchLifecycleReadParams{
		Version: 1,
		Binding: daemonproto.DispatchLifecycleBinding{
			AuthorityID:          "authority",
			Scope:                "scope",
			AdmissionKey:         "admission",
			ProviderAdmissionKey: "provider-admission",
			RunID:                "run",
			InputDigest:          strings.Repeat("a", 64),
			TaskID:               "task",
			SessionID:            "session",
			PreparationID:        "preparation",
			RepoRoot:             "/project",
		},
		Handle:                    daemonproto.DispatchLifecycleHandle{Generation: "1", ClaimID: "claim", Token: "token"},
		ExpectedProviderNamespace: p.Namespace,
	}
}

// expectSettlementRefusal requires an explicit shared refusal and reports a
// panic as the failure this suite exists to prevent.
func expectSettlementRefusal(t *testing.T, name string, call func() error) {
	t.Helper()
	defer func() {
		if caught := recover(); caught != nil {
			t.Fatalf("%s panicked instead of refusing: %v", name, caught)
		}
	}()
	err := call()
	if err == nil {
		t.Fatalf("%s returned a nil error while settlement is not served", name)
	}
	if err.Error() != "settlement not served" {
		t.Fatalf("%s returned %q, want %q", name, err.Error(), "settlement not served")
	}
	if !errors.Is(err, errSettlementNotServed) {
		t.Fatalf("%s refusal is not the shared errSettlementNotServed sentinel: %v", name, err)
	}
}

func TestUnservedAddPendingRefuses(t *testing.T) {
	p := New(Hooks{})
	defer func() {
		if caught := recover(); caught != nil {
			t.Fatalf("AddPending panicked without settlement: %v", caught)
		}
	}()
	err := p.AddPending(pendingFixture())
	if err == nil || err.Error() != "settlement not served" {
		t.Fatalf("AddPending without settlement: error=%v", err)
	}
	if !errors.Is(err, errSettlementNotServed) {
		t.Fatalf("AddPending refusal is not the shared sentinel: %v", err)
	}
	if p.settlement != nil {
		t.Fatal("refused AddPending opened a settlement ledger")
	}
}

func TestUnservedAnswerPendingRefuses(t *testing.T) {
	p := New(Hooks{})
	defer func() {
		if caught := recover(); caught != nil {
			t.Errorf("AnswerPending panicked without settlement: %v", caught)
		}
	}()
	err := p.AnswerPending(context.Background(), "decision")
	if err == nil || err.Error() != "settlement not served" {
		t.Fatalf("AnswerPending without settlement: %v", err)
	}
}

func TestUnservedSettlementBackendWritersAndReaders(t *testing.T) {
	p := New(Hooks{})
	backend := p.SettlementBackend()
	cases := []struct {
		name string
		call func() error
	}{
		{"ListPending", func() error {
			_, err := p.SettlementBackend().ListPending(context.Background(), daemonproto.DispatchSettlementPendingParams{Version: 1, ExpectedProviderNamespace: p.Namespace, RepoRoot: "/project", TaskID: "task"})
			return err
		}},
		{"Read", func() error {
			_, err := p.SettlementBackend().Read(context.Background(), readFixture(p))
			return err
		}},
		{"InvokeListPending", func() error {
			_, err := p.Invoke(context.Background(), daemonproto.MethodEscalationListPending, []byte(`{"version":1,"expected_provider_namespace":"`+p.Namespace+`","repo_root":"/project","task_id":"task"}`))
			return err
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			expectSettlementRefusal(t, test.name, test.call)
		})
	}
	// The backend handed out above must stay inert: no late allocation and no
	// second, differently-worded refusal.
	if p.settlement != nil {
		t.Fatal("refused backend read opened a settlement ledger")
	}
	if _, err := backend.Contract(context.Background()); err == nil || err.Error() != "settlement not served" {
		t.Fatalf("backend Contract without settlement: %v", err)
	}
}

func TestUnservedRefusalsAreRepeatable(t *testing.T) {
	p := New(Hooks{})
	for attempt := 0; attempt < 3; attempt++ {
		if err := p.AddPending(pendingFixture()); err == nil || err.Error() != "settlement not served" {
			t.Fatalf("attempt %d AddPending: %v", attempt, err)
		}
		if err := p.AnswerPending(context.Background(), "decision"); err == nil || err.Error() != "settlement not served" {
			t.Fatalf("attempt %d AnswerPending: %v", attempt, err)
		}
		if _, err := p.ResolutionReceipts(); err == nil || err.Error() != "settlement not served" {
			t.Fatalf("attempt %d ResolutionReceipts: %v", attempt, err)
		}
		if p.storageErr != nil {
			t.Fatalf("attempt %d refusal poisoned storage: %v", attempt, p.storageErr)
		}
	}
}

// The refusal must not change anything once settlement is served.
func TestSettlementServedWritersUnchanged(t *testing.T) {
	p, err := OpenSettlement(t.TempDir() + "/provider.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.AddPending(pendingFixture()); err != nil {
		t.Fatalf("served AddPending: %v", err)
	}
	if err = p.AddPending(pendingFixture()); err == nil || errors.Is(err, errSettlementNotServed) {
		t.Fatalf("served AddPending duplicate: %v", err)
	}
	rows, err := p.SettlementBackend().ListPending(context.Background(), daemonproto.DispatchSettlementPendingParams{Version: 1, ExpectedProviderNamespace: p.Namespace, RepoRoot: "/project", TaskID: "task"})
	if err != nil || len(rows.Escalations) != 1 {
		t.Fatalf("served ListPending: rows=%v error=%v", rows.Escalations, err)
	}
	if err = p.AnswerPending(context.Background(), "decision"); err != nil {
		t.Fatalf("served AnswerPending: %v", err)
	}
	if _, err = p.ResolutionReceipts(); err != nil {
		t.Fatalf("served ResolutionReceipts: %v", err)
	}
}
