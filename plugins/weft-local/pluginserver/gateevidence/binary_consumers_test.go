//go:build unix

package gateevidence_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestBinaryConsumerManagedPlacements(t *testing.T) {
	runEvidenceEnvironment(t)
	for _, placement := range []string{"adhoc", "pool"} {
		for _, build := range []string{"true", "false"} {
			t.Run(placement+"/"+build, func(t *testing.T) {
				run, err := runEvidenceManagedWithSource(t, placement, "verification", "", true, func(root string) {
					runEvidenceWrite(t, root, "b/b_test.go", "package b\nimport \"testing\"\nfunc TestB(t *testing.T){}\n")
					runEvidenceWrite(t, root, ".weft/process.yaml", fmt.Sprintf(`process: {name: fixture}
initial: work
states: [{name: work}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: work, to: [done]}]
verification:
  test_timeout: 3m
  binary_consumers: {build: ["%s"], rules: [{paths: [result/], package: ./b, min_remaining: 1s}]}
`, build))
				})
				if len(run.evaluations) != 1 || !strings.Contains(run.evaluations[0].GateReason, "./b") {
					t.Fatalf("audit: %+v %v", run.evaluations, err)
				}
				if build == "true" {
					if err != nil || !run.complete.Success || len(run.complete.GateResults) != 1 || !strings.Contains(string(run.complete.GateResults[0].Evidence), "ran") {
						t.Fatal(err, run.result)
					}
				} else if run.complete.Success || run.result.Passed || len(run.result.Evidence) != 0 || !runEvidenceHasViolation(run.result, "consumer_build_failed", "") {
					t.Fatal(run.result)
				}
			})
		}
	}
}
