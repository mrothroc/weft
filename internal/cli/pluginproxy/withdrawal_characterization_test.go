package pluginproxy

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// These characterization tests document why omission and registry deletion
// cannot substitute for an explicit refusal. Keep these primitive contracts
// separate from tests of the tombstone policy layered on top of them.
func TestRegister_EmptySelectionRetainsCallableRoute(t *testing.T) {
	for _, action := range []bool{false, true} {
		t.Run(characterizationVariant(action), func(t *testing.T) {
			root, tool, args, calls := seedCallableCharacterizationTool(t, action)
			if err := Register(root, nil); err != nil {
				t.Fatalf("Register empty selection: %v", err)
			}
			if got := lookupTool(tool.Name); got.Transport != tool.Transport {
				t.Fatal("empty selection removed or changed the seeded route")
			}
			assertCharacterizationCall(t, root, args, calls, 2)
		})
	}
}

func TestRegister_NonEmptySelectionOmittingToolRetainsCallableRoute(t *testing.T) {
	for _, action := range []bool{false, true} {
		t.Run(characterizationVariant(action), func(t *testing.T) {
			root, tool, args, calls := seedCallableCharacterizationTool(t, action)
			otherCalls := 0
			other := testTool(bareSchema(), characterizationTransport(&otherCalls))
			other.Name = tool.Name + "-unrelated"
			// Nonempty input must reach the registration loop, not its early return.
			if err := Register(root, []app.ActiveBundleTool{other}); err != nil {
				t.Fatalf("Register unrelated tool: %v", err)
			}
			assertCharacterizationCall(t, root, []string{other.Name}, &otherCalls, 1)
			if got := lookupTool(tool.Name); got.Transport != tool.Transport {
				t.Fatal("nonempty selection removed or changed the omitted route")
			}
			assertCharacterizationCall(t, root, args, calls, 2)
			if otherCalls != 1 {
				t.Fatalf("seeded invocation reached unrelated transport: calls = %d", otherCalls)
			}
		})
	}
}

func TestUnregister_AlreadyResolvedCommandDispatchesCapturedTransport(t *testing.T) {
	for _, action := range []bool{false, true} {
		t.Run(characterizationVariant(action), func(t *testing.T) {
			root, tool, args, calls := seedCallableCharacterizationTool(t, action)
			resolved, remaining, err := root.Find(args)
			if err != nil || resolved == root || resolved.RunE == nil || len(remaining) != 0 {
				t.Fatalf("resolve seeded command: command=%v remaining=%v err=%v", resolved, remaining, err)
			}
			defaultRegistry.mu.Lock()
			defaultRegistry.unregisterToolLocked(tool.Name)
			defaultRegistry.mu.Unlock()
			if got := lookupTool(tool.Name); got.Name != "" {
				t.Fatalf("bare route remains after unregister: %q", got.Name)
			}
			if got := lookupActionTool(tool.Name, "status"); got.Name != "" {
				t.Fatalf("action route remains after unregister: %q", got.Name)
			}
			// Model Cobra holding a command across a pre-run registry change.
			// Do not Execute on root or Find again: invoke this exact pointer.
			if err := resolved.RunE(resolved, remaining); err != nil {
				t.Fatalf("already-resolved command after unregister: %v", err)
			}
			if *calls != 2 {
				t.Fatalf("captured transport calls after unregister = %d, want 2", *calls)
			}
		})
	}
}

func characterizationVariant(action bool) string {
	if action {
		return "action"
	}
	return "bare"
}

func characterizationTransport(calls *int) *fakeTransport {
	return &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
		*calls++
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(`{"ok":true}`)}, nil
	}}
}

func seedCallableCharacterizationTool(t *testing.T, action bool) (*cobra.Command, app.ActiveBundleTool, []string, *int) {
	t.Helper()
	root := &cobra.Command{Use: "weft"}
	t.Cleanup(func() { Reset(root) })
	calls := new(int)
	schema := bareSchema()
	if action {
		schema = actionSchema()
	}
	tool := testTool(schema, characterizationTransport(calls))
	tool.Name = "withdrawal-characterization-" + characterizationVariant(action)
	args := []string{tool.Name}
	if action {
		args = append(args, "status")
	}
	if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatalf("seed Register: %v", err)
	}
	// Positive control FIRST: actual dispatch, not merely command presence.
	t.Run("SeededCommandReachesTransport", func(t *testing.T) {
		assertCharacterizationCall(t, root, args, calls, 1)
	})
	if t.Failed() {
		t.FailNow()
	}
	return root, tool, args, calls
}

func assertCharacterizationCall(t *testing.T, root *cobra.Command, args []string, calls *int, want int) {
	t.Helper()
	_, stderr, err := executeCommand(t, root, args...)
	if err != nil {
		t.Fatalf("execute %v: %v; stderr=%s", args, err, stderr)
	}
	if *calls != want {
		t.Fatalf("transport recorded %d invocations, want %d", *calls, want)
	}
}
