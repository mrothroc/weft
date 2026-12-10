package cliartifact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testBGuardianContract(t *testing.T) {
	t.Run("r25_events", testBR25Events)
	for _, tc := range bR25ContractCases {
		t.Run(tc.name, tc.run)
	}
	t.Run("probe_environment", testBProbeEnvironment)
	t.Run("structural_activation", testBStructuralActivation)
	raw := string(bGuardianSource("owned-pool", "/owned/go"))
	for _, part := range []string{"n<3;n++", "exec.Command(target,\"env\",\"-json\",\"GOROOT\")", "cmd.Run()", "return", "phase2_B_poison_delegation_refused"} {
		if !strings.Contains(raw, part) {
			t.Fatal("guardian lost serial bounded edge: " + part)
		}
	}
	guard := string(entryTicketSource("owned-pool", "fixed-nonce"))
	for _, part := range []string{"n<4", "os.O_CREATE|os.O_EXCL", "refuse(\"exhausted\")"} {
		if !strings.Contains(guard, part) {
			t.Fatal("independent entry guard changed: " + part)
		}
	}

	for _, id := range []string{"B001", "B005", "B008", "B010", "B013", "B031"} {
		if !strings.Contains(bFutureOwnerCases, "\""+id+"\"") {
			t.Fatal("lost inactive future case: " + id)
		}
	}
}
func testBRefusalContracts(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Invalid schema refuses before any selected compiler or subprocess exists.
	deltaControlWrite(t, filepath.Join(dir, goBindingFile), []byte(`{"Schema":0}`))
	_, err := readGoOwnerBinding(filepath.Join(dir, "go"), "owner")
	const want = "unsupported_test_build_configuration: Go binding identity mismatch"
	if err == nil || err.Error() != want {
		t.Fatalf("binding refusal changed: want=%q got=%v", want, err)
	}
}
