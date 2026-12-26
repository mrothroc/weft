package maintenance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Interest identifies a root and any owner-certified source identities. Without
// source identities it remains unclassified and blocks every intent. Aliases
// must be included before publishing an intent. This index
// provides denial only; it never grants access to a source or an owner session.
type Interest struct {
	Root    string
	Aliases []string
	Sources []string
}

// Intent is the immutable whole-plan exclusion, retained after its lock closes.
// Removing an intent is deliberately not part of this startup API.
type Intent struct {
	ID        string
	Digest    string
	Interests []Interest
}

// Refusal means enrollment or readiness could not be proved. Session identifies
// the blocking intent when known; a caller must not interpret refusal as drain.
type Refusal struct {
	Session string
	Reason  string
}

func (e *Refusal) Error() string {
	return fmt.Sprintf("maintenance coordination refused: %s (intent %s)", e.Reason, e.Session)
}
func refuse(id, reason string) error { return &Refusal{Session: id, Reason: reason} }

// Registry owns only private deny/evidence files, never business authority.
// Its global lock protects short index updates, never process joins or RPCs.
type Registry struct {
	directory string
	// replaced observes the real atomic replacement boundary in package tests.
	replaced func()
	// Hooks distinguish attempted replacement from acknowledged persistence in tests.
	beforeDirectorySync func() error
	persisted           func()
}
type cohortRecord struct {
	PID       int
	ID        string
	Nonce     string
	Identity  procidentity.Identity
	Role      string
	Interests []Interest
	Parent    string
	Pending   bool
	Closing   bool
	Finished  bool
	// InFlight retains legacy denial evidence; new leases count calls locally.
	InFlight uint64
}
type cohortIndex struct {
	Version int
	Intents map[string]Intent
	Cohorts map[string]cohortRecord
}

// NewRegistry opens a private coordinator directory in the caller's effective
// runtime scope. Owner-store fences remain independent of the runtime index.
func NewRegistry(directory string) (*Registry, error) {
	if !filepath.IsAbs(directory) {
		return nil, refuse("", "relative index directory")
	}
	if filepath.Clean(directory) != directory {
		return nil, refuse("", "unclean index directory")
	}
	if err := runtimepath.EnsurePrivateDirectory(directory); err != nil {
		return nil, fmt.Errorf("%w: %w", refuse("", "index directory unavailable"), err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, refuse("", "index directory is not private")
	}
	return &Registry{directory: directory}, nil
}

func normalizeInterest(i Interest) (Interest, error) {
	roots := append([]string{i.Root}, i.Aliases...)
	for n, p := range roots {
		if !filepath.IsAbs(p) {
			return Interest{}, refuse("", "unclassified root")
		}
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			// Unclassified starters can precede creation of their root. They remain
			// globally blocking; only owner-certified interests require resolution.
			if len(i.Sources) != 0 {
				return Interest{}, refuse("", "unclassified root: "+err.Error())
			}
			resolved = p
		}
		roots[n] = filepath.Clean(resolved)
	}
	for _, s := range i.Sources {
		if s == "" {
			return Interest{}, refuse("", "empty source identity")
		}
	}
	slices.Sort(roots)
	roots = slices.Compact(roots)
	i.Root = roots[0]
	i.Aliases = slices.Clone(roots[1:])
	i.Sources = slices.Clone(i.Sources)
	slices.Sort(i.Sources)
	i.Sources = slices.Compact(i.Sources)
	return i, nil
}
func interestsOverlap(a, b Interest) bool {
	for _, x := range append([]string{a.Root}, a.Aliases...) {
		for _, y := range append([]string{b.Root}, b.Aliases...) {
			if x == y {
				return true
			}
		}
	}
	for _, x := range a.Sources {
		if slices.Contains(b.Sources, x) {
			return true
		}
	}
	return false
}
func checkIntents(index *cohortIndex, i Interest) error {
	for id, intent := range index.Intents {
		if len(i.Sources) == 0 {
			return refuse(id, "source identity not certified")
		}
		for _, target := range intent.Interests {
			if interestsOverlap(i, target) {
				return refuse(id, "root or source excluded")
			}
		}
	}
	return nil
}

