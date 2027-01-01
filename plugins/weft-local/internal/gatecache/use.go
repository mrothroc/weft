package gatecache

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

type scopeKey struct{}

// Scope belongs to one managed gate call. A registration outlives a lost
// plugin process, since its children may still be using the cache.
type Scope struct {
	mu         sync.Mutex
	finished   bool
	cache      *os.Root
	limit      int64
	identities map[string]os.FileInfo
	marker     string
	original   os.FileInfo
}

func WithScope(ctx context.Context) (context.Context, *Scope) {
	s := &Scope{identities: make(map[string]os.FileInfo)}
	return context.WithValue(ctx, scopeKey{}, s), s
}

func prepare(ctx context.Context, root *os.Root, name string, limit int64) (Paths, error) {
	s, ok := ctx.Value(scopeKey{}).(*Scope)
	if !ok {
		return Paths{}, errors.New("managed cache requires an evaluation scope")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished || s.cache != nil {
		return Paths{}, errUnsafe
	}
	if err := ctx.Err(); err != nil {
		return Paths{}, err
	}
	if runtimepath.EnsurePrivateChild(root, name) != nil {
		return Paths{}, errUnsafe
	}
	cache, err := root.OpenRoot(name)
	if err != nil {
		return Paths{}, errUnsafe
	}
	defer func() {
		if s.cache == nil {
			closeHandle(cache)
		}
	}()
	lock, err := lockCache(ctx, cache)
	if err != nil {
		return Paths{}, err
	}
	if lock != nil {
		defer closeHandle(lock)
	}
	s.limit = limit
	if err := s.check(ctx, cache, "admission"); err != nil {
		return Paths{}, err
	}
	if lock != nil {
		s.marker = "use-" + rand.Text()
		if err := cache.Mkdir(s.marker, 0700); err != nil {
			return Paths{}, errUnsafe
		}
		s.original, err = cache.Lstat(s.marker)
		if err != nil || !s.original.IsDir() {
			return Paths{}, errUnsafe
		}
	}
	s.cache = cache
	return Paths{filepath.Join(cache.Name(), "build"), filepath.Join(cache.Name(), "mod")}, nil
}

func occupied(cache *os.Root) (bool, error) {
	entries, err := fs.ReadDir(cache.FS(), ".")
	if err != nil {
		return true, err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "use-") {
			return true, nil
		}
	}
	return false, nil
}

func (s *Scope) check(ctx context.Context, cache *os.Root, trigger string) error {
	size, err := measure(ctx, cache, s.limit, s.identities)
	if err != nil {
		return err
	}
	if size.build+size.mod < s.limit {
		return nil
	}
	if size.mod >= s.limit || !canTrim {
		return size
	}
	busy, err := occupied(cache)
	if err != nil {
		return errUnsafe
	}
	if busy {
		return size
	}
	if err := trim(ctx, cache, s.identities["build"], size, trigger); err != nil {
		return err
	}
	size, err = measure(ctx, cache, s.limit, s.identities)
	if err != nil {
		return err
	}
	if size.build+size.mod >= s.limit {
		return size
	}
	return nil
}

// Finish releases only after all commands have demonstrably drained.
// A cancelled request still gets bounded time to surrender its registration.
func (s *Scope) Finish(ctx context.Context, drained bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finished {
		return
	}
	s.finished = true
	if s.cache == nil {
		return
	}
	defer closeHandle(s.cache)
	if !canTrim {
		return
	}
	if !drained {
		slog.Warn("managed cache registration retained after uncertain drain", "registration", s.marker)
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	lock, err := lockCache(cleanup, s.cache)
	if err != nil {
		slog.Warn("managed cache registration retained", "error", err)
		return
	}
	defer closeHandle(lock)
	current, err := s.cache.Lstat(s.marker)
	if err != nil || !os.SameFile(current, s.original) || s.cache.Remove(s.marker) != nil {
		slog.Warn("cannot release managed cache registration", "registration", s.marker)
		return
	}
	if ctx.Err() != nil {
		return
	}
	busy, err := occupied(s.cache)
	if err != nil || busy {
		return
	}
	sweep, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	if err := s.check(sweep, s.cache, "release"); err != nil {
		slog.Warn("managed cache exit check failed", "error", err)
	}
}

func closeHandle(handle io.Closer) {
	if err := handle.Close(); err != nil {
		slog.Warn("close managed cache handle", "error", err)
	}
}
