package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// EntityStore implements storage.EntityStore backed by SQLite.
// Each entity type gets its own table with an id column, a data JSON column,
// and optional indexed columns extracted from the JSON data.
//
// Callers must call EnsureEntity once per entity type in each process before
// CreateEntity, UpdateEntity, or ListEntities. EnsureEntity is the declared
// startup-registration contract for bundle.entities and populates the in-memory
// index registry used to maintain and query indexed columns.
type EntityStore struct {
	db  *sql.DB
	exp exporter
	mu  sync.RWMutex
	// indexes is populated only by EnsureEntity; it is intentionally in-memory
	// and depends on the per-process startup registration contract above.
	indexes map[string][]string
}

// NewEntityStore creates an EntityStore backed by the given SQLite database.
// Call EnsureEntity for each registered entity type before using CRUD methods
// so the per-process indexed-field registry is populated.
func NewEntityStore(db *sql.DB, exp exporter) *EntityStore {
	return &EntityStore{
		db:      db,
		exp:     exp,
		indexes: make(map[string][]string),
	}
}

// EnsureEntity creates the table for an entity type if it doesn't exist.
// Indexed fields get their own columns for efficient queries. EnsureEntity must
// be called once per entity type per process before CreateEntity, UpdateEntity,
// or ListEntities so the in-memory index registry reflects bundle.entities.
func (s *EntityStore) EnsureEntity(ctx context.Context, entityType string, indexes []string) error {
	if err := validateEntityIndexes(entityType, indexes); err != nil {
		return err
	}

	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return fmt.Errorf("begin ensure entity %q: %w", entityType, err)
	}
	defer func() { _ = tx.Rollback() }()

	table := sanitizeTable(entityType)
	qTable := quoteIdent(table)

	// Build CREATE TABLE with id, data (JSON), created_at, updated_at, + index columns.
	cols := []string{
		quoteIdent("id") + " TEXT PRIMARY KEY",
		quoteIdent("data") + " TEXT NOT NULL",
		quoteIdent("created_at") + " TEXT NOT NULL",
		quoteIdent("updated_at") + " TEXT NOT NULL",
	}
	for _, idx := range indexes {
		// Indexed JSON projections intentionally have no declared type. With
		// SQLite NONE affinity, json_extract's native INTEGER/REAL/TEXT/NULL
		// value is stored unchanged and later compared without text coercion,
		// keeping indexed filters semantically aligned with json_extract(data, ?)
		// fallback filters.
		cols = append(cols, quoteIdent(sanitizeColumn(idx)))
	}

	createSQL := fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s (%s)",
		qTable, strings.Join(cols, ", "))

	if _, err := tx.ExecContext(ctx, createSQL); err != nil {
		return fmt.Errorf("ensure entity %q: %w", entityType, err)
	}

	presentColumns, err := tableColumns(ctx, tx.Tx, qTable)
	if err != nil {
		return fmt.Errorf("inspect entity %q columns: %w", entityType, err)
	}

	for _, idx := range indexes {
		col := sanitizeColumn(idx)
		qCol := quoteIdent(col)
		indexName := entityIndexName(entityType, idx)
		colInfo, ok := presentColumns[col]
		if !ok {
			alterSQL := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", qTable, qCol)
			if _, err := tx.ExecContext(ctx, alterSQL); err != nil {
				return fmt.Errorf("add index column %s.%s: %w", entityType, idx, err)
			}
			backfillSQL := fmt.Sprintf("UPDATE %s SET %s = json_extract(data, ?)", qTable, qCol)
			if _, err := tx.ExecContext(ctx, backfillSQL, jsonPath(idx)); err != nil {
				return fmt.Errorf("backfill index column %s.%s: %w", entityType, idx, err)
			}
			presentColumns[col] = tableColumn{declaredType: ""}
		} else if columnHasTextAffinity(colInfo.declaredType) {
			// Older schema-manager versions declared indexed projections as TEXT.
			// That coerced JSON numbers to text during backfill/insert and made a
			// natural float64 filter argument miss rows that the non-indexed
			// json_extract fallback would match numerically. EnsureEntity is the
			// lazy migration point, so convert those columns in-place before
			// recreating the index. ALTER TABLE DROP COLUMN requires SQLite
			// >= 3.35.0; the vendored modernc.org/sqlite driver bundles a far
			// newer engine (3.51.x), so this path is always available here.
			dropIndexSQL := fmt.Sprintf("DROP INDEX IF EXISTS %s", quoteIdent(indexName))
			if _, err := tx.ExecContext(ctx, dropIndexSQL); err != nil {
				return fmt.Errorf("drop old index %s.%s: %w", entityType, idx, err)
			}
			dropColumnSQL := fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s", qTable, qCol)
			if _, err := tx.ExecContext(ctx, dropColumnSQL); err != nil {
				return fmt.Errorf("drop text-affinity index column %s.%s: %w", entityType, idx, err)
			}
			addColumnSQL := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", qTable, qCol)
			if _, err := tx.ExecContext(ctx, addColumnSQL); err != nil {
				return fmt.Errorf("add no-affinity index column %s.%s: %w", entityType, idx, err)
			}
			backfillSQL := fmt.Sprintf("UPDATE %s SET %s = json_extract(data, ?)", qTable, qCol)
			if _, err := tx.ExecContext(ctx, backfillSQL, jsonPath(idx)); err != nil {
				return fmt.Errorf("backfill migrated index column %s.%s: %w", entityType, idx, err)
			}
			presentColumns[col] = tableColumn{declaredType: ""}
		}

		idxSQL := fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s(%s)", quoteIdent(indexName), qTable, qCol)
		if _, err := tx.ExecContext(ctx, idxSQL); err != nil {
			return fmt.Errorf("create index %s.%s: %w", entityType, idx, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit ensure entity %q: %w", entityType, err)
	}

	s.mu.Lock()
	s.indexes[entityType] = append([]string(nil), indexes...)
	s.mu.Unlock()

	return nil
}

func (s *EntityStore) indexFields(entityType string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.indexes[entityType]...)
}

