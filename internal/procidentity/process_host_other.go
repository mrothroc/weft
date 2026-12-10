//go:build !darwin && !linux

package procidentity

import "context"

func nativeProcessHostSources() processHostSources {
	return processHostSources{machine: func(context.Context) (string, error) { return "", ErrUnsupported }}
}
