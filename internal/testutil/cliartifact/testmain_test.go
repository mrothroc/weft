package cliartifact

import (
	"fmt"
	"os"
	"testing"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	os.Exit(runtimeenv.Run(func() int {
		root, err := RepositoryRoot("internal/testutil/cliartifact")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return Run(root, m.Run)
	}))
}
