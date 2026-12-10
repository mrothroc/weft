//go:build darwin

package cliartifact

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"golang.org/x/sys/unix"
)

// Read only a PID already proven to descend from this test by the shared census.
func deltaCancellationArgv(ctx context.Context, pid int) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if pid <= 1 {
		return nil, fmt.Errorf("invalid owned argv pid")
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, err
	}
	if len(raw) < 4 || len(raw) > 4<<20 {
		return nil, fmt.Errorf("malformed owned argv block")
	}
	count := binary.NativeEndian.Uint32(raw[:4])
	if count == 0 || count > 4096 {
		return nil, fmt.Errorf("owned argv count bound exceeded")
	}
	rest := raw[4:]
	end := bytes.IndexByte(rest, 0)
	if end <= 0 {
		return nil, fmt.Errorf("missing owned executable")
	}
	rest = bytes.TrimLeft(rest[end+1:], "\x00")
	var args []string
	for n := uint32(0); n < count; n++ {
		end = bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil, fmt.Errorf("truncated owned argv")
		}
		args = append(args, string(rest[:end]))
		rest = rest[end+1:]
	}
	return args, ctx.Err()
}
