// Output selection and table rendering for proxied plugin responses.
package pluginproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/readverb"
)

type pluginOutputView uint8

const (
	outputPassthrough pluginOutputView = iota
	outputTable
	outputJSON
	outputJSONPage
)

// registerProxyOutputFlag runs after schema binding so output controls and
// provider arguments have separate ownership.
func registerProxyOutputFlag(cmd *cobra.Command, tableDefault bool) func() (pluginOutputView, error) {
	if tableDefault {
		selectedJSON := RegisterListOutputFormatFlag(cmd)
		return func() (pluginOutputView, error) {
			jsonMode, err := selectedJSON()
			if jsonMode {
				return outputJSONPage, err
			}
			return outputTable, err
		}
	}
	name := cmd.Name()
	verb, _, _ := strings.Cut(strings.ReplaceAll(name, "-", "_"), "_")
	if !readverb.IsRead(name) || (verb != "list" && verb != "get" && verb != "search") {
		return nil
	}
	flags := cmd.Flags()
	format := flags.String(plugin.ListOutputFormatFlag, "", "Output format (json)")
	return func() (pluginOutputView, error) {
		if !flags.Changed(plugin.ListOutputFormatFlag) {
			return outputPassthrough, nil
		}
		if *format != "json" {
			return outputPassthrough, fmt.Errorf("--%s must be json, got %q", plugin.ListOutputFormatFlag, *format)
		}
		if verb == "list" || verb == "search" {
			return outputJSONPage, nil
		}
		return outputJSON, nil
	}
}

// RegisterListOutputFormatFlag adds the selector after schema flags have been
// wired so it can preserve an existing input-style --json.
func RegisterListOutputFormatFlag(cmd *cobra.Command) func() (bool, error) {
	flags := cmd.Flags()
	format := flags.String(plugin.ListOutputFormatFlag, "table", "List output format (json or table)")
	var legacyJSON *bool
	if flags.Lookup("json") == nil {
		legacyJSON = flags.Bool("json", false, "Output raw JSON envelope instead of a human-readable table")
	}
	return func() (bool, error) {
		rawJSON := legacyJSON != nil && *legacyJSON
		if !flags.Changed(plugin.ListOutputFormatFlag) {
			return rawJSON, nil
		}
		if *format != "json" && *format != "table" {
			return false, fmt.Errorf("--%s must be json or table, got %q", plugin.ListOutputFormatFlag, *format)
		}
		if legacyJSON != nil && flags.Changed("json") && rawJSON != (*format == "json") {
			return false, fmt.Errorf("--%s=%s conflicts with --json=%t", plugin.ListOutputFormatFlag, *format, rawJSON)
		}
		return *format == "json", nil
	}
}

// decodeListEnvelope applies the list-envelope rule from design note 3. It
// returns nil rows when the result cannot be rendered as a list; the caller
// then prints the raw JSON with a stderr notice.
func decodeListEnvelope(raw []byte) ([]map[string]any, listPagination) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, listPagination{}
	}
	rows := extractItems(envelope)

	// A nested pagination object describes the page even when the envelope
	// also carries a top-level count.
	if nested := envelope["pagination"]; len(nested) > 0 && nested[0] == '{' {
		raw = nested
	}
	var page listPagination
	if err := json.Unmarshal(raw, &page); err != nil {
		return rows, listPagination{}
	}
	return rows, page
}

// listPagination is the generic page-position envelope carried by a
// paginated list response. The field set is host-neutral: it names no
// tool, action or domain concept. Providers report the page size as
// "returned" or "count"; both are accepted.
type listPagination struct {
	Offset   *int `json:"offset"`
	Count    *int `json:"count"`
	Returned *int `json:"returned"`
	HasMore  bool `json:"has_more"`
}

// writeTruncationNotice writes a stderr-only notice when the page reports
// more results, so a table never looks like a complete set while stdout
// keeps only the data rows. The next offset is offset plus the reported
// page size (returned, then count, then the rendered row count); without a
// usable offset it says only that more results exist, never inventing one.
func writeTruncationNotice(page listPagination, rowCount int, stderr io.Writer) error {
	if !page.HasMore {
		return nil
	}
	count := rowCount
	if page.Returned != nil {
		count = *page.Returned
	} else if page.Count != nil {
		count = *page.Count
	}
	if page.Offset == nil || *page.Offset < 0 || count <= 0 || count > math.MaxInt-*page.Offset {
		_, err := fmt.Fprintln(stderr, "more results are available; raise --offset to continue")
		return err
	}
	_, err := fmt.Fprintf(stderr, "more results are available; rerun with --offset %d\n", *page.Offset+count)
	return err
}

// extractItems prefers the explicit items field. Other envelopes must have
// exactly one top-level array of objects.
func extractItems(envelope map[string]json.RawMessage) []map[string]any {
	if raw, ok := envelope["items"]; ok {
		return decodeRows(raw)
	}
	var items []map[string]any
	for _, raw := range envelope {
		rows := decodeRows(raw)
		if rows == nil {
			continue
		}
		if items != nil {
			return nil
		}
		items = rows
	}
	return items
}

func decodeRows(raw json.RawMessage) []map[string]any {
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil
	}
	for _, row := range rows {
		if row == nil {
			return nil
		}
	}
	return rows
}

// renderItemsTable writes a tab-aligned table of items to stdout. The
// column set is the union of keys across all items (see pickColumns),
// sorted alphabetically for a deterministic order. When items is empty we write a friendly
// "(no items)" line so the operator does not get a silent empty
// stdout that scripts might confuse with "command failed".
func renderItemsTable(items []map[string]any, stdout io.Writer) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(stdout, "(no items)")
		return err
	}
	columns := pickColumns(items)
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	// Header
	if _, err := fmt.Fprintln(w, strings.Join(columns, "\t")); err != nil {
		return err
	}
	// Rows
	for _, item := range items {
		cells := make([]string, len(columns))
		for i, col := range columns {
			cells[i] = formatCell(item[col])
		}
		if _, err := fmt.Fprintln(w, strings.Join(cells, "\t")); err != nil {
			return err
		}
	}
	return w.Flush()
}

// pickColumns returns the deterministic ordered column set for a list
// of items. Strategy: collect every key from every item, then sort
// alphabetically. We do NOT take only the first item's keys because
// plugins legitimately return heterogeneous shapes (e.g. designs that
// optionally include a `last_review` field on some rows). Alphabetic
// order is the simplest deterministic strategy that stays free of
// domain vocabulary.
func pickColumns(items []map[string]any) []string {
	seen := map[string]struct{}{}
	for _, item := range items {
		for k := range item {
			seen[k] = struct{}{}
		}
	}
	cols := make([]string, 0, len(seen))
	for k := range seen {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	return cols
}

// formatCell renders a single JSON value as a compact string. nil
// becomes "-" so empty cells are visually distinct from "0" or "".
// Composite values (maps, slices) are re-marshalled to JSON so the
// table stays one-row-per-item even when an item carries nested
// structure.
func formatCell(v any) string {
	if v == nil {
		return "-"
	}
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		// Render integer floats without trailing ".0" for readability.
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%g", t)
	case map[string]any, []any:
		raw, err := json.Marshal(t)
		if err != nil {
			return fmt.Sprintf("%v", t)
		}
		return string(raw)
	default:
		return fmt.Sprintf("%v", t)
	}
}
