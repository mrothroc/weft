package designtransition

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func draftDesign(t *testing.T) (designapproval.Ports, *model.Design) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.New(t.TempDir()+"/test.db", t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "p"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "t", NeedsDesign: true})
	if err != nil {
		t.Fatal(err)
	}
	design, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: task.ID, Content: "<problem_analysis>x</problem_analysis>", Author: "author"})
	if err != nil {
		t.Fatal(err)
	}
	return designapproval.PortsFromStore(store), design
}

func TestRunAcceptsUngatedEdgeWithoutReadingEvidence(t *testing.T) {
	design := &model.Design{ID: "d", TaskID: "t", Status: string(model.DesignStatusDraft)}
	// Zero ports refuse every evidence read, so acceptance proves none happened.
	if err := Run(context.Background(), designapproval.Ports{}, design, string(model.DesignStatusRejected)); err != nil {
		t.Fatalf("ungated edge: %v", err)
	}
}

func TestRunReturnsEvidenceErrorUnchangedOnGatedEdge(t *testing.T) {
	design := &model.Design{ID: "d", TaskID: "t", Status: string(model.DesignStatusDraft)}
	err := Run(context.Background(), designapproval.Ports{}, design, string(model.DesignStatusApproved))
	var failure *Failure
	var blocked *Blocked
	if !errors.Is(err, model.ErrServiceUnavailable) || errors.As(err, &failure) || errors.As(err, &blocked) {
		t.Fatalf("want the resolver's ErrServiceUnavailable unwrapped by this package, got %v", err)
	}
}

func TestRunBlocksGatedEdgeWithoutApproval(t *testing.T) {
	ports, design := draftDesign(t)
	err := Run(context.Background(), ports, design, string(model.DesignStatusApproved))
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("want *Blocked for an unapproved draft, got %v", err)
	}
	if blocked.DesignID != design.ID || blocked.To != string(model.DesignStatusApproved) || len(blocked.Violations) == 0 {
		t.Fatalf("blocked = %+v", blocked)
	}
	want := "design " + design.ID + " cannot transition to approved: "
	if !strings.HasPrefix(blocked.Error(), want) || !strings.Contains(blocked.Error(), "\n  1. [") {
		t.Fatalf("message = %q", blocked.Error())
	}
}

func TestRunReportsFailureWhenABoundGateHasNoRunner(t *testing.T) {
	ports, design := draftDesign(t)
	def := &process.ProcessDefinition{GateBindings: []process.GateBinding{{From: "draft", To: "rejected", Gate: "not_registered_here"}}}
	err := run(context.Background(), def, ports, design, "rejected")
	var failure *Failure
	if !errors.As(err, &failure) || failure.Stage != "execute" {
		t.Fatalf("want *Failure at execute, got %v", err)
	}
	if !strings.HasPrefix(failure.Error(), "design transition gate failed to execute: ") {
		t.Fatalf("message = %q", failure.Error())
	}
}

// Every gate the shipped design lifecycle binds must have a runner here, or
// the edge would fail at execute instead of being evaluated.
func TestEveryBoundDesignGateHasARunner(t *testing.T) {
	def, sm, err := Lifecycle()
	if err != nil || sm == nil {
		t.Fatalf("lifecycle: %v", err)
	}
	if len(def.GateBindings) == 0 {
		t.Fatal("design lifecycle binds no gate; this test would prove nothing")
	}
	for _, b := range def.GateBindings {
		if _, ok := gateFuncs()[b.Gate]; !ok {
			t.Errorf("gate %q bound to %s -> %s has no runner", b.Gate, b.From, b.To)
		}
	}
}
