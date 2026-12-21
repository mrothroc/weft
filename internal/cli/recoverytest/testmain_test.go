package recoverytest

import (
	"fmt"
	"os"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	os.Exit(runtimeenv.Run(func() int {
		root, err := cliartifact.RepositoryRoot("internal/cli/recoverytest")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return cliartifact.Run(root, m.Run)
	}))
}
