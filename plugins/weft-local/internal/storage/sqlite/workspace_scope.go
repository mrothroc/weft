package sqlite

import "strings"

// appendProjectScope applies resolved membership before pagination and counts.
// The column is a source-code SQL expression, never a request-supplied identifier.
func appendProjectScope(conditions *[]string, args *[]any, column string, ids []string) {
	if ids == nil {
		return
	}
	if len(ids) == 0 {
		*conditions = append(*conditions, "1 = 0")
		return
	}
	*conditions = append(*conditions, column+" IN ("+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+")")
	for _, id := range ids {
		*args = append(*args, id)
	}
}
