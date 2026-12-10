package executor

import "testing"

// TestRevisionProgressPercent_GuardsDenominator pins the divide-by-zero /
// negative-budget guard on the revision progress calculation. The reported
// percentage is rev*100/(budget+1) with the denominator floored at 1, so a
// zero or negative RevisionBudget (which a misconfigured contract can supply)
// can never panic on a div-by-zero nor produce a nonsensical negative percent.
func TestRevisionProgressPercent_GuardsDenominator(t *testing.T) {
	cases := []struct {
		name   string
		rev    int
		budget int
		want   int
	}{
		// Normal budgets: denominator is budget+1.
		{"budget 3, first revision", 1, 3, 25},
		{"budget 3, last revision", 3, 3, 75},
		{"budget 9, mid", 5, 9, 50},

		// budget == 0: denominator would be 1, no guard needed but exercised.
		{"budget zero, rev 1", 1, 0, 100},
		{"budget zero, rev 0", 0, 0, 0},

		// Negative budgets: budget+1 <= 0 -> guarded to denominator 1.
		{"budget -1 (denom would be 0)", 1, -1, 100},
		{"budget -5 (denom would be negative)", 1, -5, 100},
		{"budget -5, rev 2", 2, -5, 200},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Must never panic (the div-by-zero case is rev,budget = _, -1).
			got := revisionProgressPercent(tc.rev, tc.budget)
			if got != tc.want {
				t.Fatalf("revisionProgressPercent(%d, %d) = %d; want %d",
					tc.rev, tc.budget, got, tc.want)
			}
		})
	}
}

func TestNormalizeProgressPercent(t *testing.T) {
	cases := []struct {
		name string
		in   int
		want int
	}{
		{"negative floors", -5, 0},
		{"sentinel floors", -1, 0},
		{"zero unchanged", 0, 0},
		{"mid unchanged", 50, 50},
		{"hundred unchanged", 100, 100},
		{"above hundred caps", 150, 100},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeProgressPercent(tc.in)
			if got != tc.want {
				t.Fatalf("NormalizeProgressPercent(%d) = %d; want %d", tc.in, got, tc.want)
			}
		})
	}
}
