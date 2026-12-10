//go:build darwin || linux

package adhoclease_test

import (
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestLifecycleDeadlineBudget(t *testing.T) {
	now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		has       bool
		remaining time.Duration
		want      time.Duration
		refuse    bool
	}{
		{name: "no deadline", want: 8 * time.Second},
		{name: "far deadline", has: true, remaining: 3 * executor.TerminalDrainBudget, want: 2 * executor.TerminalDrainBudget},
		{name: "inside budget", has: true, remaining: executor.TerminalDrainBudget / 2, refuse: true},
		{name: "exact budget", has: true, remaining: executor.TerminalDrainBudget, refuse: true},
		{name: "past deadline", has: true, remaining: -executor.TerminalDrainBudget, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound, err := fixtureDeadline(now, now.Add(tc.remaining), tc.has)
			if tc.refuse {
				if err == nil || !strings.Contains(err.Error(), "test deadline too close") || !bound.IsZero() {
					t.Fatalf("invalid deadline was not refused clearly: bound=%v err=%v", bound, err)
				}
				return
			}
			if err != nil || !bound.Equal(now.Add(tc.want)) || !bound.After(now) {
				t.Fatalf("bound=%v err=%v want positive %s", bound, err, tc.want)
			}
		})
	}
}
func TestSemanticAuthorityRequiresFixedClock(t *testing.T) {
	grant := adhoclease.Grant{TTL: executor.TerminalDrainBudget}
	if authority, err := newSemanticAuthority(grant, nil); err == nil || authority != nil {
		t.Fatalf("nil clock admitted: authority=%v err=%v", authority, err)
	}
	fixed := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	authority, err := newSemanticAuthority(grant, func() time.Time { return fixed })
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "fixture", Generation: "1"}
	ack, err := authority.RenewLease(t.Context(), ref)
	if err != nil || ack.Lease != ref || !ack.ServerTime.Equal(fixed) || !ack.ExpiresAt.Equal(fixed.Add(grant.TTL)) {
		t.Fatalf("fixed clock changed: %+v %v", ack, err)
	}
	// Malformed direct construction also refuses instead of panicking.
	if _, err := (&semanticAuthority{}).RenewLease(t.Context(), ref); err == nil {
		t.Fatal("malformed authority did not refuse missing clock")
	}
}
func TestRenewalTimingBudgetLabel(t *testing.T) {
	start := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	if got := (renewalTiming{start: start}).budgetLabel(); got != "no deadline" {
		t.Fatalf("deadline absence formatted as %q", got)
	}
	if got := (renewalTiming{start: start, deadline: start.Add(time.Second)}).budgetLabel(); got != "1s" {
		t.Fatalf("bounded duration formatted as %q", got)
	}
}
