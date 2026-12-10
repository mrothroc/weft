package weftlocal

import (
	"encoding/json"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/mcp"
)

const (
	MinListPageBudget     = 1 << 10
	DefaultListPageBudget = 8 << 20
	MaxListPageBudget     = transport.DefaultMaxFrameBytes - 1<<20
)

// WithListPageBudget sets the public list result budget at construction.
func WithListPageBudget(budget int) Option {
	return func(p *Plugin) {
		if budget >= MinListPageBudget && budget <= MaxListPageBudget {
			p.listPageBudget = budget
		}
	}
}

// packListPage encodes rows once, then checks the full decorated result that
// the handler will send. items may contain one lookahead row beyond pg.Limit.
func packListPage[T any](p *Plugin, items []T, pg mcp.Pagination, render func([]T, mcp.PaginatedResult[json.RawMessage]) HandlerResult) (HandlerResult, error) {
	budget := p.listPageBudget
	rows := make([]json.RawMessage, 0, min(pg.Limit, len(items)))
	rowBytes := 2 // JSON array brackets
	for _, item := range items[:cap(rows)] {
		raw, err := marshalResult(item)
		if err != nil {
			return HandlerResult{}, err
		}
		if len(rows) > 0 {
			rowBytes++ // separator
		}
		if len(raw) > budget-rowBytes {
			break
		}
		rows = append(rows, raw)
		rowBytes += len(raw)
	}

	for {
		count := len(rows)
		page := mcp.PaginatedResult[json.RawMessage]{
			Items: rows,
			Pagination: mcp.PaginationInfo{
				Limit: pg.Limit, Offset: pg.Offset, Count: count, HasMore: count < len(items),
			},
		}
		candidate := result(page)
		if render != nil {
			candidate = render(items[:count], page)
		}
		raw, err := candidate.encode(candidate.value)
		if err != nil {
			return HandlerResult{}, err
		}
		if len(raw) <= budget {
			if count == 0 && len(items) > 0 {
				return HandlerResult{}, listPageTooLarge(pg.Offset, budget, "single_row")
			}
			return HandlerResult{value: raw, encode: encodedListPage}, nil
		}
		if count == 0 {
			return HandlerResult{}, listPageTooLarge(pg.Offset, budget, "metadata")
		}
		if count == 1 {
			rows = rows[:0] // distinguish an oversized row from oversized metadata
			continue
		}
		// Skip enough rows to account for the measured excess using their
		// encoded sizes as an estimate. Decorations may change as well, so
		// re-encode and check, always trying at least the first row.
		excess := len(raw) - budget
		for count > 1 && excess > 0 {
			count--
			excess -= len(rows[count]) + 1
		}
		rows = rows[:count]
	}
}

func encodedListPage(value any) (json.RawMessage, error) {
	return value.(json.RawMessage), nil
}

func listPageTooLarge(offset, budget int, cause string) error {
	return &ProtocolError{
		Code:    transport.ProtocolCodeFrameTooLarge,
		Message: "list response cannot fit its configured byte budget",
		Details: map[string]any{"offset": offset, "budget": budget, "cause": cause},
	}
}
