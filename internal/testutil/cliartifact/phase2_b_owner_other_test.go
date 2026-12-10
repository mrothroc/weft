//go:build !unix

package cliartifact

import (
	"os"
	"testing"
)

func testPhase2BOwner(t *testing.T) {
	t.Run("telemetry_ambient", testBAmbientTelemetry)
	t.Run("guardian_contract", testBGuardianContract)
	t.Run("refusal_contract", testBRefusalContracts)
	if os.Getenv("GO_WEFT_P2_OWNER_PROCESS") == "1" {
		t.Fatal("process controls require Unix")
	}
}
