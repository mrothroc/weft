package cli

import (
	"fmt"
	"os"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	if stopFixtureInvocation(os.Args[1:]) {
		return
	}
	configureCaptureV2CollectorFixture()
	if lifetimeCollectorTestBoot() {
		return
	}
	if rotatingCollectorTestBoot() {
		return
	}
	if handled, err := workerCollectorInvocation(resolveCommand(rootCmd, os.Args[1:]), os.Args[1:]); handled {
		captureV2CollectorCompleted()
		if err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(runtimeenv.Run(func() int {
		root, err := cliartifact.RepositoryRoot("internal/cli")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return cliartifact.Run(root, m.Run)
	}))
}
