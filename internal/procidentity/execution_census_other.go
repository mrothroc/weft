//go:build !darwin && !linux

package procidentity

import (
	"context"
	"wefthq.dev/weft/core/execproc"
)

func executionCensus(context.Context) ([]execproc.ProcessIdentity, error) { return nil, ErrUnsupported }

func executionCaptureTopology(context.Context, int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{}, ErrUnsupported
}

func executionSnapshot(context.Context, []execproc.ProcessCensusScope) (execproc.ProcessCensusSnapshot, error) {
	return nil, ErrUnsupported
}
