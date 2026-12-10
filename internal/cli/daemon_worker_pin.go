// Worker credentials and their project-root pins have one registration lifecycle.
// Registration formerly saved a credential without inspecting its sibling pin;
// reusing an identity could therefore inherit another repository's binding.
// Pending intent blocks startup until credential, pin and discovery agree.
package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// workerProjectRootPinExt is the filename suffix appended to the WorkerID
// to form the pin file basename inside the per-user workers dir.
const workerProjectRootPinExt = ".project_root"

// errProjectRootDrift is returned by pinWorkerProjectRoot when the resolved
// root disagrees with the persisted pin. The error implements operator-
// facing remediation guidance; callers should print it verbatim.
type errProjectRootDrift struct {
	workerID string
	pinned   string
	resolved string
	pinPath  string
}

func (e *errProjectRootDrift) Error() string {
	return fmt.Sprintf(
		"worker %q project_root drift detected: pinned=%q, resolved=%q.\n"+
			"This worker was previously bound to %q and a different root was\n"+
			"resolved at startup. To avoid a cross-repo leak (where a\n"+
			"task targeting one repo executed in another), the daemon refuses\n"+
			"to start until the operator confirms the intent.\n\n"+
			"Resolutions:\n"+
			"  1. Start the worker from the pinned root: cd %q && weft worker start\n"+
			"  2. From the intended root run weft worker register --tenant=<TENANT_ID> --rebind-project-root\n"+
			"     The new root will become the pin and any pending tasks scoped\n"+
			"     to the old root will not be leased by this worker.\nPin file: %q",
		e.workerID, e.pinned, e.resolved, e.pinned, e.pinned, e.pinPath,
	)
}

// workerPinPathFn resolves the absolute path of the project_root pin for
// the given WorkerID. Defined as a package var so tests can redirect it to
// a t.TempDir() without touching the user's real ~/.weft/.
var workerPinPathFn = defaultWorkerPinPath

func defaultWorkerPinPath(workerID string) (string, error) {
	if err := validateRegistrationWorkerID(workerID); err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for worker project_root pin: %w", err)
	}
	// Match the credential-source layout (~/.weft/workers/<id>.json) so
	// the pin lives alongside the data it correlates with.
	return filepath.Join(home, ".weft", "workers", workerID+workerProjectRootPinExt), nil
}

