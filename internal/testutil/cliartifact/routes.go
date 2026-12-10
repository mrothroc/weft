package cliartifact

import (
	"fmt"
	"runtime"
	"strings"
)

// Phase 1 acquires this exact CLI child cohort. Later phases extend this list
// when their catalog routes activate; it is never inferred from package names.
var authDriverChildren = []string{
	"TestExecutionDiscoveryChild",
	"TestExecutionCredentialPersistenceScanChild",
	"TestExecutionCredentialObservedHost",
	"TestAuthExecRootLogBoundaryChild",
}

func phase1DriverChildren() []string {
	names := append([]string(nil), authDriverChildren...)
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		names = append(names, "TestAuthExecTerminalWrapper")
	}
	return names
}

func driverChildren() []string {
	names := append(phase1DriverChildren(), "TestAdhocEnrollProcess", "TestDisabledPluginCLIChild", "TestIssuerContextProviderProcess", "TestRuntimeContainmentBeforeBootstrapChild", "TestStorageReadCLIChild", "TestTasksDispatchRangeOutputFailureChild")
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		names = append(names, "TestSchedulerProcessHelper", "TestSingleShotSignalHelper")
	}
	return names
}

func validateChildList(output string, names []string) error {
	counts := map[string]int{}
	for _, line := range strings.Split(output, "\n") {
		counts[strings.TrimSpace(line)]++
	}
	for _, name := range names {
		if !strings.HasPrefix(name, "Test") || strings.ContainsAny(name, "^$|.*+?[]() ") || counts[name] != 1 {
			return unsupported("missing, ambiguous or unanchored child: " + name)
		}
	}
	return nil
}

func routePolicy(kind, target string) (bool, error) {
	const cli = "wefthq.dev/weft/internal/cli"
	const support = "wefthq.dev/weft/internal/testutil/cliartifact"
	if (kind == "cli-replacement") != (target == cli) {
		return false, unsupported("CLI route/target mismatch")
	}
	switch kind {
	case "cli-replacement":
		return true, nil
	case "support-self-exec":
		if target != support {
			return false, unsupported("support self-exec target mismatch")
		}
		return false, nil
	case "explicit-fixture-build", "external-tool", "command-shape-probe", "artifact-control":
		return false, nil
	default:
		return false, fmt.Errorf("unclassified route kind: %s", kind)
	}
}
