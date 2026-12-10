package settlementtest

import (
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// RunWithOutsideDecisionContext runs all existing receipt cases with real
// coherent context acquisition, plus native missing/stale/fresh Reserve controls.
// A selected suite never silently skips a missing writer or observation hook.
func RunWithOutsideDecisionContext(t *testing.T, factory Factory) {
	t.Helper()
	if factory == nil {
		t.Fatal("missing context settlement factory")
	}
	enabled := func(t *testing.T) Fixture { f := factory(t); f.OutsideDecisionContext = true; return f }
	Run(t, enabled)
	RunContextReservations(t, enabled)
}
func RunContextReservations(t *testing.T, factory Factory) {
	t.Helper()
	if factory == nil {
		t.Fatal("missing context settlement factory")
	}
	for _, name := range []string{"missing", "stale", "fresh"} {
		t.Run("context-reservation-"+name, func(t *testing.T) {
			f := factory(t)
			f.OutsideDecisionContext = true
			c := base(t, f)
			switch name {
			case "missing":
				delete(c.reserve.Begin.Metadata, daemonproto.OutsideDecisionContextRevision)
			case "stale":
				runAction(t, f.InvalidateContext)
			}
			if name == "fresh" {
				send[daemonproto.WorkSessionReserveResult](t, c, daemonproto.MethodWorkSessionReserve, c.reserve)
				return
			}
			_, err := f.Invoke(t.Context(), daemonproto.MethodWorkSessionReserve, raw(t, c.reserve))
			refused(t, err, daemonproto.ErrorKindLifecycleConflict)
			runAction(t, f.AssertNoReservation)
		})
	}
}
