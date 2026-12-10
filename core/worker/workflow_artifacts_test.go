package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

type artifactHookFixture struct {
	fail      bool
	mismatch  bool
	published int
}

func (*artifactHookFixture) Contract(context.Context) error { return nil }
func (h *artifactHookFixture) Invoke(_ context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if h.fail {
		return executor.ArtifactAck{}, errors.New("definitive hook failure")
	}
	a := executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest, StoredRef: "opaque-ref", Revision: "rev-1", LifecycleAcknowledged: true, LifecycleSatisfied: true, Receipt: "receipt-1", Review: "pending"}
	if r.Phase == "publish" {
		h.published++
		if h.mismatch {
			a.Binding.Actor = "coordinator"
		}
	}
	return a, nil
}
func TestArtifactAttemptBoundary(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("collector support is limited to Linux and Darwin")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, tc := range []struct {
		name, reason string
		hook         *artifactHookFixture
	}{{"missing", "ARTIFACT_HOOK_UNAVAILABLE", nil}, {"failed", "ARTIFACT_HOOK_FAILED", &artifactHookFixture{fail: true}}, {"wrong-author", "ARTIFACT_ACK_MISMATCH", &artifactHookFixture{mismatch: true}}, {"success", "", &artifactHookFixture{}}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			state := process.State{ExecutorAction: "compose", Outputs: []process.OutputArtifact{{Name: "opaque", Path: ".weft/artifacts/output.md"}}, ArtifactHook: &process.ArtifactHook{Version: 1, Handler: "opaque"}}
			binding := executor.ArtifactBinding{RunID: "run", Attempt: 1, Generation: "generation", TaskRef: "task", Actor: "executor", WorkflowDigest: "sha", Stage: "alpha", Visit: 1}
			var hooks executor.ArtifactHooks
			if tc.hook != nil {
				hooks = tc.hook
			}
			a, err := prepareArtifactAttempt(context.Background(), hooks, root, state, binding)
			if err == nil {
				defer a.files.Close()
				if err = os.WriteFile(filepath.Join(root, state.Outputs[0].Path), []byte("engine output"), 0600); err != nil {
					t.Fatal(err)
				}
				_, err = a.publish(context.Background())
			}
			var failure *executor.ArtifactError
			if tc.reason != "" {
				if !errors.As(err, &failure) || failure.Reason != tc.reason {
					t.Fatalf("want %s got %v", tc.reason, err)
				}
			} else if err != nil || tc.hook.published != 1 {
				t.Fatalf("publish failed: %v", err)
			}
		})
	}
}
