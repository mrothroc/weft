package sqliteguard

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	sqlite "modernc.org/sqlite"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/storepaths"
)

// Snapshot exports an owner's fixed table selection from one read-only snapshot.
// Table names originate in owner code, never transport payloads. SourcePath is
// required when the caller already holds this owner's only writer connection.
// A destination is exclusively created; the native backup includes WAL pages.
func (o *Owner) Snapshot(ctx context.Context, tables []string, target string) (out struct {
	Tables      []struct{ Rows [][]any }
	Fingerprint string
}, err error) {
	// Bound administrative owners publish only through their live session.
	// Legacy callers retain their existing unbound source-export port.
	if target != "" && o.config.SourcePath != "" {
		return out, ErrConflict
	}
	return o.snapshot(ctx, tables, func(conn *sql.Conn) error {
		if target == "" {
			return nil
		}
		return backupSnapshot(ctx, conn, target)
	})
}
func (o *Owner) snapshot(ctx context.Context, tables []string, publish func(*sql.Conn) error) (out struct {
	Tables      []struct{ Rows [][]any }
	Fingerprint string
}, err error) {
	source := o.config.SourcePath
	if source == "" {
		var seq int
		var name string
		if err = o.db.QueryRowContext(OwnerReadContext(ctx), "PRAGMA database_list").Scan(&seq, &name, &source); err != nil {
			return out, err
		}
	}
	if !filepath.IsAbs(source) || len(tables) == 0 {
		return out, ErrConflict
	}
	sourceDB, err := sql.Open("sqlite", sqliteuri.File(source, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, sourceDB.Close()) }()
	conn, err := sourceDB.Conn(ctx)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err = conn.ExecContext(ctx, "BEGIN"); err != nil {
		return out, err
	}
	defer func() { _, e := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err = errors.Join(err, e) }()
	captured, err := CaptureSourceOn(ctx, conn, tables)
	if err != nil {
		return out, err
	}
	out.Fingerprint = captured.Fingerprint
	for _, table := range captured.Tables {
		out.Tables = append(out.Tables, struct{ Rows [][]any }{table.Rows})
	}
	if publish != nil {
		err = publish(conn)
	}
	return out, err
}

// SourceTable retains raw native values and their schema; it is not a wire selector.
type SourceTable struct {
	Table, Schema string
	Columns       []string
	Rows          [][]any
}
type sourceDefinition struct {
	Table, Schema string
	Columns       []string
}
type SourceCapture struct {
	Tables                    []SourceTable
	Fingerprint, SchemaDigest string
}

// CaptureSourceOn reuses Snapshot's capture on the owner's borrowed transaction.
// Only storage owners choose the fixed table list. It accepts no SQL and opens,
// commits, repairs or backs up nothing. Close all cursors before the next query.
func CaptureSourceOn(ctx context.Context, conn *sql.Conn, tables []string) (out SourceCapture, err error) {
	if len(tables) == 0 {
		return out, ErrConflict
	}
	var evidence []SourceTable
	var definitions []sourceDefinition
	seen := map[string]bool{}
	for _, table := range tables {
		if !identifier(table) || seen[table] {
			return out, ErrConflict
		}
		seen[table] = true
		schema, columns, e := snapshotColumns(ctx, conn, table)
		if e != nil {
			return out, e
		}
		rows, e := conn.QueryContext(ctx, "SELECT "+strings.Join(columns, ",")+" FROM "+table+" ORDER BY rowid")
		if e != nil {
			return out, e
		}
		values, e := snapshotRows(rows)
		if e != nil {
			return out, e
		}
		evidence = append(evidence, SourceTable{table, schema, columns, values})
		definitions = append(definitions, sourceDefinition{table, schema, columns})
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return out, err
	}
	sum := sha256.Sum256(raw)
	out.Fingerprint = hex.EncodeToString(sum[:])
	out.Tables = evidence
	encoded, err := json.Marshal(definitions)
	if err != nil {
		return out, err
	}
	out.SchemaDigest = public.MaintenanceBytesDigest(encoded)
	return out, nil

}

