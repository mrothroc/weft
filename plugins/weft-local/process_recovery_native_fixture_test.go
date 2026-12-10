package weftlocal_test

import (
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
)

func nativeProcessRecoveryTestHost(t *testing.T) public.ProcessHostIdentity {
	t.Helper()
	host, err := procidentity.ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return host
}
