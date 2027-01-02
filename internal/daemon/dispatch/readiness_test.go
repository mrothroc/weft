package dispatch

import (
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

func TestReadinessEngineBounds(t *testing.T) {
	const workflow = `process: {name: readiness}
initial: a
states:
 - {name: a, executor_action: work, execution: {engine: other}}
 - {name: b, executor_action: work, execution: {engine: other}}
 - {name: c, executor_action: work, execution: {model: small}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: a, to: [b]}
 - {from: b, to: [c]}
 - {from: c, to: [done]}
`
	const hook = "outputs: [{name: report, path: .weft/artifacts/report.md}], artifact_hook: {version: 1, handler: opaque}"
	for _, tc := range []struct {
		name, entry, end string
		want             []string
	}{
		{"all stages", "a", "", []string{"a", "b", "c"}},
		{"mapped entry", "c", "", []string{"c"}},
		{"arrival only", "a", "c", []string{"a", "b"}},
		{"no work", "done", "", nil},
		{"invalid entry", "missing", "", nil},
	} {
		for _, withHook := range []bool{false, true} {
			name, raw := tc.name, workflow
			if withHook {
				name += "/hook"
				raw = strings.Replace(raw, "name: b,", "name: b, "+hook+",", 1)
			}
			t.Run(name, func(t *testing.T) {
				spec := &executor.WorkflowSpec{ProcessYAML: raw, StartState: tc.entry, TargetState: "done"}
				p := PreparedDispatch{workflow: spec}
				p.input.Executor = "base"
				if tc.end != "" {
					def, err := spec.EffectiveDefinition()
					if err != nil {
						t.Fatal(err)
					}
					p.rangePlan, err = worker.CompileWorkflowRange(def, worker.WorkflowRange{Entry: tc.entry, End: tc.end})
					if err != nil {
						t.Fatal(err)
					}
				}
				stages, err := p.readinessStages(executor.TaskContract{ExecutionSettingsVersion: executor.ExecutionSettingsVersion})
				var got []string
				for _, stage := range stages {
					got = append(got, stage.Name)
				}
				if (err != nil) != (tc.entry == "missing") || !slices.Equal(got, tc.want) {
					t.Fatalf("stages=%v err=%v, want %v", got, err, tc.want)
				}
			})
		}
	}
}
