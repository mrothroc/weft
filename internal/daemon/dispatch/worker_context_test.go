//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/process"
)

type refusingContext struct {
	loadPolicy bool
	calls      int
	start      string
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
	v.loadPolicy = s.LoadPolicy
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
	if !errors.Is(err, errContextRefused) || v.calls != 1 || !v.loadPolicy || v.start != "alpha" || creator.calls != 0 || len(c.effects) != 0 {
		t.Fatalf("refusal=%v validation=%+v creator=%+v effects=%v", err, v, creator, c.effects)
	}
}

func TestWorkerContextAdhocBeforeAdmission(t *testing.T) {
	root, _, _, _, deps := adhoctest.New(t, true)
	v := &refusingContext{}
	deps.GateContextValidator = v
	p, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), adhoctest.Input(), dispatch.ConfigSnapshot{})
	if p != nil {
		defer p.FinalizeSession(t.Context())
	}
	if !errors.Is(err, errContextRefused) || v.calls != 1 || !v.loadPolicy {
		t.Fatalf("refusal=%v validation=%+v", err, v)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
		t.Errorf("admission database created before refusal: %v", err)
	}
}

type configuredValidator struct {
	reason string
	calls  int
}

func (v *configuredValidator) ObserveGateContext(_ context.Context, d *coreprocess.ProcessDefinition, s coreprocess.GateContextScope) (func(context.Context) error, error) {
	for _, i := range s.Bindings {
		b := d.GateBindings[i]
		raw, _ := json.Marshal(b)
		if strings.Contains(string(raw), `"options"`) {
			v.calls++
			if v.reason != "" {
				return nil, &coreprocess.GateContextError{Gate: b.Gate, From: b.From, To: b.To, Reason: v.reason}
			}
		}
	}
	return nil, nil
}
func TestConfiguredBindingBeforeEffects(t *testing.T) {
	for path, reason := range map[string]string{"../outside": "escapes the gate script root", "disabled": "not executable"} {
		for _, placement := range []string{"adhoc", "pool"} {
			t.Run(placement+"/"+reason, func(t *testing.T) {
				root, engine, _, _, deps := adhoctest.New(t, true)
				raw := strings.Replace(adhoctest.Workflow, "auto: true", "auto: true, script_path: "+path, 1)
				if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
				v := &configuredValidator{reason: reason}
				deps.GateContextValidator = v
				c := &collaborators{}
				creator := &contextCreator{}
				in := adhoctest.Input()
				if placement == "pool" {
					deps.Registry = preflightRegistry(t, nil, "native")
					deps.LocalEnqueuer = c
					deps.TaskCreator = creator
					deps.WorkSessionBeginner = c
					in.Placement = "pool"
					in.Workflow = "adhoc-fixture"
					in.Target = "local"
					in.Executor = "native"
					in.ProjectID = "project"
				}
				p, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), in, dispatch.ConfigSnapshot{})
				if p != nil {
					defer p.FinalizeSession(t.Context())
				}
				if err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), `"prepare" -> "finish"`) || !strings.Contains(err.Error(), "gate_bindings[0]") || v.calls != 1 || len(engine.Roots()) != 0 || creator.calls != 0 || len(c.effects) != 0 {
					t.Fatalf("refusal=%v calls=%d effects=%v", err, v.calls, c.effects)
				}
				if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
					t.Fatalf("admission before refusal: %v", err)
				}
			})
		}
	}
}
