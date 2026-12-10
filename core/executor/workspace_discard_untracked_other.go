//go:build !linux && !darwin

package executor

import (
	"errors"
	"io"
)

func readDiscardUntracked(string, discardMember, func(discardMember, func(io.Writer) error) error) error {
	return errors.New("confined untracked evidence capture is unsupported on this platform")
}
