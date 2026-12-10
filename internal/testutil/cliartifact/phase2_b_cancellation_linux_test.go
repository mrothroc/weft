//go:build linux

package cliartifact

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
)

func deltaCancellationArgv(ctx context.Context, pid int) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if pid <= 1 {
		return nil, fmt.Errorf("invalid owned argv pid")
	}
	root, err := os.OpenRoot("/proc")
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	raw, err := root.ReadFile(strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || len(raw) > 4<<20 || raw[len(raw)-1] != 0 {
		return nil, fmt.Errorf("malformed owned argv")
	}
	fields := bytes.Split(raw[:len(raw)-1], []byte{0})
	if len(fields) > 4096 {
		return nil, fmt.Errorf("owned argv count bound exceeded")
	}
	args := make([]string, 0, len(fields))
	for _, f := range fields {
		args = append(args, string(f))
	}
	return args, ctx.Err()
}
