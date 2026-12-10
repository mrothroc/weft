package sqlite

// leaseGenerationAdvance shares the increment and its exclusive headroom bound.
func leaseGenerationAdvance(column string, limit int64) (set, guard string, args []any) {
	return column + " = " + column + " + 1",
		"typeof(" + column + ") = 'integer' AND " + column + " >= 0 AND " + column + " < ?",
		[]any{limit}
}
