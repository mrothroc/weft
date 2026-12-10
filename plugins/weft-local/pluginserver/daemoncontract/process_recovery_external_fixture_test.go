package daemoncontract_test

import (
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
)

func processRecoveryFixtureHost(t testing.TB) public.ProcessHostIdentity {
	t.Helper()
	host, err := procidentity.ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatalf("native process identity unavailable (machine/platform UUID, boot, process-view sources): %v", err)
	}
	return host
}
