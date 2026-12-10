package mcp

import (
	"testing"
	"time"
)

func TestJitterDuration(t *testing.T) {
	for _, base := range []time.Duration{0, -time.Second, time.Nanosecond, 3 * time.Nanosecond, time.Second} {
		t.Run(base.String(), func(t *testing.T) {
			for range 100 {
				got := jitterDuration(base)
				if base <= 0 {
					if got != 0 {
						t.Fatalf("jitterDuration(%v) = %v, want 0", base, got)
					}
				} else if got < base/2 || got >= base/2+base {
					t.Fatalf("jitterDuration(%v) = %v, want [%v, %v)", base, got, base/2, base/2+base)
				}
			}
		})
	}
}
