package model

import "time"

// InterchangeImport records a successfully-applied portable interchange
// envelope so exact replays can be treated as no-ops without matching names or
// reusing producer IDs.
type InterchangeImport struct {
	EnvelopeSHA256 string    `json:"envelope_sha256"`
	FormatVersion  string    `json:"format_version"`
	ImportedCount  int       `json:"imported_count"`
	CountsJSON     string    `json:"counts_json"`
	SourceMapJSON  string    `json:"source_map_json"`
	CreatedAt      time.Time `json:"created_at"`
}

// CreateInterchangeImport is the storage input for recording a successful
// interchange import. CreatedAt is storage-owned.
type CreateInterchangeImport struct {
	EnvelopeSHA256 string `json:"envelope_sha256"`
	FormatVersion  string `json:"format_version"`
	ImportedCount  int    `json:"imported_count"`
	CountsJSON     string `json:"counts_json"`
	SourceMapJSON  string `json:"source_map_json"`
}
