package admissionstore

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/pathutil"
)

// LifecycleLockStripes bounds lock files per journal directory. With 24 uniform
// occurrences, E[colliding pairs]=24*23/(2*1024)=0.270 and P(any) is about
// 1-exp(-0.270)=24%. A two-way collision adds one holder's duration rather than
// serializing all 24. Long holds still exhaust the unchanged acquisition budget.
// This count is part of the cross-process lock protocol: changing it requires
// quiescing and restarting every writer and recovery client.
const LifecycleLockStripes = 1024

var ErrEffectBusy = errors.New("dispatch lifecycle owner busy; retry the same admission key")

// WithOccurrenceEffectLock serializes local effect owners and operator recovery
// for a stripe of persisted occurrences. Run replacement and recovery retain it;
// the file lock never proves that remote requests have drained.
func (s *Store) WithOccurrenceEffectLock(ctx context.Context, r Record, effect func() error) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if r.Scope == "" || r.Key == "" || effect == nil {
		return ErrConflict
	}
	stripe, err := occurrenceStripe(r)
	if err != nil {
		return err
	}
	var f *os.File
	err = s.withFileEffect(ctx, false, func() error {
		root, e := os.OpenRoot(filepath.Dir(s.path))
		if e != nil {
			return e
		}
		defer func() { _ = root.Close() }()
		f, e = pathutil.OpenOrCreateRootFile(root, fmt.Sprintf("dispatch-lifecycle-%04x.lock", stripe), os.O_RDWR, 0600)
		return e
	})
	if err != nil {
		if f != nil {
			return errors.Join(err, f.Close())
		}
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	held, err := tryEffectLock(f)
	if err != nil {
		return err
	}
	if !held {
		return ErrEffectBusy
	}
	// Never unlink a lock file: replacing its inode splits cooperating owners.
	if err = ctx.Err(); err != nil {
		return err
	}
	return effect()
}

func occurrenceStripe(r Record) (uint64, error) {
	// Scope is persisted and already qualified by authority and operation kind.
	// Never include run, generation, session, model or input digest in this tuple.
	key, err := json.Marshal([]string{"dispatch-lifecycle:v1", r.Scope, r.Key})
	if err != nil {
		return 0, err
	}
	hash := sha256.Sum256(key)
	return binary.BigEndian.Uint64(hash[:8]) % LifecycleLockStripes, nil
}
