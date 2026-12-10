//go:build !darwin && !linux

package procidentity

import (
	"context"
	"wefthq.dev/weft/core/execproc"
)

func independentExistence(int) error { return ErrUnsupported }

func resolveIndependentExec(context.Context, NativeProcess) (Identity, string, error) {
	return Identity{}, "", ErrUnsupported
}
func resolveIndependentImage(NativeProcess) (string, error) { return "", ErrUnsupported }

func captureIndependentProcess(_ context.Context, row execproc.ProcessIdentity) NativeProcess {
	return NativeProcess{Process: row, UID: -1, ReadError: ErrUnsupported}
}

func independentReadPlan(context.Context) ([]execproc.ProcessIdentity, func(context.Context, execproc.ProcessIdentity) NativeProcess, error) {
	return nil, nil, ErrUnsupported
}
