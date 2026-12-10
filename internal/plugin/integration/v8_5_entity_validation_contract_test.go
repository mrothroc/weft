package integration_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/entity"
)

const inventoryKind = entity.Kind("stock-item")

type mockInventoryProvider struct {
	next    int
	records map[string]entity.Record
}

var (
	_ entity.Provider           = (*mockInventoryProvider)(nil)
	_ entity.ValidationProvider = (*mockInventoryProvider)(nil)
)

func newMockInventoryProvider() *mockInventoryProvider {
	return &mockInventoryProvider{records: map[string]entity.Record{}}
}

func (p *mockInventoryProvider) Kinds() []entity.Kind {
	return []entity.Kind{inventoryKind}
}

func (p *mockInventoryProvider) Capabilities(kind entity.Kind) entity.Capabilities {
	if kind != inventoryKind {
		return entity.Capabilities{}
	}
	return entity.Capabilities{Create: true, Get: true, List: true, Validate: true}
}

func (p *mockInventoryProvider) Create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	if _, err := p.Validate(ctx, entity.ValidationOp{
		Operation: entity.ValidationOperationCreate,
		Kind:      op.Kind,
		Data:      op.Data,
	}); err != nil {
		return entity.Record{}, err
	}
	p.next++
	now := time.Date(2026, 6, 1, 10, p.next, 0, 0, time.UTC)
	record := entity.Record{
		Ref:       entity.Ref{Kind: inventoryKind, ID: fmt.Sprintf("stock-%03d", p.next)},
		Data:      cloneInventoryData(op.Data),
		Version:   fmt.Sprintf("v%d", p.next),
		CreatedAt: now,
		UpdatedAt: now,
	}
	p.records[record.Ref.ID] = record
	return record, nil
}

func (p *mockInventoryProvider) Get(_ context.Context, op entity.GetOp) (entity.Record, error) {
	record, ok := p.records[op.Ref.ID]
	if op.Ref.Kind != inventoryKind || !ok {
		return entity.Record{}, fmt.Errorf("%w: %v", entity.ErrNotFound, op.Ref)
	}
	return record, nil
}

func (p *mockInventoryProvider) List(_ context.Context, op entity.ListOp) ([]entity.Record, error) {
	if op.Kind != inventoryKind {
		return nil, fmt.Errorf("%w: %q", entity.ErrInvalid, op.Kind)
	}
	out := make([]entity.Record, 0, len(p.records))
	for _, record := range p.records {
		out = append(out, record)
	}
	return out, nil
}

func (p *mockInventoryProvider) Update(context.Context, entity.UpdateOp) (entity.Record, error) {
	return entity.Record{}, entity.ErrProviderUnavailable
}

func (p *mockInventoryProvider) Delete(context.Context, entity.DeleteOp) error {
	return entity.ErrProviderUnavailable
}

func (p *mockInventoryProvider) BatchUpdate(context.Context, entity.BatchUpdateOp) (int, error) {
	return 0, entity.ErrProviderUnavailable
}

func (p *mockInventoryProvider) Transition(context.Context, entity.LifecycleOp) (entity.Record, error) {
	return entity.Record{}, entity.ErrProviderUnavailable
}

func (p *mockInventoryProvider) History(context.Context, entity.Ref) ([]entity.Transition, error) {
	return nil, entity.ErrProviderUnavailable
}

func (p *mockInventoryProvider) Validate(_ context.Context, op entity.ValidationOp) (entity.ValidationResult, error) {
	kind := op.Kind
	if kind == "" {
		kind = op.Ref.Kind
	}
	if !p.Capabilities(kind).Validate {
		return entity.ValidationResult{}, fmt.Errorf("%w: %q", entity.ErrProviderUnavailable, kind)
	}
	if op.Extras["auth"] == "missing" {
		return entity.ValidationResult{}, fmt.Errorf("%w: auth required", entity.ErrUnauthorized)
	}
	if op.Extras["zone"] == "sealed" {
		return entity.ValidationResult{}, fmt.Errorf("%w: zone sealed", entity.ErrForbidden)
	}
	if op.Current != nil && op.IfMatchVersion != "" && op.IfMatchVersion != op.Current.Version {
		return entity.ValidationResult{}, fmt.Errorf("%w: version mismatch", entity.ErrConflict)
	}

	switch op.Operation {
	case entity.ValidationOperationCreate:
		if sku, _ := op.Data["sku"].(string); sku == "" {
			return entity.ValidationResult{}, fmt.Errorf("%w: sku required", entity.ErrInvalid)
		}
		if qty, ok := op.Data["quantity"].(int); !ok || qty < 0 {
			return entity.ValidationResult{}, fmt.Errorf("%w: quantity must be non-negative integer", entity.ErrInvalid)
		}
		if op.Data["quantity"] == 0 {
			return entity.ValidationResult{Warnings: []entity.ValidationIssue{{Field: "quantity", Code: "empty-bin"}}}, nil
		}
		return entity.ValidationResult{Annotations: map[string]any{"checked": "inventory"}}, nil
	case entity.ValidationOperationUpdate:
		if op.Ref.ID == "" {
			return entity.ValidationResult{}, fmt.Errorf("%w: ref required", entity.ErrInvalid)
		}
		if _, ok := p.records[op.Ref.ID]; !ok {
			return entity.ValidationResult{}, fmt.Errorf("%w: %s", entity.ErrNotFound, op.Ref.ID)
		}
		return entity.ValidationResult{}, nil
	default:
		return entity.ValidationResult{}, fmt.Errorf("%w: operation %q", entity.ErrInvalid, op.Operation)
	}
}