func snapshotColumns(ctx context.Context, c ownerQuery, table string) (schema string, columns []string, err error) {
	schemaRows, e := c.QueryContext(ctx, "SELECT type,name,sql FROM sqlite_master WHERE tbl_name=? ORDER BY type,name", table)
	if e != nil {
		return schema, nil, e
	}
	definitions, e := snapshotRows(schemaRows)
	if e != nil {
		return schema, nil, e
	}
	if len(definitions) == 0 {
		return schema, nil, sql.ErrNoRows
	}
	encoded, e := json.Marshal(definitions)
	if e != nil {
		return schema, nil, e
	}
	schema = string(encoded)
	rows, err := c.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return schema, nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var ordinal, notnull, key int
		var name, kind string
		var defaultValue any
		if err = rows.Scan(&ordinal, &name, &kind, &notnull, &defaultValue, &key); err != nil {
			return schema, nil, err
		}
		// Names are returned by SQLite's schema, then quoted as identifiers.
		columns = append(columns, `"`+strings.ReplaceAll(name, `"`, `""`)+`"`)
	}
	return schema, columns, rows.Err()
}
func snapshotRows(rows *sql.Rows) (out [][]any, err error) {
	defer func() { err = errors.Join(err, rows.Close()) }()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out = [][]any{}
	for rows.Next() {
		row := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range row {
			dest[i] = &row[i]
		}
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		for i, v := range row {
			if b, ok := v.([]byte); ok {
				row[i] = append([]byte{}, b...)
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
func backupSnapshot(ctx context.Context, conn *sql.Conn, target string) (err error) {
	if !filepath.IsAbs(target) || filepath.Clean(target) != target {
		return ErrConflict
	}
	checked, err := storepaths.RefuseProtectedDestination(target, nil, nil)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, checked.Close()) }()
	if !checked.Fresh() {
		return ErrConflict
	}
	return backupSnapshotInRoot(ctx, conn, checked.Root, checked.Name, checked.VerifyPath)
}

func backupSnapshotInRoot(ctx context.Context, conn *sql.Conn, root *os.Root, name string, verify func() error) (err error) {
	// The SQLite driver opens its own destination connection. Keep that open
	// inside an owner-derived private staging directory, never at a supplied leaf.
	// Ordinary output owners refuse this reserved staging shape.
	stage := filepath.Join(filepath.Dir(name), ".store-backup-"+rand.Text())
	if err = root.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Remove(stage)) }()
	stageFile := filepath.Join(stage, "snapshot")
	file, err := root.OpenFile(stageFile, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close(), root.Remove(stageFile)) }()
	target := filepath.Join(root.Name(), stageFile)
	err = conn.Raw(func(raw any) error {
		native, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return fmt.Errorf("source driver does not support consistent backup")
		}
		backup, e := native.NewBackup(sqliteuri.File(target, "mode=rw"))
		if e != nil {
			return e
		}
		for {
			if e = ctx.Err(); e != nil {
				return errors.Join(e, backup.Finish())
			}
			more, e := backup.Step(128)
			if e != nil {
				return errors.Join(e, backup.Finish())
			}
			if !more {
				return backup.Finish()
			}
		}
	})
	if err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = verify(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	directory, err := root.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	linked := false
	defer func() {
		err = errors.Join(err, directory.Close())
		if err == nil || !linked {
			return
		}
		// Keep the staged inode pinned until cleanup has compared it with
		// the published name. A failed link or a changed destination is
		// never permission to remove the occupant.
		staged, stagedErr := file.Stat()
		final, finalErr := root.Lstat(name)
		switch {
		case errors.Is(finalErr, os.ErrNotExist):
			return
		case stagedErr != nil || finalErr != nil:
			err = errors.Join(err, stagedErr, finalErr)
		case !os.SameFile(staged, final):
			err = errors.Join(err, fmt.Errorf("backup destination changed during publication: %q", name))
		default:
			err = errors.Join(err, root.Remove(name))
		}
	}()
	if err = root.Link(stageFile, name); err != nil {
		return err
	}
	linked = true
	if syncFault, ok := ctx.Value(snapshotDirectorySyncKey{}).(func(string) error); ok {
		return syncFault(filepath.Join(root.Name(), name))
	}
	return directory.Sync()
}

