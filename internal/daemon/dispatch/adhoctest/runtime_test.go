//go:build unix

package adhoctest

import (
	"os"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }
