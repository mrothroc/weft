package cli

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestWorkspaceRecoveryListCorrelatesFingerprintedHoldAtVerifiedOrigin(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, _ := f.workspace(t, "fingerprinted-hold", "")
	fingerprint := workspaceRecoveryFingerprint(&record)
	if fingerprint == "" {
		t.Fatal("fixture has no lease fingerprint")
	}
	hold := workspaceRecoveryHold{
		WorkspaceRecoveryHold: daemonproto.WorkspaceRecoveryHold{
			RunID: record.RunID, TaskID: record.TaskID, LeaseFingerprint: fingerprint,
			RuntimeLocator: f.layout.Workspaces(), Reason: "unsettled_invocation",
		},
		InventoryStatus: "unresolved", InventoryReason: "record_unavailable",
	}
	// These rows already passed runtime-origin verification. Test attribution
	// independently of native machine identity availability on the test host.
	for _, tc := range []struct {
		name, origin, fingerprint string
		matched                   bool
	}{
		{name: "verified_origin", origin: hold.RuntimeLocator, fingerprint: fingerprint, matched: true},
		{name: "different_origin", origin: t.TempDir(), fingerprint: fingerprint},
		{name: "different_acquisition", origin: hold.RuntimeLocator, fingerprint: strings.Repeat("0", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := []workspaceRecoveryHold{hold}
			holds[0].LeaseFingerprint = tc.fingerprint
			reason := recordWorkspaceRecoveryHold(holds, &record, tc.origin, "", false)
			if tc.matched {
				if reason != hold.Reason || holds[0].WorkspaceID != record.WorkspaceID ||
					holds[0].InventoryStatus != "complete" || holds[0].InventoryReason != "" {
					t.Fatalf("verified fingerprint did not annotate the record: reason=%q hold=%+v", reason, holds[0])
				}
			} else if reason != "" || holds[0].WorkspaceID != "" || holds[0].InventoryReason != hold.InventoryReason {
				t.Fatalf("unverified fingerprint annotated the record: reason=%q hold=%+v", reason, holds[0])
			}
		})
	}
}
