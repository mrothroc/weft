package bundled

import (
	"embed"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/internal/plugin/bundled/bundledcap"
)

//go:embed staged inventory.json
var FS embed.FS

// MaxAggregateBytes is the hard cap on the total embedded contribution from all
// bundled plugins.
const MaxAggregateBytes int64 = bundledcap.MaxAggregateBytes

// Entry describes one staged file. Path is forward-slash-separated and rooted
// at the package FS root.
type Entry struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// Manifest is the on-disk shape of inventory.json.
type Manifest struct {
	Entries            []Entry `json:"entries"`
	AggregateSizeBytes int64   `json:"aggregate_size_bytes"`
}

// Inventory parses the embedded inventory and returns the staged file list and
// recorded aggregate without starting any plugin subprocess.
func Inventory() ([]Entry, int64, error) {
	raw, err := FS.ReadFile("inventory.json")
	if err != nil {
		return nil, 0, fmt.Errorf("bundled: read inventory.json: %w", err)
	}
	var manifest Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, 0, fmt.Errorf("bundled: parse inventory.json: %w", err)
	}
	return manifest.Entries, manifest.AggregateSizeBytes, nil
}
