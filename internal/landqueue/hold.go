package landqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

const holdLimit = 64 << 10

// Hold is the durable operator deploy hold for one canonical target. It is
// retained after release with the released revision so a stale release can be
// refused. Revision advances on every set and release. No auto-expiry and no
// force exists.
type Hold struct {
	Version  int               `json:"version"`
	Target   wire.GitLandScope `json:"target"`
	Reason   string            `json:"reason,omitempty"`
	Actor    string            `json:"actor,omitempty"`
	SetAt    string            `json:"set_at,omitempty"`
	Revision int               `json:"revision"`
	Active   bool              `json:"active"`
}

// HoldStatus combines the hold record with the last durable write evidence.
// A journal read failure is surfaced even when the hold itself was recorded.
type HoldStatus struct {
	Hold
	WriteUnconfirmed   bool   `json:"write_unconfirmed,omitempty"`
	WriteEvidenceError string `json:"write_evidence_error,omitempty"`
}

// HoldStore owns the coordinator's deploy-hold records inside one runtime
// root. It is distinct from a worker process hold and from the maintenance
// intent journal, and grants no override to either owner.
type HoldStore struct {
	dir *os.Root
}

// NewHoldStore returns a hold store rooted at the coordinator's landing
// runtime directory.
func NewHoldStore(dir *os.Root) *HoldStore { return &HoldStore{dir: dir} }

func (s *HoldStore) name(scope wire.GitLandScope) string {
	return "hold-" + targetKey(scope) + ".json"
}

// Status returns the hold and any unconfirmed target write recorded in the
// local queue journals.
func (s *HoldStore) Status(scope wire.GitLandScope) (HoldStatus, error) {
	hold, err := s.read(scope)
	if err != nil {
		return HoldStatus{}, err
	}
	return s.status(hold), nil
}

func (s *HoldStore) read(scope wire.GitLandScope) (Hold, error) {
	file, err := s.dir.Open(s.name(scope))
	if errors.Is(err, os.ErrNotExist) {
		return Hold{Version: 1, Target: scope}, nil
	}
	if err != nil {
		return Hold{}, err
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, holdLimit+1))
	if err != nil {
		return Hold{}, err
	}
	var hold Hold
	if err = jsonstrict.Decode(raw, &hold, jsonstrict.WithMaxBytes(holdLimit)); err != nil {
		return Hold{}, err
	}
	if hold.Version != 1 || hold.Target != scope {
		return Hold{}, errors.New("hold record identity does not match the target")
	}
	return hold, nil
}

func (s *HoldStore) status(hold Hold) HoldStatus {
	pending, err := s.hasUnconfirmedWrite(hold.Target)
	result := HoldStatus{Hold: hold, WriteUnconfirmed: pending}
	if err != nil {
		result.WriteEvidenceError = err.Error()
	}
	return result
}

// The journal is the source of truth for a write intent and its receipt.
// Batching the directory read keeps the scan bounded in memory.
func (s *HoldStore) hasUnconfirmedWrite(scope wire.GitLandScope) (bool, error) {
	dir, err := s.dir.Open(".")
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	var readErr error
	for {
		names, err := dir.ReadDir(32)
		for _, entry := range names {
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !validID(id) {
				continue
			}
			if !entry.Type().IsRegular() {
				readErr = fmt.Errorf("queue journal %q is not a regular file", id)
				continue
			}
			j, journalErr := readJournal(s.dir, id)
			if journalErr != nil {
				readErr = fmt.Errorf("read queue journal %q: %w", id, journalErr)
				continue
			}
			if j.Manifest.Scope == scope {
				for _, item := range j.Items {
					if item.Write != nil && item.Receipt == nil {
						return true, readErr
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return false, readErr
		}
		if err != nil {
			return false, err
		}
	}
}

// Set writes or replaces the hold for a target and advances its revision.
func (s *HoldStore) Set(ctx context.Context, scope wire.GitLandScope, reason, actor string) (HoldStatus, error) {
	hold, err := s.update(ctx, scope, func(hold *Hold) error {
		hold.Reason = reason
		hold.Actor = actor
		hold.SetAt = timefmt.Format(time.Now())
		hold.Active = true
		return nil
	})
	if err != nil {
		return HoldStatus{}, err
	}
	return s.status(hold), nil
}

// Release clears an active hold when expectedRevision matches the recorded
// revision. A stale release is refused without touching the newer hold.
func (s *HoldStore) Release(ctx context.Context, scope wire.GitLandScope, expectedRevision int) (HoldStatus, error) {
	hold, err := s.update(ctx, scope, func(hold *Hold) error {
		if expectedRevision <= 0 || hold.Revision != expectedRevision {
			return fmt.Errorf("hold revision is %d, not the expected %d", hold.Revision, expectedRevision)
		}
		hold.Active = false
		hold.Reason = ""
		return nil
	})
	if err != nil {
		return HoldStatus{}, err
	}
	return s.status(hold), nil
}

func (s *HoldStore) update(ctx context.Context, scope wire.GitLandScope, change func(*Hold) error) (Hold, error) {
	unlock, err := lockTargetEffect(ctx, s.dir, scope)
	if err != nil {
		return Hold{}, err
	}
	defer unlock()
	hold, err := s.read(scope)
	if err != nil {
		return Hold{}, err
	}
	if err = change(&hold); err != nil {
		return Hold{}, err
	}
	hold.Revision++
	if err = s.save(hold); err != nil {
		return Hold{}, err
	}
	return hold, nil
}

// Check is the queue's Ports.CheckHold implementation. An active hold is a
// definite refusal naming the target, the reason and the resume command. A
// hold that cannot be read fails closed.
func (s *HoldStore) Check(_ context.Context, scope wire.GitLandScope) *Failure {
	hold, err := s.read(scope)
	if err != nil {
		return fail(Stopped, JournalUnavailable, fmt.Sprintf("read the deploy hold for %q: %v", scope.TargetRef, err),
			"inspect the coordinator runtime state")
	}
	if !hold.Active {
		return nil
	}
	return fail(Refused, Held,
		fmt.Sprintf("target %q is held: %s", scope.TargetRef, hold.Reason),
		fmt.Sprintf("release the hold with `weft land hold release --expected-revision %d`", hold.Revision))
}

func (s *HoldStore) save(hold Hold) error {
	data, err := json.Marshal(hold)
	if err != nil {
		return err
	}
	if len(data) > holdLimit {
		return errors.New("hold record exceeds its size bound")
	}
	return saveRecord(s.dir, s.name(hold.Target), ".hold-", data)
}
