package taskcoord

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

func TestArtifactInvokeNegotiatesContractOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	calls, declarations := 0, 0
	adapter := &Adapter{}
	adapter.Binding.ActorID = "actor"
	adapter.Grant.TaskRef = "task"
	adapter.Grant.Run = executor.RunBinding{RunID: "run", Attempt: 1, Lease: executor.LeaseRef{Generation: "generation"}}
	adapter.Call = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodArtifactHookContract {
			t.Fatalf("unexpected effect method: %s", method)
		}
		calls++
		return json.RawMessage(`{"version":1,"supported":true,"handlers":["available"]}`), nil
	}
	hook := ArtifactHooks{Adapter: adapter, Declared: func(context.Context) error { declarations++; return nil }}
	request := executor.ArtifactRequest{Hook: process.ArtifactHook{Version: 1, Handler: "absent"}, Binding: executor.ArtifactBinding{Actor: "actor", TaskRef: "task", RunID: "run", Attempt: 1, Generation: "generation"}}
	// Handler refusal exercises the negotiated handler list before any journaled
	// effect; repeated invocations must each negotiate once, without caching.
	for visit := 1; visit <= 2; visit++ {
		_, err := hook.Invoke(t.Context(), request)
		var failure *executor.ArtifactError
		if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_HOOK_UNAVAILABLE" {
			t.Fatalf("missing handler was not refused: %v", err)
		}
		if calls != visit || declarations != visit {
			t.Fatalf("invocations=%d contract calls=%d declaration checks=%d; want one of each per invocation", visit, calls, declarations)
		}
	}
	// The standalone preflight still negotiates and validates the same contract.
	if err := hook.Contract(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || declarations != 3 {
		t.Fatalf("preflight calls=%d declaration checks=%d", calls, declarations)
	}
}

func TestArtifactInvokeRequiresDeclaration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	calls := 0
	hook := ArtifactHooks{Adapter: &Adapter{Call: func(context.Context, string, json.RawMessage) (json.RawMessage, error) { calls++; return nil, nil }}}
	_, err := hook.Invoke(t.Context(), executor.ArtifactRequest{})
	var failure *executor.ArtifactError
	if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_HOOK_UNAVAILABLE" || calls != 0 {
		t.Fatalf("undeclared hook: calls=%d error=%v", calls, err)
	}
}

func extensionsWire(t *testing.T, extensions []string) string {
	t.Helper()
	raw, err := json.Marshal(extensions)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestArtifactReviewerBindingRestricted(t *testing.T) {
	// A stage actor other than the author needs an owner serving the stage-actor
	// extensions and the handler; the provider then proves the actor against
	// the live RunState visit (service.RunArtifact) before any effect.
	for _, tc := range []struct {
		name, extensions, reason string
	}{
		{"old-owner", `[]`, "ARTIFACT_HOOK_VERSION_UNSUPPORTED"},
		{"missing-handler", extensionsWire(t, daemonproto.ArtifactDistinctActorExtensions()), "ARTIFACT_HOOK_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			adapter := &Adapter{}
			adapter.Binding.ActorID = "author"
			adapter.Grant.TaskRef = "task"
			adapter.Grant.Run = executor.RunBinding{RunID: "run", Attempt: 1, Lease: executor.LeaseRef{Generation: "generation"}}
			calls := 0
			adapter.Call = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				calls++
				if method != daemonproto.MethodArtifactHookContract {
					t.Fatal("unauthorized effect", method)
				}
				return json.RawMessage(`{"version":1,"supported":true,"handlers":["different"],"extensions":` + tc.extensions + `}`), nil
			}
			hooks := ArtifactHooks{Adapter: adapter, Declared: func(context.Context) error { return nil }}
			r := executor.ArtifactRequest{Hook: process.ArtifactHook{Handler: "inspect"}, Binding: executor.ArtifactBinding{Actor: "spawned", TaskRef: "task", RunID: "run", Attempt: 1, Generation: "generation"}}
			_, err := hooks.Invoke(t.Context(), r)
			var failure *executor.ArtifactError
			if !errors.As(err, &failure) || failure.Reason != tc.reason || calls != 1 {
				t.Fatalf("stage actor restriction: calls=%d err=%v", calls, err)
			}
		})
	}
}
