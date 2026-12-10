// Package timefmt provides the canonical fixed-width UTC timestamp layout for
// values that land in a SQLite TEXT column and are compared lexically by
// ORDER BY or range operations.
//
// time.RFC3339Nano must not be used for such writes: it trims trailing
// fractional zeros and omits the decimal point for whole seconds, producing
// variable-width strings. Within the same second, a whole-second or
// shorter-fraction timestamp then sorts after a longer fraction because 'Z'
// (0x5A) outranks both digits and '.' (0x2E). A fixed nine-digit fractional
// width makes byte order match chronological order.
//
// This is the single source of the on-disk layout: the host quest and
// escalation stores, and the weft-local sqlite store and migration runner, all
// format through this package rather than redefining the layout string.
package timefmt

import "time"

// RFC3339FixedNano is the fixed-width RFC 3339 layout used for lexically
// ordered timestamp values.
const RFC3339FixedNano = "2006-01-02T15:04:05.000000000Z07:00"

// Format enforces UTC and nine fractional digits. Use this, never
// time.RFC3339Nano, for any value written to a lexically ordered timestamp
// column or used as a comparison argument against one.
func Format(t time.Time) string {
	return t.UTC().Format(RFC3339FixedNano)
}

// FormatNullable formats values for nullable timestamp columns; nil maps to
// SQL NULL.
func FormatNullable(t *time.Time) any {
	if t == nil {
		return nil
	}
	return Format(*t)
}

// Parse deliberately uses time.RFC3339Nano so it accepts both the fixed-width
// form and legacy variable-precision values, keeping pre-migration rows and
// import envelopes readable.
func Parse(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s)
}
