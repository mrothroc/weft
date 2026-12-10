package cli

import (
	"os"
	"testing"
)

func TestExecutionCredentialPersistenceScanChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_SCAN_CHILD") != "1" {
		return
	}
	assertExecutionSecretAbsent(t, os.Getenv("WEFT_TEST_SCAN_ROOT"), os.Getenv("WEFT_TEST_SCAN_OUTPUT"))
}
