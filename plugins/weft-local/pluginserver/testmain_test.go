package pluginserver_test

import (
	"os"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestMain(m *testing.M) {
	os.Exit(runtimeenv.Run(func() int {
		return pluginserver.RunWithExecutionMutationAuditForTest(m.Run, os.Stderr)
	}))
}
