package entity

// Op enumerates the closed set of predicate operators the contract
// supports. The closed set keeps provider validation cheap and prevents
// drift between providers (every provider must understand every Op or
// reject the predicate with ErrInvalid).
type Op string

const (
	// OpEqual matches when the entity field equals Value.
	OpEqual Op = "eq"

	// OpNotEqual matches when the entity field does not equal Value.
	OpNotEqual Op = "ne"

	// OpBefore matches when the entity field (a time-typed value) is
	// strictly before Value (a time.Time). Providers MUST return
	// ErrInvalid when applied to a non-time field.
	OpBefore Op = "before"

	// OpAfter matches when the entity field is strictly after Value.
	OpAfter Op = "after"

	// OpIn matches when the entity field equals any element of Value.
	// Value MUST be a slice ([]any or a typed slice); providers MUST
	// return ErrInvalid otherwise.
	OpIn Op = "in"
)

// FieldPredicate matches a single field against an Op and Value. Field
// names are plugin-defined; the host never interprets them.
type FieldPredicate struct {
	Field string `json:"field"`
	Op    Op     `json:"op"`
	Value any    `json:"value"`
}

// Filter is a list of field-level predicates ANDed together. An empty
// Predicates slice is a valid "match all" filter for ListOp; BatchUpdateOp
// rejects it as a footgun guard (see BatchUpdateOp).
type Filter struct {
	Predicates []FieldPredicate `json:"predicates,omitempty"`
}

// IsEmpty reports whether the filter contains no predicates.
func (f Filter) IsEmpty() bool { return len(f.Predicates) == 0 }

// Page bounds the result set returned by ListOp. Cursor is opaque to the
// host: providers that paginate by offset use offset semantics; providers
// that paginate by token use token semantics. The host stores Cursor and
// forwards it verbatim on subsequent calls but never decodes it.
//
// SortBy names a field; SortDesc reverses the default ascending order.
// Empty SortBy means "provider's default order" (typically created_at).
type Page struct {
	Limit    int    `json:"limit,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	SortBy   string `json:"sort_by,omitempty"`
	SortDesc bool   `json:"sort_desc,omitempty"`
}
