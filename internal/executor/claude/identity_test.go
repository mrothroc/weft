package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
)

func TestEngineIdentityFailureRendering(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "private-engine-location-marker", "engine")
	adapter := NewClaudeCodeExecutor(Config{BinaryPath: binary})
	for _, class := range []execproc.Class{execproc.StartError, execproc.Timeout, execproc.Cancelled, execproc.Class(-1), execproc.Success} {
		t.Run(fmt.Sprint(class), func(t *testing.T) {
			cause := &os.PathError{Op: "fork/exec", Path: binary, Err: os.ErrPermission}
			result := execproc.Result{Class: class, Err: cause}
			events := adapter.eventsFromResult("task", result, StreamFailure{})
			if len(events) != 1 {
				t.Fatalf("events = %v", events)
			}
			wire, err := json.Marshal(events[0])
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(wire), "private-engine-location-marker") {
				t.Fatalf("path leaked: %s", wire)
			}
			failure, ok := events[0].(executor.FailedEvent)
			if !ok || failure.Reason == "" {
				t.Fatalf("failure missing: %s", wire)
			}
			if class != execproc.Success && !strings.Contains(failure.Reason, "permission denied") {
				t.Fatalf("OS diagnostic lost: %s", wire)
			}
		})
	}
}
