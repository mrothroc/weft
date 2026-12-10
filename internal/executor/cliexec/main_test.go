package cliexec

import (
	"os"
	"testing"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(func() int { return runGitFixtureTests(m) })) }