// WithSourceFileEffect borrows the existing native reservation for a bounded
// filesystem tail. check belongs to the store owner; this grants no SQL effect.
func WithSourceFileEffect(ctx context.Context, db *sql.DB, check func(context.Context, *sql.Conn) error, effect func() error) (err error) {
	if check == nil || effect == nil {
		return ErrConflict
	}
	reservation, err := NewOwner(db, Config{}).Reserve(ctx)
	if err != nil {
		var contended *ReservationContentionError
		if errors.As(err, &contended) {
			// Reserve already proved contention; the probe would re-take the lock.
			return err
		}
		if ctx.Err() != nil && reservationHeld(ctx, db) {
			return &ReservationContentionError{Err: err}
		}
		return err
	}
	defer func() { err = errors.Join(err, reservation.Close()) }()
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = check(ctx, reservation.connection); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return effect()
}

// WithSourceModeEffect keeps SQLite's exclusive file reservation across the
// autocommit mode change. A SQL transaction alone cannot change journal mode.
// The native connection is discarded before release, including on refusal.
func WithSourceModeEffect(ctx context.Context, db *sql.DB, check func(context.Context, *sql.Conn) error, effect func(*sql.Conn) error) error {
	return withSourceModeEffect(ctx, db, check, effect, false)
}

// WithSourceWAL publishes WAL only under the owner's native reservation. A
// concurrent publisher may have already selected WAL; in that case an ordinary
// writer reservation validates the owner without excluding its open readers.
// The caller bounds contention retries with its context.
func WithSourceWAL(ctx context.Context, db *sql.DB, check func(context.Context, *sql.Conn) error) error {
	return withSourceModeEffect(ctx, db, check, func(c *sql.Conn) error { _, err := c.ExecContext(ctx, "PRAGMA journal_mode=WAL"); return err }, true)
}

func withSourceModeEffect(ctx context.Context, db *sql.DB, check func(context.Context, *sql.Conn) error, effect func(*sql.Conn) error, wal bool) error {
	if check == nil || effect == nil {
		return ErrConflict
	}
	// Lock upgrades may bypass busy_timeout. Reacquire the reservation and check
	// the owner on every attempt; only SQLite contention is retryable. The caller
	// bounds total time, as for the original autocommit WAL switch.
	newTimer := time.NewTimer
	const delay = 10 * time.Millisecond
	contended := false
	expired := func(err error) error {
		err = errors.Join(ctx.Err(), err)
		if contended {
			return &ReservationContentionError{Err: err}
		}
		return err
	}
	for {
		refused := false
		err := withSourceModeAttempt(ctx, db, func(ctx context.Context, c *sql.Conn) error {
			e := check(ctx, c)
			var contention *ownerReadContention
			var refusal *MaintenanceError
			refused = e != nil && (!errors.As(e, &contention) || errors.As(e, &refusal))
			return e
		}, effect, wal)
		if err == nil {
			return nil
		}
		if refused {
			return err
		}
		contended = contended || IsContention(err)
		if ctx.Err() != nil {
			return expired(err)
		}
		if !IsContention(err) {
			return err
		}
		if wal {
			if source := execproc.TimeoutSourceFromContext(ctx, "sqlite-wal-retry"); source != nil {
				select {
				case <-ctx.Done():
					return expired(err)
				case <-source(delay):
					continue
				}
			}
		}
		timer := newTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return expired(err)
		case <-timer.C:
		}
	}
}

func withSourceModeAttempt(ctx context.Context, db *sql.DB, check func(context.Context, *sql.Conn) error, effect func(*sql.Conn) error, wal bool) (err error) {
	if check == nil || effect == nil {
		return ErrConflict
	}
	conn, err := db.Conn(OwnerReadContext(ctx))
	if err != nil {
		return err
	}
	// Only an exclusive-mode connection needs discarding. A no-op WAL check
	// keeps the pooled connection and restores its caller-owned busy handler.
	var busyTimeout int
	if err = conn.QueryRowContext(OwnerReadContext(ctx), "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		return errors.Join(err, conn.Close())
	}
	discard := false
	defer func() {
		if !discard {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, e := conn.ExecContext(cleanup, fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeout))
			err = errors.Join(err, e)
			discard = e != nil
		}
		if discard {
			// Conn.Raw(ErrBadConn) closes the Conn and releases its slot via database/sql.closemuRUnlockCondReleaseConn.
			e := conn.Raw(func(any) error { return driver.ErrBadConn })
			if !errors.Is(e, driver.ErrBadConn) {
				err = errors.Join(err, e)
			}
		} else {
			err = errors.Join(err, conn.Close())
		}
	}()
	active := false
	defer func() {
		if active {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, e := conn.ExecContext(cleanup, "ROLLBACK")
			err = errors.Join(err, e)
		}
	}()
	// Retry contention outside SQLite's busy handler so a competing publisher's
	// WAL mode is re-observed before waiting for another exclusive reservation.
	if _, err = conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		return err
	}
	if wal {
		var mode string
		if err = conn.QueryRowContext(OwnerReadContext(ctx), "PRAGMA journal_mode").Scan(&mode); err != nil {
			return err
		}
		if mode == "wal" || mode == "memory" {
			if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
				return err
			}
			active = true
			if err = check(ctx, conn); err != nil {
				return err
			}
			if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
				return err
			}
			active = false
			return nil
		}
	}
	discard = true
	if _, err = conn.ExecContext(ctx, "PRAGMA locking_mode=EXCLUSIVE"); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		return err
	}
	active = true
	if err = check(ctx, conn); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	active = false
	return effect(conn)
}

