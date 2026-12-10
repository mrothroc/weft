package e2eutil

// TwoStateGateWorkflow is shared by single-shot and unified-dispatch proofs.
// Its gate declarations resolve to the real bundled deterministic handlers.
const TwoStateGateWorkflow = `process: {name: single-shot-capstone}
initial: working
states:
 - {name: working, executor_action: implement}
 - {name: gate_check, executor_action: implement}
 - {name: in_progress}
 - {name: delivered, terminal: true, terminal_kind: success}
 - {name: blocked, terminal: true, terminal_kind: failure}
transitions:
 - {from: working, to: [gate_check]}
 - {from: gate_check, to: [delivered, blocked]}
 - {from: delivered, to: [in_progress]}
 - {from: in_progress, to: [delivered]}
gate_bindings:
 - {transition: {from: working, to: gate_check}, gate: acceptance_check, auto: true}
 - {transition: {from: gate_check, to: delivered}, gate: verification, auto: true}
gates: {acceptance_check: {}, verification: {}}
`

// TwoStateFixtureFiles supplies the buildable module used by the verification
// gate. Callers write these only into their private fixture repositories.
func TwoStateFixtureFiles() map[string]string {
	return map[string]string{
		"go.mod":         "module example.invalid/single-shot-fixture\n\ngo 1.24.0\n",
		"answer.go":      "package fixture\n\n// Answer is the fixture's compiled behaviour.\nfunc Answer() int { return 1 }\n",
		"answer_test.go": "package fixture\n\nimport \"testing\"\n\nfunc TestAnswer(t *testing.T) {\n\tif Answer() != 1 {\n\t\tt.Fatal(Answer())\n\t}\n}\n",
	}
}