func (r *Registry) update(ctx context.Context, fn func(*cohortIndex) error) error {
	return r.updateDurable(ctx, false, fn)
}

// Keep coordinator lock errors and refusals from the mutation callback intact.
func (r *Registry) enrollmentError(target string, cause error) error {
	if !errors.Is(cause, os.ErrPermission) && !errors.Is(cause, syscall.EROFS) {
		return cause
	}
	return fmt.Errorf("maintenance intent journal under the runtime root %q cannot update %q: %w. Before launch, create %q as the lane user with mode 0700 and add only that directory to sandbox writable roots", filepath.Dir(r.directory), filepath.Join(r.directory, target), cause, r.directory)
}

func (r *Registry) updateDurable(ctx context.Context, force bool, fn func(*cohortIndex) error) error {
	root, err := os.OpenRoot(r.directory)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	unlock, err := lockCohortFile(ctx, root, "enrollment.lock")
	if err != nil {
		return r.enrollmentError("enrollment.lock", err)
	}
	defer unlock()
	index, err := readCohortIndex(root)
	if err != nil {
		return err
	}
	before, readErr := root.ReadFile("index.json")
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if err = fn(&index); err != nil {
		return err
	}
	// Completed leases are not historical authority. Missing old lease ids still
	// refuse late calls; only live/pending interests and immutable intents persist.
	for id, record := range index.Cohorts {
		if record.Finished {
			delete(index.Cohorts, id)
		}
	}
	body, err := json.Marshal(index)
	if len(body) > 8<<20 {
		return refuse("", "index capacity exceeded")
	}
	if err != nil {
		return err
	}
	if !force && bytes.Equal(before, body) {
		info, err := root.Lstat("index.json")
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
			return nil
		}
	}
	name := "index-" + uuid.NewString() + ".tmp"
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return r.enrollmentError("index.json", err)
	}
	defer func() { _ = root.Remove(name) }()
	_, writeErr := out.Write(body)
	syncErr := out.Sync()
	closeErr := out.Close()
	if err = errors.Join(writeErr, syncErr, closeErr); err != nil {
		return r.enrollmentError("index.json", err)
	}
	if err = root.Rename(name, "index.json"); err != nil {
		return r.enrollmentError("index.json", err)
	}
	if r.replaced != nil {
		r.replaced()
	}
	dir, err := root.Open(".")
	if err != nil {
		return r.enrollmentError("index.json", err)
	}
	if r.beforeDirectorySync != nil {
		if err := r.beforeDirectorySync(); err != nil {
			return r.enrollmentError("index.json", errors.Join(err, dir.Close()))
		}
	}
	err = errors.Join(dir.Sync(), dir.Close())
	if err == nil && r.persisted != nil {
		r.persisted()
	}
	return r.enrollmentError("index.json", err)
}

// IntentLock holds ordered invocation locks. Close releases only those locks;
// the published exclusion remains durable across crashes and lost replies.
type IntentLock struct {
	registry *Registry
	intent   Intent
	release  []func()
	mu       sync.Mutex
	closed   bool
}

