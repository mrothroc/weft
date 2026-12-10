// Package runtimeregistry owns the NON-SECRET local worker runtime registry
// under ~/.weft/runtime/workers/<worker-id>.json.
//
// It exists to let `weft worker start -d` record enough about a spawned worker
// process (pid, start time, exe, cwd, project_root, mode, log path) that the
// sibling `weft worker list/stop/logs` commands can enumerate, identity-verify,
// and reap the local pool.
//
// CRITICAL SECURITY BOUNDARY: this registry MUST stay disjoint from the worker
// CREDENTIAL store. ~/.weft/workers/<id>.json is already the credential file
// (internal/worker/credential_source_file.go) and ~/.weft/workers/<id>.project_root
// is the drift pin (internal/cli/daemon_worker_pin.go). Writing runtime data into
// that directory risks corrupting credentials or leaking tokens through the
// roster/log tooling that reads this registry. Hence the deliberately distinct
// `runtime/` path segment below, and the closed Entry struct (no map[string]any,
// no embedded credential types, no token/secret/credential field). A test asserts
// the marshaled file contains no credential-shaped keys.
package runtimeregistry

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"wefthq.dev/weft/internal/redaction"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// currentSchemaVersion is stamped on every written entry. Read rejects any
// entry whose schema_version is newer than this (forward-incompatible).
const currentSchemaVersion = 1

// lockFileName is the shared advisory-lock file inside the base dir. It does not
// end in ".json", so List's glob never surfaces it as an entry.
const lockFileName = ".lock"

const (
	entryFilePerm = 0o600
	baseDirPerm   = 0o700
)

// Mode is how a worker process was launched.
type Mode string

const (
	// ModeForeground is an attached worker (tty; streams output; Ctrl-C stops it).
	ModeForeground Mode = "foreground"
	// ModeHeadless is a detached/daemonized worker (survives terminal close;
	// output goes to a log sink).
	ModeHeadless Mode = "headless"
)

func (m Mode) valid() bool {
	return m == ModeForeground || m == ModeHeadless
}

// Entry is one runtime worker record. It is a CLOSED struct: every field is
// explicit and non-secret. Do not add credential/token/secret fields or a
// generic metadata map — that would defeat the security boundary this package
// exists to enforce.
type Entry struct {
	LastProcessDrain *public.WorkerProcessDrainStatus `json:"last_process_drain,omitempty"`
	SchemaVersion    int                              `json:"schema_version"`
	WorkerID         string                           `json:"worker_id"`
	PID              int                              `json:"pid"`
	StartedAt        time.Time                        `json:"started_at"`
	Exe              string                           `json:"exe"`
	Cwd              string                           `json:"cwd"`
	ProjectRoot      string                           `json:"project_root"`
	Mode             Mode                             `json:"mode"`
	LogPath          string                           `json:"log_path"`
	LastLeaseLoss    *LeaseLossRecord                 `json:"last_lease_loss,omitempty"`
}

// Registry reads and writes worker runtime entries under a base directory.
// Construct with NewWithInputs (an invocation-owned runtime pool) or NewAt
// (explicit dir, used by tests to avoid touching the real ~/.weft).
type Registry struct {
	// ObserveWrite audits checked metadata immediately before the temp write.
	// The callback receives a private copy and cannot modify persisted bytes.
	ObserveWrite func(string, []byte)
	baseDir      string
	runtimeDir   string
	layout       *runtimepath.Layout
}

// DefaultBaseDir resolves the workers directory in the selected runtime pool.
func DefaultBaseDir(supplied ...runtimepath.Inputs) (string, error) {
	if len(supplied) > 0 {
		reg, err := NewWithInputs(supplied[0])
		if err != nil {
			return "", err
		}
		return reg.BaseDir(), nil
	}
	layout, err := runtimepath.Current()
	if err != nil {
		return "", err
	}
	return layout.Workers(), nil
}

// NewAt returns a Registry rooted at an explicit base directory.
func NewAt(baseDir string) (*Registry, error) {
	if baseDir == "" {
		return nil, errors.New("runtimeregistry: base dir is required")
	}
	return &Registry{baseDir: baseDir}, nil
}

// BaseDir returns the directory this registry reads and writes.
func (r *Registry) BaseDir() string { return r.baseDir }