func cloneInventoryData(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func TestV85InventoryProviderValidationSurface(t *testing.T) {
	p := newMockInventoryProvider()
	if got := p.Capabilities(inventoryKind); !got.Create || !got.Get || !got.List || !got.Validate {
		t.Fatalf("capabilities = %+v", got)
	}

	created, err := p.Create(context.Background(), entity.CreateOp{
		Kind: inventoryKind,
		Data: map[string]any{"sku": "A-100", "quantity": 7, "bin": "north"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Ref.Kind != inventoryKind || created.Lifecycle != "" {
		t.Fatalf("record metadata = %+v", created)
	}

	ok, err := p.Validate(context.Background(), entity.ValidationOp{
		Operation: entity.ValidationOperationCreate,
		Kind:      inventoryKind,
		Data:      map[string]any{"sku": "B-200", "quantity": 0},
	})
	if err != nil {
		t.Fatalf("Validate create: %v", err)
	}
	if len(ok.Warnings) != 1 || ok.Warnings[0].Code != "empty-bin" {
		t.Fatalf("warnings = %+v", ok.Warnings)
	}

	if _, err := p.Validate(context.Background(), entity.ValidationOp{
		Operation: entity.ValidationOperationCreate,
		Kind:      inventoryKind,
		Data:      map[string]any{"quantity": 1},
	}); !errors.Is(err, entity.ErrInvalid) {
		t.Fatalf("missing sku err=%v want ErrInvalid", err)
	}
	if _, err := p.Validate(context.Background(), entity.ValidationOp{
		Operation: entity.ValidationOperationUpdate,
		Ref:       entity.Ref{Kind: inventoryKind, ID: "missing"},
	}); !errors.Is(err, entity.ErrNotFound) {
		t.Fatalf("missing record err=%v want ErrNotFound", err)
	}
	if _, err := p.Validate(context.Background(), entity.ValidationOp{
		Operation:      entity.ValidationOperationUpdate,
		Ref:            created.Ref,
		Current:        &created,
		IfMatchVersion: "stale",
	}); !errors.Is(err, entity.ErrConflict) {
		t.Fatalf("stale err=%v want ErrConflict", err)
	}
	if _, err := p.Validate(context.Background(), entity.ValidationOp{
		Operation: entity.ValidationOperationCreate,
		Kind:      inventoryKind,
		Data:      map[string]any{"sku": "C-300", "quantity": 1},
		Extras:    map[string]any{"auth": "missing"},
	}); !errors.Is(err, entity.ErrUnauthorized) {
		t.Fatalf("auth err=%v want ErrUnauthorized", err)
	}
	if _, err := p.Validate(context.Background(), entity.ValidationOp{
		Operation: entity.ValidationOperationCreate,
		Kind:      inventoryKind,
		Data:      map[string]any{"sku": "C-300", "quantity": 1},
		Extras:    map[string]any{"zone": "sealed"},
	}); !errors.Is(err, entity.ErrForbidden) {
		t.Fatalf("forbidden err=%v want ErrForbidden", err)
	}
	if _, err := p.Validate(context.Background(), entity.ValidationOp{
		Operation: entity.ValidationOperationCreate,
		Kind:      "unknown-kind",
		Data:      map[string]any{"sku": "C-300", "quantity": 1},
	}); !errors.Is(err, entity.ErrProviderUnavailable) {
		t.Fatalf("unknown kind err=%v want ErrProviderUnavailable", err)
	}
}
