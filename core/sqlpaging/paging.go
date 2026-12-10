// Package sqlpaging is the one emitter of SQLite LIMIT/OFFSET clauses. Every
// store that pages a SELECT, in core or in a plugin, appends its paging here,
// so an offset is never emitted without the LIMIT that SQLite requires before
// it, and an offset-only page is never silently dropped.
package sqlpaging

// noRowLimit is SQLite's sentinel for a LIMIT clause with no row limit.
const noRowLimit = -1

// Append appends the paging clause and its bound parameters to query. A
// positive limit caps the rows; a positive offset skips rows, and when it comes
// without a positive limit the clause binds the no-row-limit sentinel, because
// SQLite accepts OFFSET only after LIMIT. Non-positive values page nothing.
// Values are always bound, never interpolated.
func Append(query string, args []any, limit, offset int) (string, []any) {
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	} else if offset > 0 {
		query += " LIMIT ?"
		args = append(args, noRowLimit)
	}
	if offset > 0 {
		query += " OFFSET ?"
		args = append(args, offset)
	}
	return query, args
}
