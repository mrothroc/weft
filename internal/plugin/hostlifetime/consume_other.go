//go:build !unix

package hostlifetime

import (
	"fmt"
	"os"
)

func consume() (*os.File, error) {
	value := os.Getenv(Env)
	if err := os.Unsetenv(Env); err != nil {
		return nil, err
	}
	if value != "" {
		return nil, fmt.Errorf("host lifetime descriptors unsupported on this platform")
	}
	return nil, nil
}
