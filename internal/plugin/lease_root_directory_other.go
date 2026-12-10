//go:build !unix

package plugin

import (
	"errors"
	"os"
)

func newLeaseRootControlDirectory(string) (*os.File, error) {
	return nil, errors.New("lease root verifier requires Unix directory locking")
}
