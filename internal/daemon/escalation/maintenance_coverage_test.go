package escalation

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestM0HistoryCoverageRemainsIncomplete(t *testing.T) {
	config := (&Store{}).m0Config(filepath.Join(t.TempDir(), "absent.db"))
	if config.Coverage == nil {
		t.Fatal("owner coverage declaration missing")
	}
	p := public.MaintenanceRequest{Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history"}}}
	err := config.Coverage.Preflight(public.MethodMaintenanceSessionBegin, p)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "METHOD_NOT_SUPPORTED" || !strings.Contains(refusal.Message, "uncovered_effect_class=E09") {
		t.Fatal("unproven owner prelude certified", err)
	}
}
