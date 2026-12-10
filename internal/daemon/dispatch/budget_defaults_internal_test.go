package dispatch

import (
	"testing"
	"time"
)

// The budgets tests may shrink must keep their exact production defaults.
func TestInjectibleBudgetProductionDefaults(t *testing.T) {
	if dispatchCleanupGraceDefault != 5*time.Second {
		t.Fatalf("dispatchCleanupGraceDefault = %s, want 5s", dispatchCleanupGraceDefault)
	}
}
