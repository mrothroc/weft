//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
)

type adhocOptionsQueue struct {
	dispatch.TaskEnqueuer
	calls int
}

func (*adhocOptionsQueue) DeclaresPoolOptions() bool { return true }
func (q *adhocOptionsQueue) ResolvePoolOptions(context.Context, json.RawMessage) (json.RawMessage, error) {
	q.calls++
	return nil, nil
}

func TestPoolOptionsBypassAdhoc(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	_, _, gates, a, deps := adhoctest.New(t, false)
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return optionsEngine{t}, nil }
	q := new(adhocOptionsQueue)
	deps.Enqueuer = q
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhoctest.Input())
	if err != nil || out.Result == nil || len(gates.Inputs()) != 1 || q.calls != 0 {
		t.Fatalf("resolver calls=%d err=%v", q.calls, err)
	}
}

type optionsEngine struct{ t *testing.T }

func (e optionsEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	if err := os.WriteFile(filepath.Join(ws.RootDir, "result.txt"), []byte("fixture stage"), 0600); err != nil {
		return gate.StageOutput{}, err
	}
	// This in-process engine commits without the CLI adapter's environment.
	for key, want := range map[string]string{"user.name": "Weft Engine", "user.email": "engine@weft.invalid"} {
		if got := adhoctest.Git(e.t, ws.RootDir, "config", "--local", "--get", key); got != want {
			e.t.Fatalf("private %s = %q, want %q", key, got, want)
		}
	}
	adhoctest.Git(e.t, ws.RootDir, "commit", "-qam", "fixture")
	return gate.StageOutput{Stage: "work", Data: "fixture stage"}, nil
}
