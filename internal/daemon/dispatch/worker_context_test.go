//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/process"
)

type refusingContext struct {
	calls int
	start string
}
type contextCreator struct{ calls int }

func (c *contextCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	c.calls++
	return "fixture", nil
}

var errContextRefused = errors.New("worker context refused")

func (v *refusingContext) ObserveGateContext(_ context.Context, _ *coreprocess.ProcessDefinition, s coreprocess.GateContextScope) (func(context.Context) error, error) {
	v.calls++
	v.start = s.Start
	return nil, errContextRefused
}

const dispatchContextFixture = `process: {name: opaque}
initial: alpha
states:
 - {name: alpha, executor_action: compose}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
gates: {inspect: {}}
gate_bindings:
 - {transition: {from: alpha, to: omega}, gate: inspect}
`

func TestWorkerContextPromptPoolBeforeCreation(t *testing.T) {
	root := t.TempDir()
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"opaque": []byte(dispatchContextFixture)}))
	if err != nil {
		t.Fatal(err)
	}
	c := &collaborators{}
	creator := &contextCreator{}
	v := &refusingContext{}
	s := dispatch.NewService(dispatch.Deps{ProjectRoot: root, ProcessResolver: resolver, Registry: preflightRegistry(t, nil, "native"), LocalEnqueuer: c, TaskCreator: creator, WorkSessionBeginner: c, GateContextValidator: v})
	prepared, err := s.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: "native", Workflow: "opaque"}, dispatch.ConfigSnapshot{})
	if prepared != nil {
		defer prepared.FinalizeSession(t.Context())
	}
	if !errors.Is(err, errContextRefused) || v.calls != 1 || v.start != "alpha" || creator.calls != 0 || len(c.effects) != 0 {
		t.Fatalf("refusal=%v validation=%+v creator=%+v effects=%v", err, v, creator, c.effects)
	}
}

func TestWorkerContextAdhocBeforeAdmission(t *testing.T) {
	root, _, _, _, deps := adhocFixture(t, true)
	v := &refusingContext{}
	deps.GateContextValidator = v
	p, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), adhocInput(), dispatch.ConfigSnapshot{})
	if p != nil {
		defer p.FinalizeSession(t.Context())
	}
	if !errors.Is(err, errContextRefused) || v.calls != 1 {
		t.Fatalf("refusal=%v validation=%d", err, v.calls)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
		t.Errorf("admission database created before refusal: %v", err)
	}
}
