package quest

import _ "embed"

// SchemaJSON is the JSON Schema for the interactive quest tool, embedded so the
// host can advertise the tool's action/flag surface on the CLI and MCP surfaces
// without importing the weft-local plugin. It is a core-owned copy of the
// neutral quest schema (the tool carries no SDLC vocabulary).
//
//go:embed schema.json
var SchemaJSON []byte
