//go:build !unix

package adhoclease

import (
	"context"
	"os"
)

func openContinuityFile(string, bool) (*os.File, error)              { return nil, ErrUnavailable }
func lockContinuity(context.Context, string) (func(), error)         { return nil, ErrUnavailable }
func lockExistingContinuity(context.Context, string) (func(), error) { return nil, ErrUnavailable }

func readContinuityFile(string) (*os.File, error) { return nil, ErrUnavailable }

func maintenanceDirectoryIdentity(os.FileInfo) (string, error) { return "", ErrUnavailable }
