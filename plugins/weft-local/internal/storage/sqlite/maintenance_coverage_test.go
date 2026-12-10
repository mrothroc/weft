package sqlite

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestM0ProviderCoverageRemainsIncomplete(t *testing.T) {
	config := (&SQLiteStore{dbPath: filepath.Join(t.TempDir(), "absent.db")}).m0Config()
	if config.Coverage == nil {
		t.Fatal("owner coverage declaration missing")
	}
	p := public.MaintenanceRequest{Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "provider"}}}
	err := config.Coverage.Preflight(public.MethodMaintenanceSessionBegin, p)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "METHOD_NOT_SUPPORTED" || !strings.Contains(refusal.Message, "uncovered_effect_class=E14") {
		t.Fatal("unproven owner prelude certified", err)
	}
}
