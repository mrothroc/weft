package profiletest

import (
	"os"
	"testing"
)

const FullHostDisabled = "full-host census disabled: set WEFT_NATIVE_CENSUS_FULLHOST=1"

func FullHostEnabled(value string) bool { return value == "1" }

func NativeModes(t *testing.T, body func(*testing.T, bool)) {
	t.Helper()
	t.Run("scoped", func(t *testing.T) { body(t, false) })
	t.Run("full-host", func(t *testing.T) {
		if !FullHostEnabled(os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST")) {
			t.Skip(FullHostDisabled)
		}
		body(t, true)
	})
}
