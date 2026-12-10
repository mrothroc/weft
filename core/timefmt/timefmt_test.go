package timefmt_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

func TestFixedWidthOrderingMatchesChronological(t *testing.T) {
	tests := []struct {
		name    string
		earlier string
		later   string
	}{
		{
			name:    "shorter fractional prefix",
			earlier: "2026-07-26T22:30:00.1Z",
			later:   "2026-07-26T22:30:00.12Z",
		},
		{
			name:    "millisecond prefix",
			earlier: "2026-07-26T22:30:00.001Z",
			later:   "2026-07-26T22:30:00.0015Z",
		},
		{
			name:    "whole second before sub-second",
			earlier: "2026-07-26T22:30:05Z",
			later:   "2026-07-26T22:30:05.5Z",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			earlier := mustParseRFC3339(t, tt.earlier)
			later := mustParseRFC3339(t, tt.later)
			chronologicalOrder := earlier.Before(later)

			gotFixedOrder := timefmt.Format(earlier) < timefmt.Format(later)
			if gotFixedOrder != chronologicalOrder {
				t.Fatalf(
					"fixed-width lexical order = %t, chronological order = %t: earlier=%q later=%q",
					gotFixedOrder,
					chronologicalOrder,
					timefmt.Format(earlier),
					timefmt.Format(later),
				)
			}

			legacyEarlier := earlier.Format(time.RFC3339Nano)
			legacyLater := later.Format(time.RFC3339Nano)
			gotLegacyOrder := legacyEarlier < legacyLater

			// This assertion explicitly records the RFC3339Nano defect: its
			// variable-width output reverses these same-second pairs lexically.
			if gotLegacyOrder == chronologicalOrder {
				t.Fatalf(
					"expected time.RFC3339Nano lexical order to differ from chronological order: earlier=%q later=%q",
					legacyEarlier,
					legacyLater,
				)
			}
		})
	}
}

func TestFormatIsLosslessInstant(t *testing.T) {
	tests := []string{
		"2026-07-26T22:30:00.1Z",
		"2026-07-26T22:30:00.12Z",
		"2026-07-26T22:30:00.001Z",
		"2026-07-26T22:30:00.0015Z",
		"2026-07-26T22:30:05Z",
		"2026-07-26T22:30:05.5Z",
		"2026-07-26T22:30:06.123456789Z",
		"2026-07-26T22:30:07Z",
	}

	for _, literal := range tests {
		t.Run(literal, func(t *testing.T) {
			original := mustParseRFC3339(t, literal)
			roundTripped, err := timefmt.Parse(timefmt.Format(original))
			if err != nil {
				t.Fatalf("Parse(Format(%q)): %v", literal, err)
			}
			if !roundTripped.Equal(original) {
				t.Fatalf(
					"Parse(Format(%q)) = %s, want the same instant %s",
					literal,
					roundTripped,
					original,
				)
			}
		})
	}
}

func TestFormatEnforcesUTC(t *testing.T) {
	zone := time.FixedZone("UTC+7", 7*60*60)
	local := time.Date(2026, 7, 27, 5, 30, 0, 120_000_000, zone)

	got := timefmt.Format(local)
	if !strings.HasSuffix(got, "Z") {
		t.Fatalf("Format(%s) = %q, want UTC suffix Z", local, got)
	}
	if want := timefmt.Format(local.UTC()); got != want {
		t.Fatalf("Format(%s) = %q, want UTC instant format %q", local, got, want)
	}
}

func TestFormatNullable(t *testing.T) {
	if got := timefmt.FormatNullable(nil); got != nil {
		t.Fatalf("FormatNullable(nil) = %#v, want nil", got)
	}

	value := mustParseRFC3339(t, "2026-07-26T22:30:00.12Z")
	if got, want := timefmt.FormatNullable(&value), timefmt.Format(value); got != want {
		t.Fatalf("FormatNullable(&value) = %#v, want %q", got, want)
	}
}

func TestFormatAlwaysNineFractionalDigits(t *testing.T) {
	nineFractionalDigits := regexp.MustCompile(`\.[0-9]{9}Z$`)
	tests := []string{
		"2026-07-26T22:30:00Z",
		"2026-07-26T22:30:00.1Z",
		"2026-07-26T22:30:00.0015Z",
		"2026-07-26T22:30:00.123456789Z",
	}

	for _, literal := range tests {
		t.Run(literal, func(t *testing.T) {
			got := timefmt.Format(mustParseRFC3339(t, literal))
			if !nineFractionalDigits.MatchString(got) {
				t.Fatalf("Format(%q) = %q, want exactly nine fractional digits before Z", literal, got)
			}
		})
	}
}

func mustParseRFC3339(t *testing.T, literal string) time.Time {
	t.Helper()

	parsed, err := time.Parse(time.RFC3339Nano, literal)
	if err != nil {
		t.Fatalf("time.Parse(time.RFC3339Nano, %q): %v", literal, err)
	}
	return parsed
}
