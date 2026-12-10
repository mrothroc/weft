package mcp

import "fmt"

const (
	// DefaultLimit is the default number of items returned per page.
	DefaultLimit = 50
	// MaxLimit caps the maximum page size to prevent oversized responses.
	MaxLimit = 200
)

// Pagination holds resolved pagination parameters.
type Pagination struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// PaginatedResult wraps a list response with pagination metadata.
type PaginatedResult[T any] struct {
	Items      []T            `json:"items"`
	Pagination PaginationInfo `json:"pagination"`
}

// PaginationInfo describes the current page position.
type PaginationInfo struct {
	Limit   int  `json:"limit"`
	Offset  int  `json:"offset"`
	Count   int  `json:"count"`
	HasMore bool `json:"has_more"`
}

// StringArg extracts a string argument from MCP request args, handling the case
// where JSON numbers (float64) are sent for ID fields. Returns empty string if
// the key is missing or cannot be coerced.
func StringArg(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return v
	}
	if v, ok := args[key].(float64); ok {
		return fmt.Sprintf("%.0f", v)
	}
	return ""
}

// ParsePagination extracts limit and offset from MCP request arguments,
// applying defaults and bounds.
func ParsePagination(args map[string]any) Pagination {
	p := Pagination{
		Limit:  DefaultLimit,
		Offset: 0,
	}

	if v, ok := args["limit"].(float64); ok && v > 0 {
		p.Limit = int(v)
	}
	if p.Limit > MaxLimit {
		p.Limit = MaxLimit
	}

	if v, ok := args["offset"].(float64); ok && v >= 0 {
		p.Offset = int(v)
	}

	return p
}

// BuildPaginatedResult builds a PaginatedResult from a slice that was fetched with
// limit+1 to detect whether more items exist. If items has more than limit
// entries, the extra item is trimmed and has_more is set to true.
func BuildPaginatedResult[T any](items []T, p Pagination) PaginatedResult[T] {
	hasMore := len(items) > p.Limit
	if hasMore {
		items = items[:p.Limit]
	}
	if items == nil {
		items = []T{}
	}
	return PaginatedResult[T]{
		Items: items,
		Pagination: PaginationInfo{
			Limit:   p.Limit,
			Offset:  p.Offset,
			Count:   len(items),
			HasMore: hasMore,
		},
	}
}
