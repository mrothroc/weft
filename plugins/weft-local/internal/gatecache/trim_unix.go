//go:build linux || darwin

package gatecache

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"syscall"
	"time"

	"wefthq.dev/weft/internal/pathutil"
)

const canTrim = true

func sameDevice(a, b os.FileInfo) bool {
	return a.Sys().(*syscall.Stat_t).Dev == b.Sys().(*syscall.Stat_t).Dev
}

// Each independent open contends even within one plugin. Closing the file
// releases the lock. Never lock a file inside the disposable build tree.
func lockCache(ctx context.Context, cache *os.Root) (*os.File, error) {
	f, err := cache.Open(".")
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			info, e := f.Stat()
			named, n := os.Lstat(cache.Name()) // #nosec G703 -- compare the host-selected absolute path with the locked descriptor.
			if e == nil && n == nil && os.SameFile(info, named) && info.Mode().Perm() == 0700 && int(info.Sys().(*syscall.Stat_t).Uid) == os.Geteuid() {
				return f, nil
			}
			err = errUnsafe
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			closeHandle(f)
			return nil, err
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	closeHandle(f)
	return nil, ctx.Err()
}

func openLog(cache *os.Root) (*os.File, error) {
	const name = "trim.log"
	if info, err := cache.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, errUnsafe
	}
	f, err := pathutil.OpenOrCreateRootFile(cache, name, os.O_WRONLY|os.O_APPEND|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	named, e := cache.Lstat(name)
	if err == nil && e == nil && os.SameFile(info, named) && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
		stat := info.Sys().(*syscall.Stat_t)
		if stat.Nlink == 1 && int(stat.Uid) == os.Geteuid() {
			return f, nil
		}
	}
	closeHandle(f)
	return nil, errUnsafe
}

func trim(ctx context.Context, cache *os.Root, original os.FileInfo, size *budgetError, trigger string) error {
	build, err := cache.OpenRoot("build")
	if err != nil {
		return errUnsafe
	}
	defer closeHandle(build)
	if info, err := build.Stat("."); err != nil || !os.SameFile(original, info) {
		return errUnsafe
	}
	log, err := openLog(cache)
	if err != nil {
		return err
	}
	removed, err := emptyBuild(ctx, build, original, build.Remove)
	outcome := "complete"
	if err != nil {
		outcome = "incomplete"
	}
	writeErr := json.NewEncoder(log).Encode(map[string]any{
		"time": time.Now().UTC(), "trigger": trigger, "build_before": size.build, "mod_bytes": size.mod,
		"limit": size.limit, "removed_bytes": removed, "outcome": outcome,
	})
	if e := errors.Join(writeErr, log.Close()); e != nil {
		slog.Warn("managed cache trim log failed", "removed_bytes", removed, "error", e)
		return errors.Join(err, e)
	}
	return err
}

func emptyBuild(ctx context.Context, build *os.Root, original os.FileInfo, remove func(string) error) (int64, error) {
	var dirs []string
	var removed int64
	err := fs.WalkDir(build.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil || !sameDevice(original, info) {
			return errUnsafe
		}
		if info.IsDir() {
			if path != "." {
				dirs = append(dirs, path)
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return errUnsafe
		}
		if err := remove(path); err != nil {
			return err
		}
		removed += info.Size()
		return nil
	})
	if err != nil {
		return removed, err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if err := remove(dirs[i]); err != nil {
			return removed, err
		}
	}
	return removed, nil
}