// CheckSourceLegacyOn is the shared deny-only metadata check, on the caller's
// native reservation. Only an owner that has already verified its uninstalled
// bootstrap layout may allow absent control metadata.
func CheckSourceLegacyOn(ctx context.Context, conn *sql.Conn, control string, bootstrap bool) error {
	if !identifier(control) {
		return ErrConflict
	}
	var present int
	if err := conn.QueryRowContext(OwnerReadContext(ctx), `SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, control).Scan(&present); err != nil {
		if IsContention(err) {
			return &ownerReadContention{err}
		}
		return err
	}
	if present == 0 && bootstrap {
		return nil
	}
	state, err := NewOwner(nil, Config{Control: control}).StateOn(ctx, conn)
	if errors.Is(err, sql.ErrNoRows) && bootstrap {
		return nil
	}
	if err != nil {
		return ownerReadError(err, "state_unavailable")
	}
	if state.Phase != "legacy" {
		id := state.Plan.ID
		if state.Plan.Maintenance != nil {
			id = state.Plan.Maintenance.Session.SessionID
		}
		return &MaintenanceError{Reason: "writer_blocked", SessionID: id}
	}
	return nil
}

// SnapshotArtifact is immutable native evidence retained with its original
// receipt. It is not an arbitrary output destination or an effect permit.
type SnapshotArtifact struct{ Path, Fingerprint, Digest, Identity string }

// SnapshotArtifact retains the native writer-time session fence through capture
// and publication. Its directory and artifact identity derive only from the
// owner source, frozen session and operation; a stale session creates nothing.
// The receipt commits on that same writer. Replays return the original artifact.
func (p *Session) SnapshotArtifact(ctx context.Context, tables []string, operation string) (out SnapshotArtifact, err error) {
	if operation == "" || !filepath.IsAbs(p.owner.config.SourcePath) || p.owner.config.Receipts == "" || len(tables) == 0 {
		return out, ErrConflict
	}
	seen := map[string]bool{}
	for _, table := range tables {
		if !identifier(table) || seen[table] {
			return out, ErrConflict
		}
		seen[table] = true
	}
	var state State
	state, err = p.State(ctx)
	if err != nil {
		return out, err
	}
	err = p.with(ctx, func(c *sql.Conn, _ State) error {
		out, err = p.owner.SnapshotArtifactOn(ctx, c, state, tables, operation)
		return err
	})
	return out, err
}

// SnapshotArtifactOn is for a native owner's closed callback on its borrowed
// writer. It opens no second writer or root service. The enclosing owner keeps
// that writer through the receipt commit; expected is its validated session CAS.
func (o *Owner) SnapshotArtifactOn(ctx context.Context, c *sql.Conn, expected State, tables []string, operation string) (out SnapshotArtifact, err error) {
	state, err := o.read(OwnerReadContext(ctx), c)
	if err != nil {
		return out, err
	}
	if !reflect.DeepEqual(state, expected) || state.Plan.Maintenance == nil || (state.Phase != "maintenance" && state.Phase != "staging" && state.Phase != "ready") {
		return out, ErrConflict
	}
	if o.config.Verify != nil {
		if err = o.config.Verify(ctx, c, state.Plan); err != nil {
			return out, err
		}
	}
	if _, err = o.sessionHeads(OwnerReadContext(ctx), c, state); err != nil {
		return out, err
	}
	p := &Session{owner: o, plan: expected.Plan, epoch: expected.Epoch}
	if operation == "" || !filepath.IsAbs(p.owner.config.SourcePath) || p.owner.config.Receipts == "" || len(tables) == 0 {
		return out, ErrConflict
	}
	seen := map[string]bool{}
	for _, table := range tables {
		if !identifier(table) || seen[table] {
			return out, ErrConflict
		}
		seen[table] = true
	}
	raw, err := json.Marshal(struct {
		Plan      Plan
		Operation string
		Tables    []string
	}{p.plan, operation, tables})
	if err != nil {
		return out, err
	}
	key := public.MaintenanceBytesDigest(raw)
	step := "maintenance:artifact:" + public.MaintenanceBytesDigest([]byte(operation))
	err = func() error {
		var original []byte
		var digest, kind, target string
		var receiptEpoch int64
		e := c.QueryRowContext(OwnerReadContext(ctx), "SELECT epoch,kind,target_id,command_digest,original FROM "+p.owner.config.Receipts+" WHERE migration_id=? AND step_id=?", p.plan.ID, step).Scan(&receiptEpoch, &kind, &target, &digest, &original)
		if e == nil {
			if receiptEpoch <= 0 || receiptEpoch > p.epoch || kind != "inventory" || target != p.plan.ID || digest != key || json.Unmarshal(original, &out) != nil {
				return ErrConflict
			}
			return verifyArtifact(out)
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		directory := filepath.Join(filepath.Dir(p.owner.config.SourcePath), "maintenance", key)
		if e = runtimepath.EnsurePrivateDirectory(directory); e != nil {
			return e
		}
		root, e := os.OpenRoot(directory)
		if e != nil {
			return e
		}
		defer func() { _ = root.Close() }()
		out.Path = filepath.Join(directory, "snapshot")
		capture, e := p.owner.snapshot(ctx, tables, func(source *sql.Conn) error {
			if _, e := root.Lstat("snapshot"); e == nil {
				return nil
			} else if !errors.Is(e, os.ErrNotExist) {
				return e
			}
			return backupSnapshotInRoot(ctx, source, root, "snapshot", func() error {
				_, e := root.Lstat("snapshot")
				if errors.Is(e, os.ErrNotExist) {
					return nil
				}
				return ErrConflict
			})
		})
		if e != nil {
			return e
		}
		out.Fingerprint = capture.Fingerprint
		// An orphan from a crash before the receipt commit may be adopted only
		// after verifying its complete selected source capture, including schema.
		copyDB, e := sql.Open("sqlite", sqliteuri.File(out.Path, "mode=ro&_pragma=query_only(1)"))
		if e != nil {
			return e
		}
		copyConn, e := copyDB.Conn(ctx)
		if e != nil {
			return errors.Join(e, copyDB.Close())
		}
		captured, e := CaptureSourceOn(ctx, copyConn, tables)
		e = errors.Join(e, copyConn.Close(), copyDB.Close())
		if e != nil {
			return e
		}
		if captured.Fingerprint != out.Fingerprint {
			return ErrConflict
		}
		out.Digest, out.Identity, e = artifactEvidence(out.Path)
		if e != nil {
			return e
		}
		original, e = json.Marshal(out)
		if e != nil {
			return e
		}
		_, e = c.ExecContext(ctx, "INSERT INTO "+p.owner.config.Receipts+"(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)", p.plan.ID, step, p.epoch, "inventory", p.plan.ID, key, original)
		return e
	}()
	return out, err
}
func verifyArtifact(a SnapshotArtifact) error {
	digest, identity, err := artifactEvidence(a.Path)
	if err != nil {
		return err
	}
	if digest != a.Digest || identity != a.Identity {
		return ErrConflict
	}
	return nil
}
func artifactEvidence(path string) (digest, identity string, err error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", ErrConflict
	}
	file, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return "", "", ErrConflict
	}
	sum := sha256.New()
	if _, err = io.Copy(sum, file); err != nil {
		return "", "", err
	}
	identity, err = FileIdentity(path)
	if err != nil {
		return "", "", err
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, current) {
		return "", "", ErrConflict
	}
	return hex.EncodeToString(sum.Sum(nil)), identity, nil
}