func (r *Registry) Acquire(ctx context.Context, intent Intent) (*IntentLock, error) {
	if !nativeCohortsSupported() {
		return nil, refuse(intent.ID, "native cohort evidence unavailable")
	}
	if intent.ID == "" || intent.Digest == "" || len(intent.Interests) == 0 {
		return nil, refuse(intent.ID, "incomplete plan")
	}
	intent.Interests = slices.Clone(intent.Interests)
	for n, i := range intent.Interests {
		if len(i.Sources) == 0 {
			return nil, refuse(intent.ID, "plan source identity not certified")
		}
		normalized, err := normalizeInterest(i)
		if err != nil {
			return nil, err
		}
		intent.Interests[n] = normalized
	}
	keys := coordinatorKeys(intent)
	lock := &IntentLock{registry: r, intent: intent}
	root, err := os.OpenRoot(r.directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for _, key := range keys {
		digest := sha256.Sum256([]byte(key))
		release, err := lockCohortFile(ctx, root, "coordinator-"+hex.EncodeToString(digest[:])+".lock")
		if err != nil {
			_ = lock.Close()
			return nil, err
		}
		lock.release = append(lock.release, release)
	}
	return lock, nil
}
func (l *IntentLock) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	for n := len(l.release) - 1; n >= 0; n-- {
		l.release[n]()
	}
	return nil
}
func (l *IntentLock) Publish(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return refuse(l.intent.ID, "coordinator lock closed")
	}
	return l.registry.update(ctx, func(index *cohortIndex) error {
		if previous, ok := index.Intents[l.intent.ID]; ok {
			a, _ := json.Marshal(previous)
			b, _ := json.Marshal(l.intent)
			if string(a) != string(b) {
				return refuse(l.intent.ID, "plan changed")
			}
			return nil
		}
		for _, i := range l.intent.Interests {
			if err := checkIntents(index, i); err != nil {
				return err
			}
		}
		index.Intents[l.intent.ID] = l.intent
		return nil
	})
}

// Census is independent native observation, not a substitute for closing and
// joining enrolled callers. Unknown open handles and unproven drains block M0.
// Only an owner of a complete native census may supply Complete.
type Census struct {
	Complete  bool
	Unknown   []string
	Processes []execproc.ProcessEvidence
}

// CheckQuiescent is a denial predicate, never an owner certificate. The parent
// must obtain fresh independent process and open-handle evidence under the live
// intent before installing any owner fence; an empty registry proves nothing.
func (l *IntentLock) CheckQuiescent(ctx context.Context, census Census) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || !census.Complete || len(census.Unknown) != 0 {
		return refuse(l.intent.ID, "incomplete independent census")
	}
	for _, p := range census.Processes {
		if !p.DrainKnown || (!p.Joined && !p.NotStarted) {
			return refuse(l.intent.ID, "unproven process drain")
		}
	}
	return l.registry.update(ctx, func(index *cohortIndex) error {
		if current, ok := index.Intents[l.intent.ID]; !ok {
			return refuse(l.intent.ID, "intent not published")
		} else {
			a, _ := json.Marshal(current)
			b, _ := json.Marshal(l.intent)
			if string(a) != string(b) {
				return refuse(l.intent.ID, "plan changed")
			}
		}
		for _, record := range index.Cohorts {
			for _, i := range record.Interests {
				if len(i.Sources) == 0 && (!record.Finished || record.InFlight != 0 || record.Pending) {
					return refuse(l.intent.ID, "unclassified cohort: "+record.ID)
				}
				for _, target := range l.intent.Interests {
					if interestsOverlap(i, target) && (!record.Finished || record.InFlight != 0 || record.Pending) {
						return refuse(l.intent.ID, "cohort not drained: "+record.ID)
					}
				}
			}
		}
		return nil
	})
}

// Lease binds pending starts and in-flight root interests to a real process
// birth and fresh nonce. It confers no source effect authority.
type Lease struct {
	registry *Registry
	record   cohortRecord
	activity *cohortActivity
}

