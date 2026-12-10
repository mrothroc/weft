package app

import (
	"reflect"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

func TestForegroundDispatchServiceComposition(t *testing.T) {
	for name, a := range map[string]*App{"nil": nil, "empty": {}, "configured": {daemonTool: mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{})}} {
		t.Run(name, func(t *testing.T) {
			method := reflect.ValueOf(a).MethodByName("ForegroundDispatchService")
			if !method.IsValid() {
				t.Fatal("App does not expose typed foreground dispatch composition")
			}
			var wrap func(executor.EventSink) executor.EventSink
			values := method.Call([]reflect.Value{reflect.ValueOf(wrap)})
			if len(values) != 1 {
				t.Fatalf("accessor returns %d values", len(values))
			}
			svc, ok := values[0].Interface().(*dispatch.Service)
			if !ok {
				t.Fatalf("accessor lost typed service: %T", values[0].Interface())
			}
			if (svc != nil) != (name == "configured") {
				t.Fatalf("unexpected service availability: %v", svc)
			}
		})
	}
}
