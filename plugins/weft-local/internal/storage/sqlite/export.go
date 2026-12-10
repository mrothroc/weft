package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// exportEntity writes the given entity as indented JSON to
// <root>/.weft/<entityType>/<id>.json.
func exportEntity(root, entityType, id string, v any) error {
	// Resolve only the owner's fixed mirror path, and pin its directory before
	// opening. A mirror alias must never become an alternate store writer.
	path := filepath.Join(root, ".weft", entityType, id+".json")
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Close() }()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err = checked.Root.MkdirAll(filepath.Dir(checked.Name), 0755); err != nil {
		return err
	}
	flags := os.O_RDWR
	if checked.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := checked.Root.OpenFile(checked.Name, flags, 0644)
	if err != nil {
		return err
	}
	if err = checked.VerifyFile(file); err == nil {
		err = file.Truncate(0)
	}
	if err == nil {
		_, err = file.Write(data)
	}
	return errors.Join(err, file.Close())
}

// removeExportedEntity removes only the observed mirror directory entry. It
// never follows an alias or removes an unverified replacement.
func removeExportedEntity(root, entityType, id string) error {
	path := filepath.Join(root, ".weft", entityType, id+".json")
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Close() }()
	if checked.Fresh() {
		return nil
	}
	if err = checked.VerifyPath(); err != nil {
		return err
	}
	return checked.Root.Remove(checked.Name)
}

// A generic mirror lives in an encoded table even if it shares its entity name
// with a typed table. A nil generic payload represents a removal.
type genericMirror map[string]any

func publishMirror(ctx context.Context, conn *sql.Conn, root, entity, id string, value any) error {
	table := entity
	generic, isGeneric := value.(genericMirror)
	if isGeneric {
		table = sanitizeTable(entity)
	}
	if value == nil || (isGeneric && generic == nil) {
		var exists bool
		err := conn.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+quoteIdent(table)+" WHERE id = ?)", id).Scan(&exists)
		if err != nil || exists {
			return err
		}
		return removeExportedEntity(root, entity, id)
	}

	// Agents have mutable counters without an updated_at token. Read their
	// current projection through the reserved connection.
	if entity == "agents" && !isGeneric {
		current, err := getAgentByID(ctx, conn, id)
		if errors.Is(err, model.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return exportEntity(root, entity, id, current)
	}

	// Compare the captured revision under the same reservation that covers the
	// file effect. A superseded callback must leave the newer mirror alone.
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var revision struct {
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &revision); err != nil {
		return err
	}
	column, expected := "updated_at", revision.UpdatedAt
	if expected.IsZero() {
		column, expected = "created_at", revision.CreatedAt
	}
	var actual string
	err = conn.QueryRowContext(ctx, "SELECT "+column+" FROM "+quoteIdent(table)+" WHERE id = ?", id).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	actualRevision, err := timefmt.Parse(actual)
	if err != nil {
		return err
	}
	if !actualRevision.Equal(expected) {
		return nil
	}
	return exportEntity(root, entity, id, value)
}

func (t *txStore) exportSourcePath() (string, error) {
	var sequence int
	var name, path string
	err := t.tx.QueryRowContext(t.bodyCtx, `PRAGMA database_list`).Scan(&sequence, &name, &path)
	return path, err
}
func withCapturedExportEffect(db *sql.DB, path string, effect func(context.Context, *sql.Conn) error) (err error) {
	if db == nil {
		if path == "" {
			return &sqliteguard.MaintenanceError{Reason: "source_unavailable"}
		}
		db, err = sql.Open("sqlite", sqliteuri.File(path, "mode=rw&_pragma=busy_timeout(0)"))
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, db.Close()) }()
	}
	ctx := context.Background()
	var reserved *sql.Conn
	return sqliteguard.WithSourceFileEffect(ctx, db, func(ctx context.Context, c *sql.Conn) error {
		reserved = c
		return sqliteguard.CheckSourceLegacyOn(ctx, c, "decision_migration_control", false)
	}, func() error { return effect(ctx, reserved) })
}
