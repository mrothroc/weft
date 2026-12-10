package adhoclease_test

import (
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestGrantReleased(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		state    string
		released bool
	}{
		{"terminal", true}, {"revoked", true}, {"declined", true},
		{"acquiring", false}, {"active", false}, {"settling", false}, {"revoking", false},
		{"", false}, {"unknown", false}, {"expired", false}, {"TERMINAL", false},
		{" terminal", false}, {"terminal','revoked", false},
	} {
		t.Run(tc.state, func(t *testing.T) {
			if got := adhoclease.GrantReleased(tc.state); got != tc.released {
				t.Errorf("GrantReleased(%q) = %v, want %v", tc.state, got, tc.released)
			}
			var got bool
			if err := f.db.QueryRow("SELECT ? IN "+adhoclease.GrantReleasedStatesSQL(), tc.state).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.released {
				t.Errorf("SQL released(%q) = %v, want %v", tc.state, got, tc.released)
			}
		})
	}
}
