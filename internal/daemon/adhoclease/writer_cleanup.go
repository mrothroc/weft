package adhoclease

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
)

// rollbackIssuerTransaction runs before the caller releases its pinned
// connection. Closing a sql.Conn ordinarily returns it to the pool.
func rollbackIssuerTransaction(ctx context.Context, conn *sql.Conn, operationErr *error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := conn.ExecContext(cleanup, "ROLLBACK")
	if err == nil || sqliteguard.IsNoActiveTransaction(err) {
		return
	}
	discardErr := conn.Raw(func(any) error { return driver.ErrBadConn })
	if errors.Is(discardErr, driver.ErrBadConn) || errors.Is(discardErr, sql.ErrConnDone) {
		discardErr = nil
	}
	*operationErr = errors.Join(*operationErr, fmt.Errorf("rollback ad hoc issuer transaction: %w", err), discardErr)
}

func closeIssuerWriter(conn *sql.Conn) error {
	err := conn.Close()
	if errors.Is(err, sql.ErrConnDone) {
		return nil // Rollback cleanup already discarded the connection.
	}
	return err
}