func (r *Registry) Enroll(ctx context.Context, i Interest, role string, pending bool, parent string) (*Lease, error) {
	i, err := normalizeInterest(i)
	if err != nil {
		return nil, err
	}
	if role == "" {
		return nil, refuse("", "missing cohort role")
	}
	identity, err := procidentity.Capture(ctx, os.Getpid())
	if err != nil {
		return nil, err
	}
	record := cohortRecord{ID: uuid.NewString(), Nonce: uuid.NewString(), Identity: identity, PID: os.Getpid(), Role: role, Interests: []Interest{i}, Pending: pending, Parent: parent}
	err = r.update(ctx, func(index *cohortIndex) error {
		if err := checkIntents(index, i); err != nil {
			return err
		}
		if parent != "" {
			p, ok := index.Cohorts[parent]
			if !ok || !p.Pending || p.Closing {
				return refuse("", "invalid pending parent")
			}
		}
		index.Cohorts[record.ID] = record
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &Lease{registry: r, record: record, activity: newCohortActivity()}, nil
}
func (l *Lease) change(ctx context.Context, fn func(*cohortIndex, *cohortRecord) error) error {
	if err := l.activity.lock(ctx); err != nil {
		return err
	}
	defer l.activity.unlock()
	return l.changeLocked(ctx, fn)
}

func (l *Lease) changeLocked(ctx context.Context, fn func(*cohortIndex, *cohortRecord) error) error {
	finished := false
	err := l.registry.updateDurable(ctx, l.activity.needsDurability, func(index *cohortIndex) error {
		record, ok := index.Cohorts[l.record.ID]
		if !ok || record.Nonce != l.record.Nonce || record.PID != l.record.PID || !record.Identity.Matches(l.record.Identity) {
			return refuse("", "cohort identity changed")
		}
		if record.InFlight != 0 {
			return refuse("", "foreign in-flight evidence")
		}
		if err := fn(index, &record); err != nil {
			return err
		}
		if record.Closing {
			l.activity.closing = true
		}
		finished = record.Finished
		index.Cohorts[record.ID] = record
		return nil
	})
	// Readable bytes after a failed rename/sync are not an acknowledgment.
	// Keep this obligation on the shared lease until a full replacement succeeds.
	l.activity.needsDurability = err != nil
	if err == nil && finished {
		l.activity.finished = true
	}
	return err
}
func (l *Lease) join(ctx context.Context, i Interest, directory string) error {
	i, err := normalizeInterest(i)
	if err != nil {
		return err
	}
	if err = l.activity.lock(ctx); err != nil {
		return err
	}
	defer l.activity.unlock()
	if l.activity.closing || l.activity.finished {
		return errHostCohortInactive
	}
	if l.activity.poison != nil {
		return l.activity.poison
	}
	return l.changeLocked(ctx, func(index *cohortIndex, record *cohortRecord) error {
		if record.Closing || record.Finished {
			return errHostCohortInactive
		}
		if record.Pending {
			return refuse("", "cohort intake closed")
		}
		if directory != l.registry.directory {
			return refuse("", "cohort runtime changed")
		}
		if err := checkIntents(index, i); err != nil {
			return err
		}
		retainInterest(record, i)
		return nil
	})
}

func retainInterest(record *cohortRecord, i Interest) {
	for _, existing := range record.Interests {
		if existing.Root == i.Root && slices.Equal(existing.Aliases, i.Aliases) && slices.Equal(existing.Sources, i.Sources) {
			return
		}
	}
	record.Interests = append(record.Interests, i)
}

func (l *Lease) Enter(ctx context.Context, i Interest) (func() error, error) {
	i, err := normalizeInterest(i)
	if err != nil {
		return nil, err
	}
	if err = l.activity.lock(ctx); err != nil {
		return nil, err
	}
	defer l.activity.unlock()
	a := l.activity
	if a.closing || a.finished {
		return nil, refuse("", "cohort intake closed")
	}
	if a.poison != nil {
		return nil, a.poison
	}
	if a.inFlight == ^uint64(0) {
		return nil, refuse("", "in-flight counter exhausted")
	}
	err = l.changeLocked(ctx, func(index *cohortIndex, record *cohortRecord) error {
		if record.Closing || record.Finished || record.Pending {
			return refuse("", "cohort intake closed")
		}
		if err := checkIntents(index, i); err != nil {
			return err
		}
		retainInterest(record, i)
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.inFlight++
	var once sync.Once
	var finishErr error
	return func() error {
		once.Do(func() {
			if err := a.lock(context.Background()); err != nil {
				finishErr = err
				return
			}
			defer a.unlock()
			if a.inFlight == 0 {
				a.poison = refuse("", "in-flight counter underflow")
				finishErr = a.poison
				return
			}
			a.inFlight--
		})
		return finishErr
	}, nil
}
func (l *Lease) CloseIntake(ctx context.Context) error {
	if err := l.activity.lock(ctx); err != nil {
		return err
	}
	defer l.activity.unlock()
	l.activity.closing = true
	return l.changeLocked(ctx, func(_ *cohortIndex, r *cohortRecord) error { r.Closing = true; return nil })
}

// finishJoined is called only after the final owning lifetime releases its
// handles. Live work or a pending start still requires the separate closing
// record and bounded wait; elapsed time never supplies drain evidence.
func (l *Lease) finishJoined(ctx context.Context) error {
	if err := l.activity.lock(ctx); err != nil {
		return err
	}
	a := l.activity
	a.closing = true
	ready := false
	err := l.changeLocked(ctx, func(_ *cohortIndex, r *cohortRecord) error {
		if a.poison != nil {
			return a.poison
		}
		r.Closing = true
		ready = !r.Pending && a.inFlight == 0
		if ready {
			r.Finished = true
		}
		return nil
	})
	a.unlock()
	if err != nil || ready {
		return err
	}
	return l.Wait(ctx)
}

func (l *Lease) Wait(ctx context.Context) error {
	for {
		if err := l.activity.lock(ctx); err != nil {
			return err
		}
		a := l.activity
		ready := false
		err := l.changeLocked(ctx, func(_ *cohortIndex, r *cohortRecord) error {
			if a.poison != nil {
				return a.poison
			}
			if !r.Closing || r.Pending {
				return refuse("", "intake or pending start not closed")
			}
			ready = a.inFlight == 0
			if ready {
				r.Finished = true
			}
			return nil
		})
		a.unlock()
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
func (l *Lease) HandOff(ctx context.Context, child string) error {
	return l.change(ctx, func(index *cohortIndex, r *cohortRecord) error {
		c, ok := index.Cohorts[child]
		if !r.Pending || !ok || c.Parent != r.ID || c.Pending || c.Closing || l.activity.inFlight != 0 || l.activity.poison != nil {
			return refuse("", "child not enrolled")
		}
		for _, required := range r.Interests {
			covered := false
			for _, have := range c.Interests {
				if coversInterest(have, required) {
					covered = true
					break
				}
			}
			if !covered {
				return refuse("", "child did not retain pending interests")
			}
		}
		live, err := procidentity.Probe(c.PID)
		if err != nil || !c.Identity.Matches(live) {
			return refuse("", "child birth unverifiable")
		}
		r.Pending = false
		r.Closing = true
		r.Finished = true
		return nil
	})
}
func (r *Registry) WithStart(ctx context.Context, i Interest, role string, fn func(context.Context) error) error {
	lease, err := r.Enroll(ctx, i, role, false, "")
	if err != nil {
		return err
	}
	effectErr := fn(ctx)
	closeErr := lease.CloseIntake(context.Background())
	waitErr := lease.Wait(context.Background())
	return errors.Join(effectErr, closeErr, waitErr)
}

func coversInterest(have, required Interest) bool {
	roots := append([]string{have.Root}, have.Aliases...)
	for _, root := range append([]string{required.Root}, required.Aliases...) {
		if !slices.Contains(roots, root) {
			return false
		}
	}
	for _, source := range required.Sources {
		if !slices.Contains(have.Sources, source) {
			return false
		}
	}
	return true
}
