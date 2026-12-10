//go:build unix

package publicationadhoc

import (
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) {
	if e2eutil.PublicationHostHelper() {
		return
	}
	e2eutil.RunTests(m)
}
