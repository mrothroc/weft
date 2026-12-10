package redaction

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkInventoryEpochAllocation(b *testing.B) {
	b.ReportAllocs()
	for n := 0; n < b.N; n++ {
		inv := &Inventory{}
		for epoch := 0; epoch < 16; epoch++ {
			if err := inv.Admit(fmt.Sprintf("credential-version-%02d-", epoch) + strings.Repeat("Q", 2048)); err != nil {
				b.Fatal(err)
			}
		}
	}
}
