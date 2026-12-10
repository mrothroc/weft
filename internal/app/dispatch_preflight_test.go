package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type preflightEffects struct {
	mcp.WorkSessionBeginner
	created, sessions, invoked int
}

func (p *preflightEffects) CreateTask(context.Context, string, string, string, string) (string, error) {
	p.created++
	return "", errors.New("unexpected task creation")
}
func (p *preflightEffects) BeginWorkSession(context.Context, mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	p.sessions++
	return nil, errors.New("unexpected session begin")
}

func TestLocalPreflightBindingsBeforeEffects(t *testing.T) {
	for _, placement := range []string{"protocol", "guarded-protocol"} {
		for _, latched := range []bool{false, true} {
			t.Run(placement+map[bool]string{false: "/invalid", true: "/latched"}[latched], func(t *testing.T) {
				effects := &preflightEffects{}
				r := mustExecutorRegistry(t)
				var latch error
				if latched {
					latch = &plugin.DaemonBindingsChangedError{Surface: "dispatch", OldOwner: "before", NewOwner: "after"}
				}
				check := func(string) error { return latch }
				var queue mcp.TaskEnqueuer = mcp.NewProtocolEnqueuer(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
					effects.invoked++
					return nil, errors.New("unexpected protocol effect")
				}, r.RegisteredNames)
				if placement == "guarded-protocol" {
					queue = &guardedDaemonEnqueuer{enqueuer: queue, check: check}
				}
				svc := dispatch.NewService(dispatch.Deps{ProjectRoot: t.TempDir(), Registry: r, LocalEnqueuer: queue, TaskCreator: effects, WorkSessionBeginner: effects, ValidateBindings: check})
				_, err := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "missing"}, dispatch.ConfigSnapshot{})
				var unavailable *coreexec.EngineUnavailableError
				if latched {
					if !errors.Is(err, latch) {
						t.Fatalf("restart latch masked: %v", err)
					}
				} else if !errors.As(err, &unavailable) {
					t.Errorf("explicit engine refusal lost: %v", err)
				}
				if effects.created+effects.sessions+effects.invoked != 0 {
					t.Fatalf("preflight admitted effects: task=%d session=%d protocol=%d", effects.created, effects.sessions, effects.invoked)
				}
			})
		}
	}
}
