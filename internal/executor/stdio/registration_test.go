package stdio

import (
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// TestStdioAdapterRegistration verifies that the stdio adapter factory can be
// registered with the executor registry and used to create executors via config.
func TestStdioAdapterRegistration(t *testing.T) {
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("stdio", NewFactory())

	configs := []executor.ExecutorConfig{
		{
			Name:          "custom-script",
			Adapter:       "stdio",
			BinaryPath:    "/bin/echo",
			CostTier:      "low",
			MaxConcurrent: 2,
		},
	}

	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	// Verify the executor is retrievable.
	exec, err := reg.Get("custom-script")
	if err != nil {
		t.Fatalf("Get(custom-script) returned error: %v", err)
	}
	if exec == nil {
		t.Fatal("Get(custom-script) returned nil executor")
	}

	// Verify it's a StdioExecutor.
	se, ok := exec.(*StdioExecutor)
	if !ok {
		t.Fatalf("expected *StdioExecutor, got %T", exec)
	}
	if se.binaryPath != "/bin/echo" {
		t.Errorf("binaryPath = %q, want %q", se.binaryPath, "/bin/echo")
	}

	// Verify it appears in List.
	infos := reg.List()
	if len(infos) != 1 {
		t.Fatalf("expected 1 executor in list, got %d", len(infos))
	}
	if infos[0].Adapter != "stdio" {
		t.Errorf("adapter = %q, want %q", infos[0].Adapter, "stdio")
	}

	// Verify capacity tracking works.
	avail := reg.Available()
	if len(avail) != 1 {
		t.Fatalf("expected 1 available executor, got %d", len(avail))
	}
	if avail[0].MaxConcurrent != 2 {
		t.Errorf("max_concurrent = %d, want 2", avail[0].MaxConcurrent)
	}
}
