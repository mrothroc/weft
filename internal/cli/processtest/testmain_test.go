package processtest

import (
	"fmt"
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/fleetssh/fleetsshtest"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	os.Exit(runtimeenv.Run(func() int {
		// The fleet fixture's forced command re-executes this binary as a peer.
		if dir := os.Getenv(fleetsshtest.PeerDirEnv); dir != "" {
			return runFleetPeerFixture(dir)
		}
		root, err := cliartifact.RepositoryRoot("internal/cli/processtest")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return cliartifact.Run(root, m.Run)
	}))
}