// pinWorkerProjectRoot ensures the per-user project_root pin for workerID
// exists and matches resolvedRoot. On first call (no pin file) it creates
// the file. On subsequent calls where the contents disagree with
// resolvedRoot, it returns an *errProjectRootDrift that the caller surfaces
// verbatim to the operator.
//
// Empty resolvedRoot or empty workerID is a no-op — the daemon may be
// running outside a project (test paths, generate-config, etc.) or before
// it has a stable identity. The pin only applies when both are populated.
func pinWorkerProjectRoot(workerID, resolvedRoot string) error {
	if err := checkWorkerRegistrationPending(workerID); err != nil {
		return err
	}
	if workerID == "" || resolvedRoot == "" {
		return nil
	}

	pinPath, err := workerPinPathFn(workerID)
	if err != nil {
		return err
	}

	existing, err := os.ReadFile(pinPath)
	if err == nil {
		pinned := strings.TrimSpace(string(existing))
		if pinned == "" {
			// Empty pin file — treat as missing and overwrite.
			return writeWorkerProjectRootPin(pinPath, resolvedRoot)
		}
		if pinned != resolvedRoot {
			return &errProjectRootDrift{
				workerID: workerID,
				pinned:   pinned,
				resolved: resolvedRoot,
				pinPath:  pinPath,
			}
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading worker project_root pin %s: %w", pinPath, err)
	}

	return writeWorkerProjectRootPin(pinPath, resolvedRoot)
}

// writeWorkerProjectRootPin writes the pin atomically. We use a temp file +
// rename so a partial write never leaves an empty pin behind.
func writeWorkerProjectRootPin(pinPath, resolvedRoot string) error {
	if err := os.MkdirAll(filepath.Dir(pinPath), 0o700); err != nil {
		return fmt.Errorf("creating worker config dir for project_root pin: %w", err)
	}
	return atomicWorkerState(pinPath, []byte(resolvedRoot+"\n"), "pin")
}

// ReadWorkerProjectRootPin returns the persisted project_root pin for the
// given WorkerID, or empty string when no pin exists yet. Exported for the
// daemon `workers` CLI subcommand which surfaces the pin to the operator
// alongside the currently-resolved project_root so drift is observable.
func ReadWorkerProjectRootPin(workerID string) (string, error) {
	if err := checkWorkerRegistrationPending(workerID); err != nil {
		return "", err
	}
	if workerID == "" {
		return "", nil
	}
	pinPath, err := workerPinPathFn(workerID)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(pinPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("reading worker project_root pin: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

const workerRegistrationPendingExt = ".registration_pending.json"
const workerRegistrationRecordLimit = 16 << 10

// workerRegistrationCheckpoint exposes actual publication boundaries to fault tests.
var workerRegistrationCheckpoint = func(string) error { return nil }

type workerRegistrationIntent struct {
	Version      int     `json:"version"`
	OperationID  string  `json:"operation_id"`
	WorkerID     string  `json:"worker_id"`
	PreviousRoot *string `json:"previous_root"`
	TargetRoot   string  `json:"target_root"`
	ScopeID      string  `json:"scope_id"`
}

type errWorkerRegistrationIncomplete struct {
	workerID, path, detail string
	intent                 *workerRegistrationIntent
}

func (e *errWorkerRegistrationIncomplete) Error() string {
	if e.intent == nil {
		return fmt.Sprintf("worker %q registration incomplete: marker %q: %s; recorded target cannot be trusted; inspect and repair this marker before retry", e.workerID, e.path, e.detail)
	}
	previous := "<unbound>"
	if e.intent.PreviousRoot != nil {
		previous = fmt.Sprintf("%q", *e.intent.PreviousRoot)
	}
	return fmt.Sprintf("worker %q registration incomplete: pending project_root transition from %s to %q (marker %q). Startup, refresh and revoke are refused until registration completes. From %q, rerun weft worker register --tenant=<TENANT_ID> --rebind-project-root (recorded scope=%q). Do not delete the marker to bypass this refusal. %s", e.workerID, previous, e.intent.TargetRoot, e.path, e.intent.TargetRoot, e.intent.ScopeID, e.detail)
}

// This error deliberately neither embeds nor wraps errProjectRootDrift: a
// pending registration must never be interpreted as permission to derive a child.
func checkWorkerRegistrationPending(workerID string) error {
	if workerID == "" {
		return nil
	}
	if err := validateRegistrationWorkerID(workerID); err != nil {
		return err
	}
	path, err := workerPinPathFn(workerID)
	if err != nil {
		return err
	}
	intent, _, err := readWorkerRegistrationIntent(path+workerRegistrationPendingExt, workerID)
	if err != nil {
		return err
	}
	if intent != nil {
		return &errWorkerRegistrationIncomplete{workerID: workerID, path: path + workerRegistrationPendingExt, intent: intent}
	}
	return nil
}

func validateRegistrationWorkerID(id string) error {
	if id == "" || id == "." || id == ".." || strings.TrimSpace(id) != id || strings.ContainsAny(id, "/\\\r\n\x00") {
		return fmt.Errorf("invalid worker id for project_root pin: %q", id)
	}
	return nil
}

func validWorkerRegistrationRoot(root string) bool {
	return filepath.IsAbs(root) && strings.TrimSpace(root) == root && !strings.ContainsAny(root, "\r\n\x00")
}

func readRegistrationFile(path string, private bool) (raw []byte, opened os.FileInfo, err error) {
	if !private {
		if err := workerRegistrationCheckpoint("pin-read"); err != nil {
			return nil, nil, err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("not a regular file")
	}
	if private && info.Mode().Perm() != 0600 {
		return nil, nil, fmt.Errorf("expected mode 0600")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err = validateSchedulerLockFile(f, path); err != nil {
		return nil, nil, fmt.Errorf("unsafe file identity or ownership")
	}
	opened, err = f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, nil, fmt.Errorf("file changed while opening")
	}
	raw, err = io.ReadAll(io.LimitReader(f, workerRegistrationRecordLimit+1))
	if err == nil && len(raw) > workerRegistrationRecordLimit {
		err = fmt.Errorf("record exceeds size limit")
	}
	return raw, opened, err
}

func readWorkerRegistrationIntent(path, id string) (*workerRegistrationIntent, os.FileInfo, error) {
	raw, info, err := readRegistrationFile(path, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	bad := func(detail string) (*workerRegistrationIntent, os.FileInfo, error) {
		return nil, nil, &errWorkerRegistrationIncomplete{workerID: id, path: path, detail: detail}
	}
	if err != nil {
		return bad("unreadable or unsafe pending record")
	}
	// Decode keys individually so duplicate fields cannot silently change intent.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return bad("invalid pending record")
	}
	allowed := map[string]bool{"version": true, "operation_id": true, "worker_id": true, "previous_root": true, "target_root": true, "scope_id": true}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return bad("invalid pending record")
		}
		name, ok := key.(string)
		if !ok || !allowed[name] || fields[name] != nil {
			return bad("unknown or duplicate pending field")
		}
		var value json.RawMessage
		if err = decoder.Decode(&value); err != nil {
			return bad("invalid pending field")
		}
		fields[name] = value
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return bad("invalid pending record")
	}
	if len(fields) != len(allowed) {
		return bad("missing pending field")
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return bad("trailing pending data")
	}
	var intent workerRegistrationIntent
	if err = json.Unmarshal(raw, &intent); err != nil {
		return bad("invalid pending field type")
	}
	op, opErr := hex.DecodeString(intent.OperationID)
	if intent.Version != 1 || opErr != nil || len(op) != 16 || strings.ToLower(intent.OperationID) != intent.OperationID || intent.WorkerID != id || validateRegistrationWorkerID(id) != nil || !validWorkerRegistrationRoot(intent.TargetRoot) || strings.TrimSpace(intent.ScopeID) == "" || intent.PreviousRoot != nil && !validWorkerRegistrationRoot(*intent.PreviousRoot) {
		return bad("invalid pending intent")
	}
	return &intent, info, nil
}

func readRegistrationPin(path string) (*string, error) {
	raw, _, err := readRegistrationFile(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading worker project_root pin %q: %w", path, err)
	}
	root := strings.TrimSuffix(string(raw), "\n")
	if !validWorkerRegistrationRoot(root) {
		return nil, fmt.Errorf("invalid worker project_root pin %q", path)
	}
	return &root, nil
}

type workerRegistration struct {
	intent              workerRegistrationIntent
	pinPath, markerPath string
	markerInfo          os.FileInfo
	directory           *os.File
	retry               bool
}

func inspectWorkerRegistration(id, root, scope string, rebind bool) (*workerRegistration, error) {
	if err := validateRegistrationWorkerID(id); err != nil {
		return nil, err
	}
	if !validWorkerRegistrationRoot(root) {
		return nil, fmt.Errorf("registering project_root is not a valid absolute root: %q", root)
	}
	path, err := workerPinPathFn(id)
	if err != nil {
		return nil, err
	}
	r := &workerRegistration{pinPath: path, markerPath: path + workerRegistrationPendingExt}
	pending, info, err := readWorkerRegistrationIntent(r.markerPath, id)
	if err != nil {
		return nil, err
	}
	previous, err := readRegistrationPin(path)
	if err != nil {
		if pending != nil {
			r.intent = *pending
			return nil, r.incomplete("final pin is unreadable or inconsistent")
		}
		return nil, err
	}
	if pending != nil {
		r.intent = *pending
		r.markerInfo = info
		r.retry = true
		if !rebind {
			return nil, r.incomplete("explicit --rebind-project-root is required to resume")
		}
		if pending.TargetRoot != root || pending.ScopeID != scope {
			return nil, r.incomplete(fmt.Sprintf("retry refused: requested root=%q scope=%q differs from recorded root=%q scope=%q", root, scope, pending.TargetRoot, pending.ScopeID))
		}
		matchesTarget := previous != nil && *previous == root
		matchesPrevious := previous == nil && pending.PreviousRoot == nil || previous != nil && pending.PreviousRoot != nil && *previous == *pending.PreviousRoot
		if !matchesTarget && !matchesPrevious {
			return nil, r.incomplete("final pin is inconsistent with recorded intent")
		}
		return r, nil
	}
	if previous != nil && *previous != root && !rebind {
		return nil, fmt.Errorf("worker %q registration refused: project_root pin mismatch: pinned=%q, registering=%q. No new worker credential was saved. Start from %q to keep this binding, or run weft worker register --tenant=<TENANT_ID> --rebind-project-root from %q to rebind explicitly", id, *previous, root, *previous, root)
	}
	r.intent = workerRegistrationIntent{Version: 1, WorkerID: id, PreviousRoot: previous, TargetRoot: root, ScopeID: scope}
	return r, nil
}

func (r *workerRegistration) incomplete(detail string) error {
	return &errWorkerRegistrationIncomplete{workerID: r.intent.WorkerID, path: r.markerPath, intent: &r.intent, detail: detail}
}
func (r *workerRegistration) close() {
	if r.directory != nil {
		_ = unlockSchedulerFile(r.directory)
		_ = r.directory.Close()
		r.directory = nil
	}
}

func beginWorkerRegistration(id, root, scope string, rebind bool) (*workerRegistration, error) {
	r, err := inspectWorkerRegistration(id, root, scope, rebind)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(r.pinPath)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	named, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !named.IsDir() || named.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("worker registration directory must be a real private directory")
	}
	opened, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if opened != nil {
			_ = unlockSchedulerFile(opened)
			_ = opened.Close()
		}
	}()
	if err = trySchedulerFileLock(opened); err != nil {
		return nil, r.incomplete("registration is still in progress or directory locking is unavailable; retry after it exits")
	}
	held, err := opened.Stat()
	if err != nil {
		return nil, err
	}
	current, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(named, held) || !os.SameFile(current, held) {
		return nil, fmt.Errorf("worker registration directory changed")
	}
	r, err = inspectWorkerRegistration(id, root, scope, rebind)
	if err != nil {
		return nil, err
	}
	if !r.retry {
		op := make([]byte, 16)
		if _, err = rand.Read(op); err != nil {
			return nil, err
		}
		r.intent.OperationID = hex.EncodeToString(op)
		raw, encodeErr := json.Marshal(r.intent)
		if encodeErr != nil {
			return nil, encodeErr
		}
		if err = atomicWorkerState(r.markerPath, append(raw, '\n'), "marker"); err != nil {
			return nil, r.incomplete("pending marker publication did not complete")
		}
		_, r.markerInfo, err = readWorkerRegistrationIntent(r.markerPath, id)
		if err != nil {
			return nil, err
		}
	}
	r.directory = opened
	opened = nil
	return r, nil
}

func atomicWorkerState(path string, raw []byte, kind string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".worker-"+kind+"-*")
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return err
	}
	temp := f.Name()
	defer func() { _ = f.Close(); _ = os.Remove(temp) }()
	if err = workerRegistrationCheckpoint(kind + "-temp-created"); err != nil {
		return err
	}
	if _, err = f.Write(raw); err != nil {
		return err
	}
	if err = workerRegistrationCheckpoint(kind + "-temp-written"); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = workerRegistrationCheckpoint(kind + "-temp-synced"); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(temp, path); err != nil {
		return err
	}
	if err = workerRegistrationCheckpoint(kind + "-renamed"); err != nil {
		return err
	}
	if err = syncWorkerRegistrationDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return workerRegistrationCheckpoint(kind + "-synced")
}
func syncWorkerRegistrationDirectory(path string) (err error) {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	return dir.Sync()
}
func (r *workerRegistration) complete() error {
	intent, info, err := readWorkerRegistrationIntent(r.markerPath, r.intent.WorkerID)
	if err != nil || intent == nil || !os.SameFile(info, r.markerInfo) || intent.OperationID != r.intent.OperationID {
		return r.incomplete("pending record changed before finalisation")
	}
	if err = os.Remove(r.markerPath); err != nil {
		return r.incomplete("pending marker removal failed")
	}
	if err = workerRegistrationCheckpoint("marker-cleared"); err != nil {
		return r.incomplete("completion durability unknown; local credential, pin and pointer were finalised")
	}
	if err = syncWorkerRegistrationDirectory(filepath.Dir(r.markerPath)); err != nil {
		return r.incomplete("completion durability unknown; local credential, pin and pointer were finalised")
	}
	if err = workerRegistrationCheckpoint("marker-clear-synced"); err != nil {
		return r.incomplete("completion reporting interrupted after finalisation")
	}
	return nil
}
