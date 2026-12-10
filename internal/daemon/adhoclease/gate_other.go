//go:build !unix

package adhoclease

import (
	"context"
	"errors"
	"os"
)

func privateDirectory(string) (os.FileInfo, error) {
	return nil, errors.New("ad hoc effect fencing requires native process locks")
}
func (*Store) withGate(context.Context, string, bool, func() error) error {
	return errors.New("ad hoc effect fencing requires native process locks")
}
