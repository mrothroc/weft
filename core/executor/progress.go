package executor

// NormalizeProgressPercent maps p into the 0-100 range required by the
// TaskSource progress contract: negative values (including a status-only
// "no measured percentage" sentinel) floor to 0 and values above 100 cap at
// 100. Progress producers normalize through it so a retry status update -- or a
// misconfigured revision ratio -- can never emit an out-of-range value that the
// progress handler would reject, which would both drop the update and log a
// spurious warning.
func NormalizeProgressPercent(p int) int {
	if p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}
