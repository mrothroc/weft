package main

import "sort"

// entry is one classified import. Fields are exported so encoding/json
// serializes them. Order of fields matches the desired column order in
// the JSON output.
type entry struct {
	Category    string `json:"category"`
	ImporterDir string `json:"importer_dir"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	ImportPath  string `json:"import_path"`
	HasAllow    bool   `json:"has_allow_marker"`
	AllowReason string `json:"allow_reason,omitempty"`
}

// report is the top-level JSON document. The two arrays are kept as
// separate top-level keys (rather than a single flat list with a
// category field) so consumers — including humans reading the diff —
// can scan one bucket without filtering.
type report struct {
	DirectPluginImports []entry  `json:"direct_plugin_imports"`
	DomainImports       []entry  `json:"domain_imports"`
	Summary             *summary `json:"summary,omitempty"`
}

// summary is an optional counts block. It is informational; the
// stable, sorted entry arrays are the source of truth.
type summary struct {
	DirectPluginCount    int            `json:"direct_plugin_count"`
	DomainCount          int            `json:"domain_count"`
	PerImportPathCounts  map[string]int `json:"per_import_path_counts"`
	PerImporterDirCounts map[string]int `json:"per_importer_dir_counts"`
}

// sortEntries enforces a total order on inventory entries so output
// is deterministic. The sort key cascade is:
//
//  1. importer_dir — groups all leaks from one package together so a
//     reader can audit one importing site at a time.
//  2. file — within a package, alphabetize files.
//  3. line — within a file, top-to-bottom.
//  4. import_path — fully resolves any remaining ties (e.g. multiple
//     imports on the same logical "line" after parser normalization,
//     which would otherwise yield unstable ordering).
func sortEntries(entries []entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.ImporterDir != b.ImporterDir {
			return a.ImporterDir < b.ImporterDir
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.ImportPath < b.ImportPath
	})
}

// buildSummary produces an optional counts block. Maps are JSON-encoded
// with sorted keys by encoding/json, so the summary remains
// deterministic too.
func buildSummary(rep report) *summary {
	s := &summary{
		DirectPluginCount:    len(rep.DirectPluginImports),
		DomainCount:          len(rep.DomainImports),
		PerImportPathCounts:  map[string]int{},
		PerImporterDirCounts: map[string]int{},
	}
	for _, e := range rep.DirectPluginImports {
		s.PerImportPathCounts[e.ImportPath]++
		s.PerImporterDirCounts[e.ImporterDir]++
	}
	for _, e := range rep.DomainImports {
		s.PerImportPathCounts[e.ImportPath]++
		s.PerImporterDirCounts[e.ImporterDir]++
	}
	return s
}