// CreateEntity inserts a new entity and returns its generated ID.
//
// IDs are generated via model.GenerateID() (random 16-char hex), matching
// every other sqlite store in this package. The previous time.Now().UnixNano()
// scheme was collision-prone under concurrency (two CreateEntity calls within
// the same nanosecond would clash) and inconsistent with the rest of the store.
// No data migration is required: the id column is opaque TEXT, so any existing
// UnixNano-keyed rows remain valid and addressable — only the format of newly
// generated IDs changes (forward-only).
func (s *EntityStore) CreateEntity(ctx context.Context, entityType string, data map[string]any) (string, error) {
	id, err := model.GenerateID()
	if err != nil {
		return "", fmt.Errorf("generate entity id: %w", err)
	}
	data["id"] = id
	now := formatTime(time.Now())

	dataJSON, err := json.Marshal(data)
	if err != nil {
		return "", fmt.Errorf("marshal entity data: %w", err)
	}

	columns := []string{quoteIdent("id"), quoteIdent("data"), quoteIdent("created_at"), quoteIdent("updated_at")}
	placeholders := []string{"?", "?", "?", "?"}
	args := []any{id, string(dataJSON), now, now}
	for _, field := range s.indexFields(entityType) {
		columns = append(columns, quoteIdent(sanitizeColumn(field)))
		placeholders = append(placeholders, "json_extract(?, ?)")
		args = append(args, string(dataJSON), jsonPath(field))
	}

	insertSQL := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		quoteIdent(sanitizeTable(entityType)), strings.Join(columns, ", "), strings.Join(placeholders, ", "))

	if _, err := s.db.ExecContext(ctx, insertSQL, args...); err != nil {
		return "", fmt.Errorf("create entity %q: %w", entityType, err)
	}
	s.exp.maybeExport(entityType, id, entityExportPayload(data, id, now, now))

	return id, nil
}

