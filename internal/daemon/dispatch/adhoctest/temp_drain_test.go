//go:build darwin || linux

package adhoctest

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/execproc"
)

type publicationDrainProbe struct{}

func (publicationDrainProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, nil
}
func (publicationDrainProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, errors.New("untrusted census 429 overloaded fixture")
}
