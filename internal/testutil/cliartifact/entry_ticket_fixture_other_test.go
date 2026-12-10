//go:build !unix

package cliartifact

import (
	"strings"
	"testing"
)

func testR15EntryTicket(t *testing.T) {
	if !strings.Contains(string(entryTicketSource("owned", "nonce")), "n<4") {
		t.Fatal("fixture entry bound missing")
	}
}

func testR15Acquisition(t *testing.T) { t.Helper() }
func testR15Child(t *testing.T, _ string) {
	t.Fatal("Unix process-group probe is not selected on this platform")
}
