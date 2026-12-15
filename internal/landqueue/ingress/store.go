// Package ingress records deliveries awaiting independent review. It never
// authorizes a target update or creates an admitted landing journal.
package ingress

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/landqueue/record"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const (
	Pending    = "pending_review"
	Busy       = "queue-busy"
	Refused    = "admission-refused"
	StoreError = "store-error"
	limit      = 1 << 20
)

var ErrRefused = errors.New(Refused)
var errBusy = errors.New(Busy)

func Reason(err error) string {
	switch {
	case errors.Is(err, errBusy):
		return Busy
	case errors.Is(err, ErrRefused):
		return Refused
	default:
		return StoreError
	}
}

type Store struct {
	Layout              runtimepath.Layout
	Project, Repository string
}

func digest(parts ...any) string {
	raw, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (s Store) projectKey() string { return digest(s.Project, s.Repository) }

func (s Store) Key(id string, attempt int) string { return digest(s.projectKey(), id, attempt) }

func (s Store) JournalID(key string) string {
	return digest("land-import-v1", s.projectKey(), key)[:32]
}

func ValidKey(key string) bool {
	b, err := hex.DecodeString(key)
	return err == nil && len(b) == sha256.Size && strings.ToLower(key) == key
}

func (s Store) directory(items, create bool) (*os.Root, error) {
	dir, err := s.Layout.OpenPhysicalRoot()
	if err != nil {
		return nil, err
	}
	names := []string{"landing", "ingress", s.projectKey()}
	if items {
		names = append(names, "items")
	}
	for _, name := range names {
		child, err := openChild(dir, name, create)
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
		dir = child
	}
	return dir, nil
}

func openChild(dir *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := runtimepath.EnsurePrivateChild(dir, name); err != nil {
			return nil, err
		}
		if err := record.Sync(dir); err != nil {
			return nil, err
		}
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errors.New("unsafe ingress directory")
	}
	child, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		_ = child.Close()
		return nil, errors.New("ingress directory replaced")
	}
	return child, nil
}

func read(dir *os.Root, name string, out any) error {
	info, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return errors.New("unsafe ingress record")
	}
	f, err := dir.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !opened.Mode().IsRegular() || opened.Mode().Perm() != 0600 {
		return errors.New("unsafe opened ingress record")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	return jsonstrict.Decode(raw, out, jsonstrict.WithMaxBytes(limit))
}

func save(dir *os.Root, name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw) > limit {
		return errors.New("ingress record too large")
	}
	return record.Save(dir, name, ".ingress-", raw)
}

func Lock(ctx context.Context, dir *os.Root, key string) (func(), error) {
	lockCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	unlock, err := maintenance.LockCoordinatorFile(lockCtx, dir, key+".lock")
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, errBusy
	}
	return unlock, err
}

type policy struct {
	Version    int    `json:"version"`
	Project    string `json:"project"`
	Repository string `json:"repository"`
	Enabled    *bool  `json:"enabled"`
}

func (s Store) Enabled() (bool, error) {
	dir, err := s.directory(false, false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	var p policy
	if err := read(dir, "policy.json", &p); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if p.Enabled == nil || p.Version != 1 || p.Project != s.Project || p.Repository != s.Repository {
		return false, errors.New("invalid ingress policy")
	}
	return *p.Enabled, nil
}

func (s Store) Set(ctx context.Context, enabled bool) error {
	dir, err := s.directory(false, true)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	unlock, err := Lock(ctx, dir, "policy")
	if err != nil {
		return err
	}
	defer unlock()
	return save(dir, "policy.json", policy{1, s.Project, s.Repository, &enabled})
}

func (s Store) Insert(ctx context.Context, c Candidate) (Item, error) {
	item, err := s.Prove(ctx, c)
	if err != nil {
		return Item{}, err
	}
	dir, err := s.directory(true, true)
	if err != nil {
		return Item{}, err
	}
	defer func() { _ = dir.Close() }()
	unlock, err := Lock(ctx, dir, item.Key)
	if err != nil {
		return Item{}, err
	}
	defer unlock()
	var prior Item
	name := item.Key + ".json"
	err = read(dir, name, &prior)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = save(dir, name, item)
	case err != nil:
		return Item{}, err
	case !reflect.DeepEqual(prior, item):
		return Item{}, ErrRefused
	default:
		err = record.Sync(dir)
	}
	return item, err
}

func (s Store) Load(key string) (Item, error) {
	dir, err := s.directory(true, false)
	if err != nil {
		return Item{}, err
	}
	defer func() { _ = dir.Close() }()
	return s.readItem(dir, key)
}

func (s Store) readItem(dir *os.Root, key string) (Item, error) {
	if !ValidKey(key) {
		return Item{}, ErrRefused
	}
	var item Item
	if err := read(dir, key+".json", &item); err != nil {
		return Item{}, err
	}
	if item.Version != 1 || item.Key != key || item.State != Pending || !s.valid(item.Candidate) ||
		!item.receiptMatches() || key != s.Key(item.RunID, item.Attempt) {
		return Item{}, ErrRefused
	}
	return item, nil
}

func (s Store) List() ([]Item, error) {
	items := []Item{}
	dir, err := s.directory(true, false)
	if errors.Is(err, os.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	for _, name := range names {
		if key, ok := strings.CutSuffix(name, ".json"); ok {
			item, err := s.readItem(dir, key)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
	}
	return items, nil
}
