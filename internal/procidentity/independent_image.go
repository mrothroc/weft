package procidentity

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// ResolvePreExecImage reads the kernel's image path for a coherent pre-exec
// census row: the file the process runs, which fork inherits and only exec
// replaces. Argument text never supplies it. The read is bracketed by two reads
// of the row's birth, parent, group and credentials, each of which must still
// show the same process before its first exec. Any failure, a set-id row and an
// empty, relative or deleted image leave the row unverifiable.
func (table IndependentTable) ResolvePreExecImage(ctx context.Context, row NativeProcess) (string, error) {
	if !row.PendingExec() || row.UID != table.OperatorUID {
		return "", ErrProcessUnverifiable
	}
	if !table.deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, table.deadline)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return resolveIndependentImage(row)
}

// bracketedImage owns the order every platform follows: witness, read, witness.
// A witness reports the row's process as unchanged and still pre-exec, or fails.
func bracketedImage(witness func() error, read func() (string, error), exists func(string) error) (string, error) {
	if err := witness(); err != nil {
		return "", errors.Join(ErrProcessUnverifiable, err)
	}
	image, err := read()
	if err != nil {
		return "", errors.Join(ErrProcessUnverifiable, err)
	}
	if err := witness(); err != nil {
		return "", errors.Join(ErrProcessUnverifiable, err)
	}
	if !filepath.IsAbs(image) || filepath.Clean(image) != image || strings.HasSuffix(image, " (deleted)") {
		return "", ErrProcessUnverifiable
	}
	if err := exists(image); err != nil {
		return "", errors.Join(ErrProcessUnverifiable, err)
	}
	return image, nil
}
