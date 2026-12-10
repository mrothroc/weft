package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/maintenancetest"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type maintenanceProbeTool struct{ called bool }

func (*maintenanceProbeTool) Definition() gomcp.Tool { return gomcp.NewTool("probe") }
func (t *maintenanceProbeTool) Handle(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	t.called = true
	return gomcp.NewToolResultText("ok"), nil
}

type maintenanceHeldTool struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (*maintenanceHeldTool) Definition() gomcp.Tool { return gomcp.NewTool("held") }
func (t *maintenanceHeldTool) Handle(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t.calls.Add(1) == 1 {
		close(t.entered)
		<-t.release
	}
	return gomcp.NewToolResultText("ok"), nil
}

func TestM0MCPExistingScopeRefusesFreshIntentBeforeRouting(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	ctx, finish, err := maintenance.StartHost(t.Context(), root, "held-session")
	if err != nil {
		t.Fatal(err)
	}
	tool := &maintenanceHeldTool{entered: make(chan struct{}), release: make(chan struct{})}
	handler := composeToolHandlerDecorators(tool, nil, nil, nil, capability.New())
	result := make(chan error, 1)
	go func() { _, e := handler(ctx, gomcp.CallToolRequest{}); result <- e }()
	t.Cleanup(func() {
		close(tool.release)
		if e := <-result; e != nil {
			t.Error(e)
		}
		if e := finish(); e != nil {
			t.Error(e)
		}
	})
	select {
	case <-tool.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first call did not reach routing")
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(layout.Root, "maintenance", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index struct {
		Cohorts map[string]struct {
			InFlight uint64
			Finished bool
		}
	}
	if err = json.Unmarshal(body, &index); err != nil {
		t.Fatal(err)
	}
	if len(index.Cohorts) != 1 {
		t.Fatalf("held scope cohorts=%d", len(index.Cohorts))
	}
	for _, record := range index.Cohorts {
		if record.InFlight != 0 || record.Finished {
			t.Error("held call did not retain unfinished legacy-zero evidence")
		}
	}
	lock := maintenancetest.PublishIntent(t, root)
	_, err = handler(ctx, gomcp.CallToolRequest{})
	var refusal *maintenance.Refusal
	if !errors.As(err, &refusal) || tool.calls.Load() != 1 {
		t.Fatalf("fresh intent admitted routing: calls=%d error=%v", tool.calls.Load(), err)
	}
	if err = lock.CheckQuiescent(t.Context(), maintenance.Census{Complete: true}); !errors.As(err, &refusal) {
		t.Fatalf("held call was presumed drained: %v", err)
	}
}
func TestM0MCPRefusesBeforeRouting(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	maintenancetest.PublishIntent(t, root)
	tool := &maintenanceProbeTool{}
	handler := composeToolHandlerDecorators(tool, nil, nil, nil, capability.New())
	_, err := handler(t.Context(), gomcp.CallToolRequest{})
	var refusal *maintenance.Refusal
	if !errors.As(err, &refusal) || refusal.Session != "plan" || tool.called {
		t.Fatalf("routing preceded refusal: called=%v err=%v", tool.called, err)
	}
	sourceCalled := false
	err = runMCPServer(t.Context(), "", func() []Tool { sourceCalled = true; return nil }, capability.New(), nil)
	if !errors.As(err, &refusal) || refusal.Session != "plan" || sourceCalled {
		t.Fatalf("server startup preceded refusal: called=%v err=%v", sourceCalled, err)
	}
}
