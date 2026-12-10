//go:build !linux && (!darwin || !arm64)

package procidentity

import (
	"context"

	"wefthq.dev/weft/core/execproc"
)

func executionSignal(context.Context, execproc.ProcessIdentity) error { return ErrUnsupported }
