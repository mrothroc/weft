package procidentity

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
)

// ErrLocationUnresolvable means a process's executable location cannot be judged.
var ErrLocationUnresolvable = errors.New("procidentity: process location unresolvable")

// ExecutableLocationHit reports whether a process runs from inside a guarded
// location: contains holds for its executable path or, when absolute, its argv0.
// On Linux a deleted executable's " (deleted)" suffix is checked both ways. A
// relative executable is unresolvable; strictArgv0 also treats a relative argv0,
// or one ending in a separator, as unresolvable. A contains error is returned.
func ExecutableLocationHit(ctx context.Context, exe, argv0 string, strictArgv0 bool, contains func(context.Context, string) (bool, error)) (bool, error) {
	if !filepath.IsAbs(exe) {
		return false, ErrLocationUnresolvable
	}
	if strictArgv0 && (!filepath.IsAbs(argv0) || strings.HasSuffix(argv0, string(filepath.Separator))) {
		return false, ErrLocationUnresolvable
	}
	hit, err := contains(ctx, exe)
	if err != nil {
		return false, err
	}
	if runtime.GOOS == "linux" && strings.HasSuffix(exe, " (deleted)") {
		extra, err := contains(ctx, strings.TrimSuffix(exe, " (deleted)"))
		if err != nil {
			return false, err
		}
		hit = hit || extra
	}
	if filepath.IsAbs(argv0) && !strings.HasSuffix(argv0, string(filepath.Separator)) {
		inArgv0, err := contains(ctx, argv0)
		if err != nil {
			return false, err
		}
		hit = hit || inArgv0
	}
	return hit, nil
}
