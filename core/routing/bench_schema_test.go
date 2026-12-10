package routing

import "testing"

// BenchmarkFlatten_BasicOneOf exercises the smaller in-test fixture so the
// fixed per-call overhead (single Unmarshal pass + extras copy) shows
// without the large-schema noise.
func BenchmarkFlatten_BasicOneOf(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Flatten(fixtureBasicOneOf); err != nil {
			b.Fatalf("Flatten: %v", err)
		}
	}
}