// GetEntity retrieves an entity by type and ID.
func (s *EntityStore) GetEntity(ctx context.Context, entityType string, id string) (map[string]any, error) {
	query := fmt.Sprintf("SELECT %s, %s, %s FROM %s WHERE %s = ?",
		quoteIdent("data"), quoteIdent("created_at"), quoteIdent("updated_at"), quoteIdent(sanitizeTable(entityType)), quoteIdent("id"))

	var dataJSON string
	var createdAt, updatedAt string
	if err := s.db.QueryRowContext(ctx, query, id).Scan(&dataJSON, &createdAt, &updatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, model.ErrNotFound
		}
		return nil, fmt.Errorf("get entity %q/%s: %w", entityType, id, err)
	}

	var result map[string]any
	if err := json.Unmarshal([]byte(dataJSON), &result); err != nil {
		return nil, fmt.Errorf("unmarshal entity data: %w", err)
	}
	result["id"] = id
	result["created_at"] = createdAt
	result["updated_at"] = updatedAt
	return result, nil
}

// ListEntities returns entities matching the filter, routing base/indexed fields to columns and other fields to JSON.
func (s *EntityStore) ListEntities(ctx context.Context, entityType string, filter storage.EntityFilter) ([]map[string]any, error) {
	query := fmt.Sprintf("SELECT %s, %s, %s, %s FROM %s",
		quoteIdent("id"), quoteIdent("data"), quoteIdent("created_at"), quoteIdent("updated_at"), quoteIdent(sanitizeTable(entityType)))
	whereSQL, args := s.entityFilterWhere(entityType, filter.Fields)
	var conditions []string
	if whereSQL != "" {
		conditions = append(conditions, whereSQL)
	}

	var orderBy string
	if filter.SortBy != "" {
		dir := "ASC"
		if filter.SortDesc {
			dir = "DESC"
		}
		// id (immutable primary key) breaks sort-key ties so paginated
		// pages stay stable; direction matches the primary sort direction.
		orderBy = fmt.Sprintf(" ORDER BY %s %s, %s %s", s.fieldExpr(entityType, filter.SortBy, &args), dir, quoteIdent("id"), dir)
	} else {
		// id (immutable primary key) breaks created_at ties so paginated
		// pages stay stable; direction matches created_at DESC.
		orderBy = fmt.Sprintf(" ORDER BY %s DESC, %s DESC", quoteIdent("created_at"), quoteIdent("id"))
	}

	return finishListOrdered(ctx, s.db, query, conditions, args, orderBy,
		filter.Limit, filter.Offset,
		listLabels{singular: "entity", plural: fmt.Sprintf("entities %q", entityType)},
		func(row scanner) (map[string]any, error) {
			var idVal, dataJSON string
			var createdAt, updatedAt string
			if err := row.Scan(&idVal, &dataJSON, &createdAt, &updatedAt); err != nil {
				return nil, err
			}
			var item map[string]any
			if err := json.Unmarshal([]byte(dataJSON), &item); err != nil {
				return nil, fmt.Errorf("unmarshal entity: %w", err)
			}
			item["id"] = idVal
			item["created_at"] = createdAt
			item["updated_at"] = updatedAt
			return item, nil
		})
}

func (s *EntityStore) entityFilterWhere(entityType string, fields map[string]any) (string, []any) {
	keys := make([]string, 0, len(fields))
	for field := range fields {
		keys = append(keys, field)
	}
	sort.Strings(keys)

	conditions := make([]string, 0, len(keys))
	var args []any
	for _, field := range keys {
		conditions = append(conditions, s.fieldExpr(entityType, field, &args)+" = ?")
		args = append(args, fields[field])
	}
	return strings.Join(conditions, " AND "), args
}

