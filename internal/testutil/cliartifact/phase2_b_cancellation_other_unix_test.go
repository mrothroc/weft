//go:build unix && !darwin && !linux

package cliartifact

import (
	"context"
	"fmt"
)

func deltaCancellationArgv(context.Context, int) ([]string, error) {
	return nil, fmt.Errorf("owned native argv capture is unsupported on this platform")
}
