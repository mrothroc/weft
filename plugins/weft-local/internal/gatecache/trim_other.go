//go:build !linux && !darwin

package gatecache

import (
	"context"
	"os"
)

const canTrim = false

func sameDevice(a, b os.FileInfo) bool                                        { return true }
func lockCache(context.Context, *os.Root) (*os.File, error)                   { return nil, nil }
func trim(context.Context, *os.Root, os.FileInfo, *budgetError, string) error { return errUnsafe }
