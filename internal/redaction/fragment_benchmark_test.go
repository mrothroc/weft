package redaction

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func maximumFragmentInventory() []string {
	// A minimum-width value maximizes the count under both admission ceilings.
	const perValue = MinEnvValueLen*24 + 256 + 2*MinEnvValueLen
	const count = min(MaxInventoryBytes/MinEnvValueLen, (32<<20)/perValue)
	rng := rand.New(rand.NewPCG(146, 419))
	permutation := rng.Perm(count)
	values := make([]string, count)
	for i, n := range permutation {
		values[i] = fmt.Sprintf("%0*x", MinEnvValueLen, n)
	}
	return values
}

func BenchmarkMaximumFragmentAdmission(b *testing.B) {
	values := maximumFragmentInventory()
	b.Run(fmt.Sprintf("secrets=%d", len(values)), func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var inv Inventory
			if err := inv.Admit(values...); err != nil {
				b.Fatal(err)
			}
			s := NewStreamWithOptions(inv.Matcher(), StreamOptions{Mode: SharedFragments})
			s.Push("incident diagnostic\n")
		}
	})
}

func BenchmarkSharedFragmentDrain(b *testing.B) {
	values := maximumFragmentInventory()
	for name, keys := range map[string][]string{"provider": {incidentKey}, "max_count": values} {
		b.Run(name, func(b *testing.B) {
			s := NewStreamWithOptions(New(keys...), StreamOptions{Mode: SharedFragments, Patterns: true})
			text := strings.Repeat(incidentLine+"\n", 128)
			s.Push(text)
			b.SetBytes(int64(len(text)))
			b.ReportAllocs()
			for b.Loop() {
				s.Push(text)
			}
		})
	}
}

// BenchmarkMaximumFragmentDictionary isolates construction from validation and
// exact indexing. The previous matcher had no fragment dictionary.
func BenchmarkMaximumFragmentDictionary(b *testing.B) {
	values := maximumFragmentInventory()
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		matcher := New(values...)
		b.StartTimer()
		keys := matcher.fragmentKeys()
		b.ReportMetric(float64(cap(keys)*MinEnvValueLen), "index-B")
	}
}

// BenchmarkMaximumFragmentRefresh keeps the preceding epoch live in the
// stream until the admitted replacement has built its own index.
func BenchmarkMaximumFragmentRefresh(b *testing.B) {
	values := maximumFragmentInventory()
	last := len(values) - 1
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		var inv Inventory
		if err := inv.Admit(values[:last]...); err != nil {
			b.Fatal(err)
		}
		stream := NewStreamWithOptions(inv.Matcher(), StreamOptions{Mode: SharedFragments})
		stream.Push("incident diagnostic\n")
		b.StartTimer()
		if err := inv.Admit(values[last]); err != nil {
			b.Fatal(err)
		}
		stream.UpdateMatcher(inv.Matcher())
	}
}

func BenchmarkSharedFragmentLookup(b *testing.B) {
	values := maximumFragmentInventory()
	for name, keys := range map[string][]string{"provider": {incidentKey}, "max_count": values} {
		b.Run(name, func(b *testing.B) {
			s := NewStreamWithOptions(New(keys...), StreamOptions{Mode: SharedFragments})
			s.raw = []byte(strings.Repeat(incidentLine+"\n", 128))
			s.masked = make([]bool, len(s.raw))
			b.SetBytes(int64(len(s.raw)))
			b.ReportAllocs()
			for b.Loop() {
				s.fragmentScan = 0
				s.maskLiterals()
			}
		})
	}
}
