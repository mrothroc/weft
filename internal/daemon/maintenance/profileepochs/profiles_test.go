package profileepochs

import (
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/maintenance/internal/profiletest"
)

func TestMain(m *testing.M) {
	os.Exit(profiletest.OwnerFixtureMain(m.Run, admissionstore.New))
}

func TestM0OwnerProfilesMixedEpochs(t *testing.T) { profiletest.OwnerFlow(t, true) }