// RuntimeRoot is the selected pool root, or the supplied directory for NewAt.
// Carrying this identity avoids reconstructing a runtime parent for diagnostics.
func (r *Registry) RuntimeRoot() string {
	if r.layout != nil {
		return r.layout.Root
	}
	return r.baseDir
}

func (r *Registry) validate(write bool) error {
	if r.layout == nil {
		return nil
	}
	if write {
		return runtimepath.EnsureRoot(*r.layout)
	}
	return runtimepath.ValidateLayout(*r.layout)
}

// Write validates and persists an entry to <base>/<worker_id>.json. The base dir
// is created recursively with 0700 when absent; the entry file is written 0600
// via an atomic temp-file + rename; the whole operation is guarded by a shared
// base-dir file lock so concurrent Writes/Removes never race.
func (r *Registry) Write(e Entry) error {
	if err := validateWorkerID(e.WorkerID); err != nil {
		return err
	}
	if !e.Mode.valid() {
		return fmt.Errorf("runtimeregistry: invalid mode %q (want %q or %q)", e.Mode, ModeForeground, ModeHeadless)
	}
	if e.SchemaVersion == 0 {
		e.SchemaVersion = currentSchemaVersion
	}
	if e.SchemaVersion > currentSchemaVersion {
		return fmt.Errorf("runtimeregistry: refusing to write entry with future schema_version %d (max %d)", e.SchemaVersion, currentSchemaVersion)
	}

	matcher, err := r.generatedMatcher(e.WorkerID)
	if err != nil {
		return err
	}
	// Validate original fields before either JSON encoding can allocate copies.
	if err := redaction.ValidateMetadata(matcher, e); err != nil {
		return err
	}
	if e.LastProcessDrain != nil {
		raw, err := json.Marshal(e.LastProcessDrain)
		if err != nil {
			return err
		}
		if _, err = public.DecodeWorkerProcessDrainStatus(raw); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(&e, "", "  ")
	if err != nil {
		return err
	}
	if err := redaction.ValidateGenerated(matcher, string(raw)); err != nil {
		return err
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	return r.atomicWrite(r.entryPath(e.WorkerID), raw, matcher)
}

// Read returns the entry for workerID. A missing entry yields an os.IsNotExist
// error. An entry with a newer schema_version than this build understands is
// rejected rather than silently misinterpreted.
func (r *Registry) Read(workerID string) (Entry, error) {
	if err := validateWorkerID(workerID); err != nil {
		return Entry{}, err
	}
	if err := r.validate(false); err != nil {
		return Entry{}, err
	}
	// Read is lock-free: atomic rename gives whole-file visibility.
	e, err := readEntryFile(r.entryPath(workerID))
	if err != nil {
		return Entry{}, err
	}
	if e.SchemaVersion > currentSchemaVersion {
		return Entry{}, fmt.Errorf("runtimeregistry: entry %q has future schema_version %d (max %d)", workerID, e.SchemaVersion, currentSchemaVersion)
	}
	return e, nil
}

// List returns entries whose filename is <valid worker ID>.json and whose
// decoded identity matches that filename. Malformed or
// future-schema files are skipped rather than failing the whole listing, so a
// single corrupt entry can't blind the roster. A missing base dir yields an
// empty list. List never creates the base dir or the lock file (see readLock).
func (r *Registry) List() ([]Entry, error) {
	if err := r.validate(false); err != nil {
		return nil, err
	}
	unlock, err := r.readLock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	// Enumerate with ReadDir rather than filepath.Glob: the base dir is a
	// literal path, and a home directory containing glob metacharacters such as
	// '[' or '?' would make Glob mis-parse it and silently return no entries.
	dirents, err := os.ReadDir(r.baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("runtimeregistry: read base dir: %w", err)
	}
	entries := make([]Entry, 0, len(dirents))
	for _, d := range dirents {
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			continue // skip the lock file, temp files, and any subdirs
		}
		workerID := strings.TrimSuffix(d.Name(), ".json")
		if validateWorkerID(workerID) != nil {
			continue // not a registry entry name
		}
		e, err := readEntryFile(filepath.Join(r.baseDir, d.Name()))
		if err != nil || e.WorkerID != workerID {
			continue // skip malformed entries and other owners' JSON sidecars
		}
		if e.SchemaVersion > currentSchemaVersion {
			continue // skip forward-incompatible
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// Remove deletes the entry for workerID. Removing a non-existent entry is not an
// error (idempotent reap).
func (r *Registry) Remove(workerID string) error {
	if _, err := r.generatedMatcher(workerID); err != nil {
		return err
	}
	if err := validateWorkerID(workerID); err != nil {
		return err
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()

	if err := os.Remove(r.entryPath(workerID)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("runtimeregistry: remove entry: %w", err)
	}
	return nil
}

func (r *Registry) entryPath(workerID string) string {
	return filepath.Join(r.baseDir, workerID+".json")
}

func readEntryFile(path string) (Entry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Entry{}, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		return Entry{}, err
	}
	if member, ok := members["last_process_drain"]; ok {
		if _, err := public.DecodeWorkerProcessDrainStatus(member); err != nil {
			return Entry{}, err
		}
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return Entry{}, fmt.Errorf("runtimeregistry: decode entry %s: %w", path, err)
	}
	return e, nil
}

// atomicWrite writes data to a temp file in the same dir then renames it over
// the target, so a partial write never leaves a torn entry behind. Modeled on
// internal/cli/daemon_worker_pin.go's writeWorkerProjectRootPin.
func (r *Registry) atomicWrite(path string, data []byte, matcher *redaction.Matcher) error {
	if err := redaction.ValidateGenerated(matcher, path, path+".tmp", string(data)); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if r.ObserveWrite != nil {
		r.ObserveWrite(tmp, append([]byte(nil), data...))
	}
	if err := os.WriteFile(tmp, data, entryFilePerm); err != nil {
		return fmt.Errorf("runtimeregistry: write temp entry: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("runtimeregistry: finalize entry: %w", err)
	}
	return nil
}

func validateWorkerID(workerID string) error {
	if workerID == "" {
		return errors.New("runtimeregistry: worker_id is required")
	}
	if strings.ContainsAny(workerID, `/\`) {
		return fmt.Errorf("runtimeregistry: worker_id %q must not contain path separators", workerID)
	}
	if workerID == "." || workerID == ".." || strings.HasPrefix(workerID, ".") {
		return fmt.Errorf("runtimeregistry: worker_id %q is not a valid entry name", workerID)
	}
	return nil
}

// ValidateWorkerID reports whether workerID is a safe runtime-registry entry
// name and worker log sink basename. It is the single grammar shared with the
// log-tail reader; callers must not re-derive it.
func ValidateWorkerID(workerID string) error { return validateWorkerID(workerID) }

// GeneratedEntryValues builds the startup admission inventory with the same
// schema stamp and encoding used by Write, without creating a lock or file.
func GeneratedEntryValues(e Entry) ([]string, error) {
	if e.SchemaVersion == 0 {
		e.SchemaVersion = currentSchemaVersion
	}
	fields, err := redaction.MetadataValues(e)
	if err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(fields, string(raw)), nil
}

// GeneratedPaths derives the closed registry name inventory without effects.
func (r *Registry) GeneratedPaths(id string) []string {
	paths := []string{id, r.baseDir, r.entryPath(id), r.entryPath(id) + ".tmp", filepath.Join(r.baseDir, lockFileName)}
	if r.layout != nil && r.runtimeDir != "" {
		paths = append(paths, r.runtimeDir)
	}
	full := paths
	paths = nil
	for _, p := range full {
		if p == "" || p == "." {
			continue
		}
		paths = append(paths, p)
		if base := filepath.Base(p); base != "" && base != "." {
			paths = append(paths, base)
		}
	}
	return paths
}
func (r *Registry) generatedMatcher(id string) (*redaction.Matcher, error) {
	m, err := redaction.Environment(os.Environ())
	if err != nil {
		return nil, err
	}
	paths := r.GeneratedPaths(id)
	if err := redaction.ValidateGenerated(m, paths...); err != nil {
		return nil, err
	}
	return m, nil
}

// NewWithInputs selects an invocation-owned runtime pool.
func NewWithInputs(inputs runtimepath.Inputs) (*Registry, error) {
	layout, err := inputs.Layout()
	if err != nil {
		return nil, err
	}
	return &Registry{baseDir: layout.Workers(), layout: &layout, runtimeDir: inputs.RuntimeDir}, nil
}
