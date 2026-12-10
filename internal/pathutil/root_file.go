package pathutil

import (
	"errors"
	"fmt"
	"os"
)

// OpenOrCreateRootFile opens a file relative to root, creating it when absent.
// flags supplies extra open flags, without O_CREATE or O_EXCL.
// Creation is exclusive; a competing creator's file is reopened once. Errors
// retain their cause, including not-exist if that file disappears before reopen.
func OpenOrCreateRootFile(root *os.Root, name string, flags int, perm os.FileMode) (*os.File, error) {
	return openOrCreateRootFile(root.OpenFile, name, flags, perm)
}

func openOrCreateRootFile(open func(string, int, os.FileMode) (*os.File, error), name string, flags int, perm os.FileMode) (*os.File, error) {
	if flags&(os.O_CREATE|os.O_EXCL) != 0 {
		return nil, &os.PathError{Op: "open-or-create", Path: name, Err: os.ErrInvalid}
	}
	operation := "open existing"
	file, err := open(name, flags, perm)
	if errors.Is(err, os.ErrNotExist) {
		operation = "create exclusive"
		file, err = open(name, flags|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, os.ErrExist) {
			operation = "reopen existing"
			file, err = open(name, flags, perm)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", operation, name, err)
	}
	return file, nil
}
