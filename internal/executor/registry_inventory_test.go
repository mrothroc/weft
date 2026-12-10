package executor

import (
	"context"
	"testing"
	"time"
)

func TestNilRegistryNamesCallback(t *testing.T) {
	defer func() {
		if value := recover(); value != nil {
			t.Errorf("nil-bound names callback panicked: %v", value)
		}
	}()
	var registry *ExecutorRegistry
	if source, ok := any(registry).(inventoryNamesSource); ok {
		if got := source.InventoryNames(); len(got) != 0 {
			t.Fatalf("nil inventory names = %v", got)
		}
	}
	names := registry.RegisteredNames
	if got := names(); len(got) != 0 {
		t.Fatalf("nil registry names = %v", got)
	}
}

// Interfaces keep the behavioral test runnable against the pre-inventory base.
type inventorySetter interface{ SetInventoryNames([]string) error }
type inventoryNamesSource interface{ InventoryNames() []string }

func TestRegistryInventoryProjections(t *testing.T) {
	for _, empty := range []bool{false, true} {
		r := NewExecutorRegistry()
		r.RegisterAdapter("fixture", func(ExecutorConfig) (Executor, error) { return NewMockExecutor(), nil })
		if err := r.LoadFromConfig([]ExecutorConfig{{Name: "auto", Adapter: "fixture", MaxConcurrent: 1}, {Name: "named", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
			t.Fatal(err)
		}
		if len(r.List()) != 2 {
			t.Fatal("legacy registration lost inventory")
		}
		selected := []string{"auto"}
		if empty {
			selected = []string{}
		}
		if setter, ok := any(r).(inventorySetter); ok {
			if err := setter.SetInventoryNames(selected); err != nil {
				t.Fatal(err)
			}
		}
		selected = append(selected, "unused")
		if len(r.List()) != len(selected)-1 {
			t.Errorf("inventory projection = %v, want %v", r.List(), selected[:len(selected)-1])
		}
		if len(r.RegisteredNames()) != 2 || len(r.ExecutionDefaults()) != 2 {
			t.Error("inventory removed named defaults")
		}
		if _, err := r.Create("named", ""); err != nil {
			t.Fatal(err)
		}
		if source, ok := any(r).(inventoryNamesSource); ok {
			names := source.InventoryNames()
			if len(names) > 0 {
				names[0] = "changed"
				if source.InventoryNames()[0] != "auto" {
					t.Fatal("inventory names alias storage")
				}
			}
		}
		if !empty {
			if err := r.AcquireSlot("auto"); err != nil {
				t.Fatal(err)
			}
		}
		if !r.AtCapacity() || len(r.Available()) != 0 {
			t.Error("free named capability changed inventory backpressure")
		}
		if name, _, err := r.FirstAvailable(); err == nil {
			t.Errorf("inventory exhausted but selected %q", name)
		}
		if !empty {
			if err := r.AcquireSlot("named"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			notify := r.CapacityNotify(ctx)
			r.ReleaseSlot("named")
			select {
			case <-notify:
				t.Error("named-only release announced inventory capacity")
			case <-ctx.Done():
			}
			cancel()
			ctx, cancel = context.WithTimeout(t.Context(), time.Second)
			notify = r.CapacityNotify(ctx)
			r.ReleaseSlot("auto")
			select {
			case <-notify:
			case <-ctx.Done():
				t.Error("inventory release did not announce capacity")
			}
			cancel()
		}
		if setter, ok := any(r).(inventorySetter); ok {
			if err := setter.SetInventoryNames([]string{"missing"}); err == nil {
				t.Fatal("unknown inventory member accepted")
			}
		}
	}
}
