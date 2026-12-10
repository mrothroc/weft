package cli

import (
	"os"
	"testing"
)

func TestRuntimeContainmentBeforeBootstrapChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_RUNTIME_BOOTSTRAP_CHILD") != "1" {
		return
	}
	os.Args = []string{os.Args[0], "worker", "start", "--help"}
	Execute()
}
