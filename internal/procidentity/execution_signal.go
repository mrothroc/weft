package procidentity

import (
	"context"
	"encoding/binary"
	"errors"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

type identitySignalOps struct {
	open  func(int) (int, error)
	read  func(context.Context, int) (execproc.ProcessIdentity, error)
	send  func(int) error
	close func(int) error
}

// signalWithHandle opens before reading birth, so an exit/reuse after validation
// cannot redirect the subsequent signal. The native handle is always closed.
func signalWithHandle(ctx context.Context, id execproc.ProcessIdentity, ops identitySignalOps) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := ops.open(id.PID)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, ops.close(fd)) }()
	current, err := ops.read(ctx, id.PID)
	if err != nil {
		return err
	}
	if current.PID != id.PID || current.Birth != id.Birth || current.Birth == "" {
		return &ReadError{PID: id.PID, Op: "signal birth mismatch", Err: ErrProcessUnverifiable}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return ops.send(fd)
}

// signalWithAuditToken reads birth and version from one combined kernel row.
// Only the version bound to the requested birth may reach the signal syscall.
func signalWithAuditToken(ctx context.Context, id execproc.ProcessIdentity, read func(int) ([]byte, error), send func(*[8]uint32) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	row, err := read(id.PID)
	if err != nil {
		return err
	}
	if len(row) != 192 {
		return &ReadError{PID: id.PID, Op: "signal combined identity size", Err: ErrProcessUnverifiable}
	}
	order := binary.LittleEndian
	pid := order.Uint32(row[12:16])
	sec, usec := order.Uint64(row[120:128]), order.Uint64(row[128:136])
	version := order.Uint32(row[168:172])
	if int64(pid) != int64(id.PID) || sec == 0 || sec > uint64(1<<63-1) || usec >= 1_000_000 || version == 0 || timefmt.Format(time.Unix(int64(sec), int64(usec)*1000)) != id.Birth {
		return &ReadError{PID: id.PID, Op: "signal combined identity mismatch", Err: ErrProcessUnverifiable}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	token := [8]uint32{5: pid, 7: version}
	return send(&token)
}
