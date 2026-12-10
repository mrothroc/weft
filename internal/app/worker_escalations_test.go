package app

import (
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

func TestWorkerEscalationsSharedReader(t *testing.T) {
	tools := newExecutionTools(nil, mcp.DaemonToolDeps{ProjectRoot: t.TempDir()})
	shared := reflect.ValueOf(tools).FieldByName("pendingEscalations")
	if !shared.IsValid() || shared.IsNil() {
		t.Fatal("app did not compose a shared pending reader")
	}
	for _, tool := range []any{tools.daemon, tools.worker} {
		field := reflect.ValueOf(tool).Elem().FieldByName("pendingEscalations")
		if !field.IsValid() || field.Pointer() != shared.Pointer() {
			t.Errorf("%T did not use the app's shared pending reader", tool)
		}
	}
}
