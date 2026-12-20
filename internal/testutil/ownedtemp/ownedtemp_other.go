//go:build !unix

package ownedtemp

import (
	"os"
	"path/filepath"
)

// ownerLockSupported reports that Create has no ownership lock to hold.
const ownerLockSupported = false

func create(prefix string) (string, func() error, error) {
	dir, err := os.MkdirTemp(os.TempDir(), prefix+"*")
	if err != nil {
		return "", nil, err
	}
	return dir, func() error {
		root, err := os.OpenRoot(os.TempDir())
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		return removeTree(root, filepath.Base(dir))
	}, nil
}
