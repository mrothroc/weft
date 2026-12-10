//go:build unix

package cliartifact

import (
	"fmt"
	"os"
)

func bR25ReadPoison(a bAdmission) (marker bool, entries int, err error) {
	root, err := os.OpenRoot(a.Pool)
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = root.Close() }()
	_, err = root.Lstat("poison-hit")
	marker = err == nil
	if err != nil && !os.IsNotExist(err) {
		return false, 0, err
	}
	for n := 0; n < 4; n++ {
		_, err = root.Lstat(fmt.Sprintf("entry-%d", n))
		if err == nil {
			entries++
		} else if !os.IsNotExist(err) {
			return false, 0, err
		}
	}
	return marker, entries, nil
}
