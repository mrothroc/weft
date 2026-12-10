package cli

import (
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// TestCombineInternalEvidence covers the equivalence properties that
// previously held when combineInternalEvidence projected through
// []executor.AdapterEvidence: empty input, single-entry, and the
// "\n---\n" delimiter between entries. Pin the behavior so the
// no-intermediate-slice refactor cannot
// regress the wire format the daemon emits to AdapterEvent.Output.
func TestCombineInternalEvidence(t *testing.T) {
	tests := []struct {
		name string
		in   []iexecutor.Evidence
		want string
	}{
		{
			name: "empty returns empty string",
			in:   nil,
			want: "",
		},
		{
			name: "single entry has no delimiter",
			in: []iexecutor.Evidence{
				{Type: iexecutor.EvidenceTypeLog, Content: "only one", Source: "s"},
			},
			want: "only one",
		},
		{
			name: "multiple entries joined by delimiter",
			in: []iexecutor.Evidence{
				{Type: iexecutor.EvidenceTypeLog, Content: "first", Source: "a"},
				{Type: iexecutor.EvidenceTypeOutput, Content: "second", Source: "b"},
				{Type: iexecutor.EvidenceTypeLogs, Content: "third", Source: "c"},
			},
			want: "first\n---\nsecond\n---\nthird",
		},
		{
			name: "empty content entries still produce delimiters",
			in: []iexecutor.Evidence{
				{Type: iexecutor.EvidenceTypeLog, Content: "", Source: "a"},
				{Type: iexecutor.EvidenceTypeLog, Content: "x", Source: "b"},
			},
			want: "\n---\nx",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := combineInternalEvidence(tc.in)
			if got != tc.want {
				t.Errorf("combineInternalEvidence = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCombineInternalEvidenceMatchesAdapterEquivalent guards the
// invariant that drove the original two-step implementation: the output
// of combineInternalEvidence must equal what combineAdapterEvidence
// would produce on the projected slice. After the refactor we iterate
// once directly, so we re-prove the equivalence on a representative
// fixture instead of paying the allocation on every call.
func TestCombineInternalEvidenceMatchesAdapterEquivalent(t *testing.T) {
	internal := []iexecutor.Evidence{
		{Type: iexecutor.EvidenceTypeCommand, Content: "go test ./...", Source: "shell"},
		{Type: iexecutor.EvidenceTypeOutput, Content: "ok\ndone", Source: "test-runner"},
		{Type: iexecutor.EvidenceTypeFile, Content: "@@ -1 +1 @@", Source: "diff"},
	}
	adapter := make([]executor.AdapterEvidence, 0, len(internal))
	for _, e := range internal {
		adapter = append(adapter, executor.AdapterEvidence{
			Type:    string(e.Type),
			Content: e.Content,
			Source:  e.Source,
		})
	}
	if got, want := combineInternalEvidence(internal), combineAdapterEvidence(adapter); got != want {
		t.Errorf("internal=%q adapter=%q (must be identical)", got, want)
	}
}

// BenchmarkCombineInternalEvidence measures allocations on the steady-state
// path so the no-intermediate-slice refactor
// can be evidenced. Run with `go test -bench=. -benchmem ./internal/cli/`.
func BenchmarkCombineInternalEvidence(b *testing.B) {
	sizes := []int{1, 5, 20}
	for _, n := range sizes {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			ev := make([]iexecutor.Evidence, n)
			for i := range ev {
				ev[i] = iexecutor.Evidence{
					Type:    iexecutor.EvidenceTypeOutput,
					Content: strings.Repeat("x", 64),
					Source:  "src",
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = combineInternalEvidence(ev)
			}
		})
	}
}
