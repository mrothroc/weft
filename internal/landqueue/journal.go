package landqueue

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/maintenance"
)

const journalLimit = 8 << 20

type Journal struct {
	Version   int      `json:"version"`
	ID        string   `json:"id"`
	Manifest  Manifest `json:"manifest"`
	Providers Identity `json:"providers"`
	Updated   string   `json:"updated"`
	Items     []Entry  `json:"items"`
}

type Entry struct {
	Admission    Admission                       `json:"admission"`
	Operation    string                          `json:"operation,omitempty"`
	Prepare      *wire.GitLandPrepareResponse    `json:"prepare,omitempty"`
	Verification *Verification                   `json:"verification,omitempty"`
	Verifying    bool                            `json:"verifying,omitempty"`
	Write        *wire.GitLandApplyRequest       `json:"write,omitempty"`
	Receipt      *wire.GitLandApplyResponse      `json:"receipt,omitempty"`
	Readback     *wire.GitLandReadTargetResponse `json:"readback,omitempty"`
	Confirmed    bool                            `json:"confirmed,omitempty"`
	Mismatch     bool                            `json:"mismatch,omitempty"`
	Released     bool                            `json:"released,omitempty"`
	Settlement   *Settlement                     `json:"settlement,omitempty"`
}

func NewJournal(id string, m Manifest) *Journal {
	return &Journal{Version: 1, ID: id, Manifest: m, Items: make([]Entry, len(m.Items))}
}

func Load(dir *os.Root, id, project string) (*Journal, error) {
	if !validID(id) {
		return nil, errors.New("invalid queue id")
	}
	j, err := readJournal(dir, id)
	if err != nil {
		return nil, err
	}
	return j, j.Manifest.validate(project)
}

func readJournal(dir *os.Root, id string) (*Journal, error) {
	file, err := dir.Open(id + ".json")
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, journalLimit+1))
	if err != nil {
		return nil, err
	}
	var j Journal
	if err = jsonstrict.Decode(data, &j, jsonstrict.WithMaxBytes(journalLimit)); err != nil {
		return nil, err
	}
	if j.ID != id || j.Version != 1 || len(j.Items) != len(j.Manifest.Items) {
		return nil, errors.New("journal identity or item count does not match")
	}
	return &j, nil
}

func targetKey(scope wire.GitLandScope) string {
	raw, _ := json.Marshal(scope)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func lockTargetEffect(ctx context.Context, dir *os.Root, scope wire.GitLandScope) (func(), error) {
	return maintenance.LockCoordinatorFile(ctx, dir, "effect-"+targetKey(scope)+".lock")
}

func Lock(ctx context.Context, dir *os.Root, scope wire.GitLandScope) (func(), error) {
	name := "target-" + targetKey(scope) + ".lock"
	lockCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	return maintenance.LockCoordinatorFile(lockCtx, dir, name)
}

func (j *Journal) Save(dir *os.Root) error {
	j.Updated = timefmt.Format(time.Now())
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if len(data) > journalLimit {
		return errors.New("landing journal exceeds its size bound")
	}
	return saveRecord(dir, j.ID+".json", ".queue-", data)
}

func saveRecord(dir *os.Root, name, tempPrefix string, data []byte) error {
	id, err := NewID()
	if err != nil {
		return err
	}
	temp := tempPrefix + id
	file, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Remove(temp) }()
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err = dir.Rename(temp, name); err != nil {
		return err
	}
	fd, err := dir.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(fd.Sync(), fd.Close())
}
