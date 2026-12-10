package maintenance_test

import (
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance/internal/profiletest"
)

func TestM0OwnerProfilesFixtureIsolation(t *testing.T) {
	profiletest.CheckIsolation(t)
}