// UpdateEntity performs a read-modify-write inside one transaction: it SELECTs
// the current data, merges the caller's partial fields, then UPDATEs the row.
//
// This read-modify-write is safe from lost updates only because the shared
// *sql.DB is configured with SetMaxOpenConns(1); see New in sqlite.go. A
// *sql.Tx owns the single pooled connection until commit or rollback, so with
// exactly one connection every UpdateEntity transaction is fully serialized. A
// concurrent caller's BeginTx blocks until this transaction commits.
//
// This transaction uses SQLite's default DEFERRED mode: the SELECT acquires a
// read lock, and the UPDATE upgrades it to a write lock. If the pool were ever
// allowed more than one open connection, two read-then-write transactions could
// collide on that lock upgrade and fail with SQLITE_BUSY. This method has no
// retry loop, so relaxing the single-connection invariant requires switching to
// BEGIN IMMEDIATE to acquire the write lock upfront, or optimistic concurrency
// using compare-and-swap on updated_at with a whole-transaction retry. The guard
// test TestEntityStore_UpdateEntity_SerializedByMaxOpenConns pins this
// invariant.
func (s *EntityStore) UpdateEntity(ctx context.Context, entityType string, id string, data map[string]any) error {
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return fmt.Errorf("begin update entity %q/%s: %w", entityType, id, err)
	}
	defer func() { _ = tx.Rollback() }()

	query := fmt.Sprintf("SELECT %s, %s FROM %s WHERE %s = ?",
		quoteIdent("data"), quoteIdent("created_at"), quoteIdent(sanitizeTable(entityType)), quoteIdent("id"))

	var currentJSON string
	var createdAt string
	if err := tx.QueryRowContext(ctx, query, id).Scan(&currentJSON, &createdAt); err != nil {
		if err == sql.ErrNoRows {
			return model.ErrNotFound
		}
		return fmt.Errorf("get entity %q/%s: %w", entityType, id, err)
	}

	var current map[string]any
	if err := json.Unmarshal([]byte(currentJSON), &current); err != nil {
		return fmt.Errorf("unmarshal entity data: %w", err)
	}
	for k, v := range data {
		current[k] = v
	}
	now := formatTime(time.Now())

	dataJSON, err := json.Marshal(current)
	if err != nil {
		return fmt.Errorf("marshal updated entity: %w", err)
	}

	setClauses := []string{quoteIdent("data") + " = ?", quoteIdent("updated_at") + " = ?"}
	args := []any{string(dataJSON), now}
	for _, field := range s.indexFields(entityType) {
		setClauses = append(setClauses, fmt.Sprintf("%s = json_extract(?, ?)", quoteIdent(sanitizeColumn(field))))
		args = append(args, string(dataJSON), jsonPath(field))
	}
	args = append(args, id)

	updateSQL := fmt.Sprintf("UPDATE %s SET %s WHERE %s = ?",
		quoteIdent(sanitizeTable(entityType)), strings.Join(setClauses, ", "), quoteIdent("id"))

	result, err := tx.ExecContext(ctx, updateSQL, args...)
	if err != nil {
		return fmt.Errorf("update entity %q/%s: %w", entityType, id, err)
	}
	// Historically this ignored RowsAffected errors, silently masking a
	// driver failure as ErrNotFound. requireRowsAffected surfaces the
	// driver error; zero rows still maps to the bare ErrNotFound sentinel.
	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for entity %q/%s", entityType, id),
		model.ErrNotFound,
	); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update entity %q/%s: %w", entityType, id, err)
	}
	s.exp.maybeExport(entityType, id, entityExportPayload(current, id, createdAt, now))
	return nil
}

