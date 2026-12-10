//go:build !darwin && !linux

package plugin

import (
	"errors"
	"os"
)

func openExecutableImage(*os.Root, string) (*os.File, error) {
	return nil, errors.New("native executable identity inspection unsupported")
}
