package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/sqlpaging"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// scanner is an interface satisfied by both *sql.Row and *sql.Rows, letting the
// generic read helpers (and each vertical's scan<Entity>) share one row source.
type scanner interface {
	Scan(dest ...any) error
}

// exporter is the subset of store behavior the CRUD wiring helpers need to
// fire JSON export side effects. Both *SQLiteStore and *txStore satisfy it.
type exporter interface {
	maybeExport(entityType, id string, v any)
	maybeRemoveExport(entityType, id string)
}

var _ exporter = (*SQLiteStore)(nil)
var _ exporter = (*txStore)(nil)

// getByID runs the read-one-row-by-id path shared by every vertical. selectSQL
// is the full "SELECT <cols> FROM <table> WHERE id = ?".
func getByID[T any](ctx context.Context, q querier, selectSQL, id, label string, scan func(scanner) (T, error)) (*T, error) {
	row := q.QueryRowContext(ctx, selectSQL, id)
	v, err := scan(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%s %s: %w", label, id, model.ErrNotFound)
		}
		return nil, fmt.Errorf("getting %s %s: %w", label, id, err)
	}
	return &v, nil
}

// defaultListOrderBy is the canonical stable ordering: id (immutable primary
// key) breaks created_at ties so paginated pages stay stable.
const defaultListOrderBy = " ORDER BY created_at DESC, id DESC"

// listLabels supplies the nouns used in the wrapped errors.
type listLabels struct{ singular, plural string }

// labels derives a listLabels for a regular noun. Callers with an irregular or
// uncountable plural (e.g. "entities", "task progress") pass an explicit
// listLabels to finishListOrdered instead of routing through this helper.
func labels(singular string) listLabels { return listLabels{singular, pluralize(singular)} }

// pluralize applies the common English pluralization rules so error nouns read
// correctly without hand-writing each plural:
//   - a consonant followed by "y" becomes "ies" (category -> categories);
//     a vowel + "y" keeps the naive "+s" (journey -> journeys)
//   - a sibilant ending (s, x, z, ch, sh) takes "es" (status -> statuses)
//   - everything else takes "s" (task -> tasks)
func pluralize(singular string) string {
	if singular == "" {
		return ""
	}
	if strings.HasSuffix(singular, "y") && len(singular) >= 2 && !isVowel(singular[len(singular)-2]) {
		return singular[:len(singular)-1] + "ies"
	}
	if strings.HasSuffix(singular, "s") || strings.HasSuffix(singular, "x") ||
		strings.HasSuffix(singular, "z") || strings.HasSuffix(singular, "ch") ||
		strings.HasSuffix(singular, "sh") {
		return singular + "es"
	}
	return singular + "s"
}

func isVowel(b byte) bool {
	switch b {
	case 'a', 'e', 'i', 'o', 'u', 'A', 'E', 'I', 'O', 'U':
		return true
	default:
		return false
	}
}

// finishList keeps the canonical defaultListOrderBy ordering.
func finishList[T any](ctx context.Context, q querier, baseQuery string, conditions []string, args []any, limit, offset int, label string, scan func(scanner) (T, error)) ([]T, error) {
	return finishListOrdered(ctx, q, baseQuery, conditions, args, defaultListOrderBy, limit, offset, labels(label), scan)
}

// finishListOrdered is finishList with a caller-chosen ORDER BY clause (which
// MUST include a unique tiebreak column) and explicit error nouns.
func finishListOrdered[T any](ctx context.Context, q querier, baseQuery string, conditions []string, args []any, orderBy string, limit, offset int, lbl listLabels, scan func(scanner) (T, error)) ([]T, error) {
	query := baseQuery
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += orderBy
	query, args = sqlpaging.Append(query, args, limit, offset)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", lbl.plural, err)
	}
	defer func() { _ = rows.Close() }()
	// Pre-size the result to the page LIMIT so the append loop avoids repeated
	// slice growth. limit is the upper bound on returned rows; an unbounded page
	// (limit <= 0) has no known size, so start from a non-nil empty slice. Both
	// branches yield a non-nil slice, keeping the empty-result contract.
	results := []T{}
	if limit > 0 {
		results = make([]T, 0, limit)
	}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning %s: %w", lbl.singular, err)
		}
		results = append(results, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating %s rows: %w", lbl.singular, err)
	}
	return results, nil
}

// deleteByID runs the delete-one-row-by-id path. table is the physical table
// name (may differ from label, e.g. user_journeys vs journey).
func deleteByID(ctx context.Context, q querier, table, id, label string) error {
	result, err := q.ExecContext(ctx, "DELETE FROM "+table+" WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("deleting %s %s: %w", label, id, decisionClaimError(err))
	}
	return requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for %s %s", label, id),
		fmt.Errorf("%s %s: %w", label, id, model.ErrNotFound),
	)
}

// createExported runs a create/update mutation then fires the export write for
// the returned entity. Used by every Create*/Update* store & tx method.
func createExported[T any](e exporter, entityType string, idOf func(*T) string, mutate func() (*T, error)) (*T, error) {
	v, err := mutate()
	if err != nil {
		return nil, err
	}
	e.maybeExport(entityType, idOf(v), v)
	return v, nil
}

// deleteExported runs a delete mutation then removes the export. Used by every Delete* store & tx method.
func deleteExported(e exporter, entityType, id string, mutate func() error) error {
	if err := mutate(); err != nil {
		return err
	}
	e.maybeRemoveExport(entityType, id)
	return nil
}