// DeleteEntity removes an entity by type and ID.
func (s *EntityStore) DeleteEntity(ctx context.Context, entityType string, id string) error {
	deleteSQL := fmt.Sprintf("DELETE FROM %s WHERE %s = ?", quoteIdent(sanitizeTable(entityType)), quoteIdent("id"))

	result, err := s.db.ExecContext(ctx, deleteSQL, id)
	if err != nil {
		return fmt.Errorf("delete entity %q/%s: %w", entityType, id, err)
	}
	// Historically this ignored RowsAffected errors, silently masking a
	// driver failure as ErrNotFound. requireRowsAffected surfaces the
	// driver error; zero rows still maps to the bare ErrNotFound sentinel.
	if err := requireRowsAffected(result,
		fmt.Sprintf("checking rows affected for entity %q/%s", entityType, id),
		model.ErrNotFound,
	); err != nil {
		return err
	}
	s.exp.maybeExport(entityType, id, genericMirror(nil))
	return nil
}

// sanitizeTable injectively encodes an entity type as a safe SQL table name.
func sanitizeTable(name string) string {
	return "entity_" + encodeIdent(name)
}

func encodeIdent(name string) string {
	const hexdigits = "0123456789abcdef"
	var sb strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('_')
			sb.WriteByte(hexdigits[c>>4])
			sb.WriteByte(hexdigits[c&0x0f])
		}
	}
	return sb.String()
}

// sanitizeColumn injectively encodes a field name as a safe SQL column name.
func sanitizeColumn(name string) string {
	return encodeIdent(name)
}

// entityIndexName uses an unambiguous "__" separator: encodeIdent output never
// contains two consecutive underscores, so the component join is injective.
func entityIndexName(entityType, field string) string {
	return "idx_" + sanitizeTable(entityType) + "__" + sanitizeColumn(field)
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func jsonPath(field string) string {
	var sb strings.Builder
	sb.WriteString(`$."`)
	for _, r := range field {
		switch {
		case r == '\\':
			sb.WriteString(`\\`)
		case r == '"':
			sb.WriteString(`\"`)
		case r < 0x20:
			_, _ = fmt.Fprintf(&sb, `\u%04x`, r)
		default:
			sb.WriteRune(r)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

func entityExportPayload(data map[string]any, id, createdAt, updatedAt string) genericMirror {
	payload := make(genericMirror, len(data)+3)
	for k, v := range data {
		payload[k] = v
	}
	payload["id"] = id
	if createdAt != "" {
		payload["created_at"] = createdAt
	}
	payload["updated_at"] = updatedAt
	return payload
}

func (s *EntityStore) fieldExpr(entityType, field string, args *[]any) string {
	if field == "id" || field == "created_at" || field == "updated_at" {
		return quoteIdent(field)
	}
	for _, indexed := range s.indexFields(entityType) {
		if indexed == field {
			return quoteIdent(sanitizeColumn(field))
		}
	}
	*args = append(*args, jsonPath(field))
	return "json_extract(data, ?)"
}

func validateEntityIndexes(entityType string, indexes []string) error {
	reserved := map[string]bool{
		"id":         true,
		"data":       true,
		"created_at": true,
		"updated_at": true,
	}
	seen := make(map[string]string, len(indexes))
	for _, idx := range indexes {
		col := sanitizeColumn(idx)
		if reserved[col] {
			return fmt.Errorf("ensure entity %q: index field %q collides with reserved column", entityType, idx)
		}
		if prev, ok := seen[col]; ok {
			return fmt.Errorf("ensure entity %q: index fields %q and %q collide as column %q", entityType, prev, idx, col)
		}
		seen[col] = idx
	}
	return nil
}

type tableColumn struct {
	declaredType string
}

func tableColumns(ctx context.Context, tx *sql.Tx, qTable string) (map[string]tableColumn, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", qTable))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	columns := make(map[string]tableColumn)
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		columns[name] = tableColumn{declaredType: typ}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return columns, nil
}

func columnHasTextAffinity(declaredType string) bool {
	typ := strings.ToUpper(declaredType)
	return strings.Contains(typ, "CHAR") ||
		strings.Contains(typ, "CLOB") ||
		strings.Contains(typ, "TEXT")
}
