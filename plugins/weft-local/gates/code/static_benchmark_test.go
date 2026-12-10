package code

import (
	"fmt"
	"strings"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

var benchmarkLineFindingCount int

func BenchmarkStaticGateLineChecks(b *testing.B) {
	file := representativeLineScanFile()
	checks := lineChecksForFile(file)

	b.Run("separate_scanners", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			benchmarkLineFindingCount = len(benchmarkSeparateLineFindings(file, checks))
		}
	})

	b.Run("combined_scanner", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			benchmarkLineFindingCount = len(checkLineFindings(file, checks...))
		}
	})
}

func representativeLineScanFile() CodeFile {
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	sb.WriteString("var generatedValues = []int{\n")
	// Generated Go often contains large sparse sections; these short lines keep
	// the benchmark focused on scanner fan-out rather than parser or regex cost.
	for i := 0; i < 20000; i++ {
		if i%1000 == 0 {
			fmt.Fprintf(&sb, "\t%d,\n", i)
			continue
		}
		sb.WriteByte('\n')
	}
	sb.WriteString("}\n")
	sb.WriteString("// TODO: resolve generated follow-up\n")
	sb.WriteString("var password = \"hardcoded123\"\n")

	return CodeFile{
		Path:    "representative.go",
		Content: sb.String(),
	}
}

func benchmarkSeparateLineFindings(file CodeFile, checks []lineCheck) []gate.Finding {
	var findings []gate.Finding
	for _, check := range checks {
		findings = append(findings, checkLineFindings(file, check)...)
	}
	return findings
}
