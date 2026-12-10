//go:build darwin || linux

package runtimepath

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"
	"wefthq.dev/weft/core/jsonstrict"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

const (
	MaxOwnerRecordBytes = 8192
	OwnerWorkspace      = "workspace"
	OwnerEffectLock     = "effect-lock"
)

// OwnerProcess is non-secret identity evidence, never execution authority.
type OwnerProcess struct {
	PID   int    `json:"pid"`
	Birth string `json:"birth"`
	Exe   string `json:"exe"`
}

type OwnerTarget struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

// OwnerRecord is the only operator-side file content the isolation gate reads.
// Paths are restricted to exact allocations or native effect-lock names.
type OwnerRecord struct {
	Version   int           `json:"version"`
	ID        string        `json:"id"`
	Owner     OwnerProcess  `json:"owner"`
	ParentPID int           `json:"parent_pid,omitempty"`
	Parent    *OwnerProcess `json:"parent,omitempty"`
	Targets   []OwnerTarget `json:"targets"`
}

type OwnerFile struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

type RegisteredOwner struct {
	Record OwnerRecord `json:"record"`
	Path   string      `json:"path"`
	File   OwnerFile   `json:"file"`
}

type OwnerRegistration struct {
	layout Layout
	view   RegisteredOwner
}

func validHex(value string, bytes int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == bytes && value == strings.ToLower(value)
}

func validOwnerTarget(target OwnerTarget) bool {
	parts := strings.Split(target.Path, "/")
	switch target.Kind {
	case OwnerWorkspace:
		return len(parts) == 3 && parts[0] == "workspaces" && validHex(parts[1], 32) && validHex(parts[2], 16)
	case OwnerEffectLock:
		return len(parts) == 2 && parts[0] == "adhoc-effect-locks" && strings.HasSuffix(parts[1], ".lock") && validHex(strings.TrimSuffix(parts[1], ".lock"), 32)
	default:
		return false
	}
}

func (r OwnerRecord) Validate() error {
	parsed, err := timefmt.Parse(r.Owner.Birth)
	if (r.Version != 1 && r.Version != 2) || !validHex(r.ID, 16) || r.Owner.PID <= 1 || err != nil || r.Owner.Exe == "" || !filepath.IsAbs(r.Owner.Exe) || len(r.Targets) == 0 || len(r.Targets) > 2 {
		return errors.New("invalid runtime owner metadata")
	}
	if parsed.IsZero() {
		return errors.New("missing owner birth")
	}
	if r.Version == 1 && (r.ParentPID != 0 || r.Parent != nil) {
		return errors.New("version 1 owner cannot carry parent evidence")
	}
	if r.Version == 2 {
		if r.ParentPID <= 0 || timefmt.Format(parsed) != r.Owner.Birth {
			return errors.New("invalid creator parent topology")
		}
		if r.Parent != nil {
			birth, err := timefmt.Parse(r.Parent.Birth)
			if r.Parent.PID != r.ParentPID || err != nil || birth.IsZero() || timefmt.Format(birth) != r.Parent.Birth || r.Parent.Exe == "" || !filepath.IsAbs(r.Parent.Exe) {
				return errors.New("invalid recorded parent identity")
			}
		}
	}
	seen := map[string]bool{}
	for _, target := range r.Targets {
		if !validOwnerTarget(target) || target.Inode == 0 || seen[target.Path] {
			return errors.New("invalid or repeated owner target")
		}
		seen[target.Path] = true
	}
	return nil
}

// openPhysicalDirectory refuses symlinks in every component, including ancestors.
func openPhysicalDirectory(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("runtime path must be absolute and clean")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "" {
			continue
		}
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if e != nil {
			return nil, e
		}
		fd = next
	}
	return descriptorFile(fd, path)
}

func ownerDirectory(layout Layout, create bool) (*os.File, error) {
	root, err := openPhysicalDirectory(layout.Root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(layout.RuntimeOwners())
	if create {
		if err := unix.Mkdirat(nativeDescriptor(root), name, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, err
		}
	}
	fd, err := unix.Openat(nativeDescriptor(root), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file, err := descriptorFile(fd, layout.RuntimeOwners())
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || info.Mode().Perm() != 0700 || !rootOwnedByUser(info) {
		_ = file.Close()
		return nil, errors.Join(err, errors.New("owner metadata directory must be private and user-owned"))
	}
	return file, nil
}

func inspectOwnerTarget(layout Layout, target OwnerTarget) (OwnerFile, error) {
	if !validOwnerTarget(target) {
		return OwnerFile{}, errors.New("invalid owner target")
	}
	path := filepath.Join(layout.Root, filepath.FromSlash(target.Path))
	parent, err := openPhysicalDirectory(filepath.Dir(path))
	if err != nil {
		return OwnerFile{}, err
	}
	defer func() { _ = parent.Close() }()
	var info unix.Stat_t
	if err := unix.Fstatat(nativeDescriptor(parent), filepath.Base(path), &info, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return OwnerFile{}, err
	}
	kind := info.Mode & unix.S_IFMT
	permission := info.Mode & 0777
	if (target.Kind == OwnerWorkspace && (kind != unix.S_IFDIR || permission != 0700)) || (target.Kind == OwnerEffectLock && (kind != unix.S_IFREG || permission != 0600)) || int64(info.Uid) != int64(os.Geteuid()) {
		return OwnerFile{}, errors.New("owner target must be a physical user-owned allocation or lock")
	}
	return statIdentity(info), nil
}

// RegisterOwner records only existing, physically pinned targets. For a native
// lock, Path names the lock; the gate also checks its same-inode .anchor.
func RegisterOwner(ctx context.Context, layout Layout, targets ...OwnerTarget) (_ *OwnerRegistration, resultErr error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, fmt.Errorf("allocate runtime owner record under %q: %w", layout.RuntimeOwners(), err)
	}
	id := hex.EncodeToString(random[:])
	recordPath := filepath.Join(layout.RuntimeOwners(), id+".json")
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("register runtime owner %q: %w", recordPath, resultErr)
		}
	}()
	owner, ppid, parent, err := captureOwnerEvidence(ctx, os.Getpid(), ownerCapturePorts{capture: procidentity.Capture, live: procidentity.Probe, topology: (procidentity.ExecutionProbe{}).Capture})
	if err != nil {
		return nil, err
	}
	record := OwnerRecord{Version: 2, ID: id, Owner: owner, ParentPID: ppid, Parent: parent, Targets: append([]OwnerTarget(nil), targets...)}
	for i, target := range record.Targets {
		info, err := inspectOwnerTarget(layout, target)
		if err != nil {
			return nil, err
		}
		if target.Inode != 0 && (target.Device != info.Device || target.Inode != info.Inode) {
			return nil, errors.New("owner target changed from pinned inode")
		}
		record.Targets[i].Device, record.Targets[i].Inode = info.Device, info.Inode
	}
	if err := record.Validate(); err != nil {
		return nil, err
	}
	directory, err := ownerDirectory(layout, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = directory.Close() }()
	data, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxOwnerRecordBytes {
		return nil, errors.New("owner metadata exceeds size limit")
	}
	name := record.ID + ".json"
	pending := ".pending-" + record.ID
	fd, err := unix.Openat(nativeDescriptor(directory), pending, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	file, err := descriptorFile(fd, pending)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Unlinkat(nativeDescriptor(directory), pending, 0) }()
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	var native unix.Stat_t
	statErr := unix.Fstat(nativeDescriptor(file), &native)
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, statErr, closeErr); err != nil {
		return nil, err
	}
	if err := unix.Linkat(nativeDescriptor(directory), pending, nativeDescriptor(directory), name, 0); err != nil {
		return nil, err
	}
	view := RegisteredOwner{Record: record, Path: filepath.ToSlash(filepath.Join(filepath.Base(layout.RuntimeOwners()), name)), File: statIdentity(native)}
	return &OwnerRegistration{layout: layout, view: view}, nil
}

// ReadOwners reads only published metadata records; it never opens target artifacts.
// Pending publications grant no ownership and remain ordinary snapshot entries.
func ReadOwners(layout Layout) ([]RegisteredOwner, error) {
	directory, err := ownerDirectory(layout, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = directory.Close() }()
	names, err := directory.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var result []RegisteredOwner
	for _, name := range names {
		if strings.HasPrefix(name, ".pending-") && validHex(strings.TrimPrefix(name, ".pending-"), 16) {
			continue
		}
		record, err := readOwner(directory, name)
		if err != nil {
			return nil, fmt.Errorf("read runtime owner %s: %w", name, err)
		}
		result = append(result, record)
	}
	return result, nil
}

func readOwner(directory *os.File, name string) (RegisteredOwner, error) {
	var view RegisteredOwner
	if !strings.HasSuffix(name, ".json") || !validHex(strings.TrimSuffix(name, ".json"), 16) {
		return view, errors.New("unknown owner metadata entry")
	}
	fd, err := unix.Openat(nativeDescriptor(directory), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return view, err
	}
	file, err := descriptorFile(fd, name)
	if err != nil {
		return view, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return view, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !rootOwnedByUser(info) || info.Size() > MaxOwnerRecordBytes {
		return view, errors.New("owner record must be a bounded private regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxOwnerRecordBytes+1))
	if err != nil {
		return view, err
	}
	if len(data) > MaxOwnerRecordBytes {
		return view, errors.New("owner record too large")
	}
	if err := jsonstrict.Decode(data, &view.Record); err != nil {
		return view, err
	}

	if err := view.Record.Validate(); err != nil {
		return view, err
	}
	if view.Record.ID+".json" != name {
		return view, errors.New("owner registration name mismatch")
	}
	after, err := file.Stat()
	if err != nil {
		return view, err
	}
	if info.Size() != after.Size() || info.ModTime() != after.ModTime() {
		return view, errors.New("owner record changed during read")
	}
	var native unix.Stat_t
	if err := unix.Fstat(nativeDescriptor(file), &native); err != nil {
		return view, err
	}
	view.Path = filepath.ToSlash(filepath.Join(filepath.Base(directory.Name()), name))
	view.File = statIdentity(native)
	return view, nil
}

// Remove only unlinks this exact registration, never its artifacts or directory.
func (r *OwnerRegistration) Remove() error {
	directory, err := ownerDirectory(r.layout, false)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	current, err := readOwner(directory, filepath.Base(r.view.Path))
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, r.view) {
		return errors.New("owner registration changed before removal")
	}
	return unix.Unlinkat(nativeDescriptor(directory), filepath.Base(r.view.Path), 0)
}

// LiveIdentity converts the metadata birth using the shared timestamp decoder.
func (r OwnerRecord) LiveIdentity() (procidentity.Identity, error) {
	birth, err := timefmt.Parse(r.Owner.Birth)
	return procidentity.Identity{StartedAt: birth, Exe: r.Owner.Exe}, err
}

// Native descriptors are nonnegative signed ints; invalid/closed files fail closed.
func nativeDescriptor(file *os.File) int {
	fd := file.Fd()
	if fd > math.MaxInt32 {
		return -1
	}
	return int(fd)
}

func descriptorFile(fd int, path string) (*os.File, error) {
	if fd < 0 {
		return nil, errors.New("invalid runtime metadata descriptor")
	}
	return os.NewFile(uintptr(fd), path), nil
}

func statIdentity(info unix.Stat_t) OwnerFile {
	// Darwin dev_t is a signed kernel bitfield; Python renders its unsigned bits.
	device := uint64(info.Dev) // #nosec G115 -- preserve the kernel device bits; normalize Darwin below.
	if runtime.GOOS == "darwin" {
		device &= math.MaxUint32
	}
	return OwnerFile{Device: device, Inode: uint64(info.Ino)}
}

// ownerWriterLayout preserves the managed writer's established default-root
// normalization. Gate readers never call this and still refuse filesystem aliases.
func ownerWriterLayout(layout Layout) (Layout, error) {
	if !layout.Overridden {
		physical, err := executor.CanonicalWorktreePath(layout.Root)
		if err != nil {
			return Layout{}, err
		}
		layout.Root = filepath.FromSlash(physical)
	}
	return layout, nil
}

// RegisterEffectLockOwner observes an already-created lock and its verified
// native anchor. The published inode must match held, and callers must deny the
// effect on failure and recheck both native names after publication.
func RegisterEffectLockOwner(ctx context.Context, layout Layout, path string, held *os.File) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("register effect-lock owner record under %q for %q: %w", layout.RuntimeOwners(), path, resultErr)
		}
	}()
	if held == nil {
		return errors.New("missing held effect lock")
	}
	var native unix.Stat_t
	if err := unix.Fstat(nativeDescriptor(held), &native); err != nil {
		return err
	}
	expected := statIdentity(native)
	physical, err := ownerWriterLayout(layout)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(physical.Root, path)
	if err != nil {
		return err
	}
	_, err = RegisterOwner(ctx, physical, OwnerTarget{Kind: OwnerEffectLock, Path: filepath.ToSlash(relative), Device: expected.Device, Inode: expected.Inode})
	return err
}

type ownerCapturePorts struct {
	capture  func(context.Context, int) (procidentity.Identity, error)
	live     func(int) (procidentity.Identity, error)
	topology func(context.Context, int) (execproc.ProcessIdentity, error)
	// budget overrides ownerProbeBudget for tests; zero uses the package default.
	budget time.Duration
}

// Owner evidence uses one deadline per probe instead of one shared budget. A
// single slow probe (in particular the waiting capture of an optional parent)
// can no longer consume the budget the mandatory creator checks need, and a
// mandatory timeout names the probe that stalled.
const (
	// ownerCaptureBudget is the pre-existing aggregate backstop, unchanged at
	// 5 s. Per-probe budgets are the operative bound; this only caps the
	// non-probe filesystem work and a pathological run where every probe is slow.
	ownerCaptureBudget = 5 * time.Second
	// ownerProbeBudget bounds one identity probe. Measured p99 for
	// procidentity.Capture, the ExecutionProbe topology capture and
	// procidentity.Probe stayed below 1 ms on an idle host and below 4 ms with
	// concurrent Go builds and process churn (load average near 50, n=25 per
	// probe per condition). One second is hundreds of times that measured tail:
	// enough for a starved scheduler, while still leaving the other mandatory
	// probes time and naming the one that stalled.
	ownerProbeBudget = time.Second
)

const (
	ownerProbeSelfCapture   = "procidentity.Capture"
	ownerProbeTopology      = "procidentity.ExecutionProbe.Capture"
	ownerProbeParentCapture = "procidentity.Capture (parent)"
)

// ownerProbeTimeoutError names the identity probe that reached its per-probe
// deadline. Mandatory probes stay fail-closed on it; the optional parent probe
// is recorded by pid only.
type ownerProbeTimeoutError struct {
	Probe string
	Cause error
}

func (e *ownerProbeTimeoutError) Error() string {
	return fmt.Sprintf("runtime owner %s probe exceeded its deadline", e.Probe)
}

func (e *ownerProbeTimeoutError) Unwrap() error {
	return errors.Join(context.DeadlineExceeded, e.Cause)
}

func (p ownerCapturePorts) probeBudget() time.Duration {
	if p.budget > 0 {
		return p.budget
	}
	return ownerProbeBudget
}

// ownerProbe runs one probe under its own bounded context. A caller
// cancellation is returned unchanged; a per-probe deadline is typed so the
// refusal records which probe was slow.
func ownerProbe[T any](ctx context.Context, budget time.Duration, name string, call func(context.Context) (T, error)) (T, error) {
	probeCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	value, err := call(probeCtx)
	if err == nil || ctx.Err() != nil || !errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
		return value, err
	}
	var zero T
	return zero, &ownerProbeTimeoutError{Probe: name, Cause: err}
}

func exactOwnerIdentity(want OwnerProcess, live procidentity.Identity) bool {
	return want.Exe != "" && live.Exe == want.Exe && !live.StartedAt.IsZero() && timefmt.Format(live.StartedAt) == want.Birth
}

// captureOwnerEvidence brackets parent capture with creator topology. Adoption
// completed before recording is not a historical fork-parent certificate.
func captureOwnerEvidence(ctx context.Context, pid int, ports ownerCapturePorts) (OwnerProcess, int, *OwnerProcess, error) {
	budget := ports.probeBudget()
	ctx, cancel := context.WithTimeout(ctx, ownerCaptureBudget)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return OwnerProcess{}, 0, nil, err
	}
	self, err := ownerProbe(ctx, budget, ownerProbeSelfCapture, func(probeCtx context.Context) (procidentity.Identity, error) {
		return ports.capture(probeCtx, pid)
	})
	if err != nil {
		return OwnerProcess{}, 0, nil, err
	}
	owner := OwnerProcess{PID: pid, Birth: timefmt.Format(self.StartedAt), Exe: self.Exe}
	before, err := ownerProbe(ctx, budget, ownerProbeTopology, func(probeCtx context.Context) (execproc.ProcessIdentity, error) {
		return ports.topology(probeCtx, pid)
	})
	if err != nil {
		return OwnerProcess{}, 0, nil, err
	}
	if self.StartedAt.IsZero() || self.Exe == "" || before.PID != pid || before.Birth != owner.Birth || before.Zombie || before.ParentPID <= 0 {
		return OwnerProcess{}, 0, nil, errors.New("creator topology is unverifiable")
	}
	// A parent that never executed (a forked shell running `( weft ... )`) gains
	// no exec identity by waiting, and the waiting capture would spend the whole
	// budget the mandatory creator checks below share. Record it by pid only. A
	// parent capture that exceeds its own probe budget is optional evidence too,
	// so its typed timeout is treated the same way.
	parent, parentErr := ports.live(before.ParentPID)
	if !errors.Is(parentErr, procidentity.ErrProcessNotExec) {
		parent, parentErr = ownerProbe(ctx, budget, ownerProbeParentCapture, func(probeCtx context.Context) (procidentity.Identity, error) {
			return ports.capture(probeCtx, before.ParentPID)
		})
	}
	parentLive, parentLiveErr := ports.live(before.ParentPID)
	after, err := ownerProbe(ctx, budget, ownerProbeTopology, func(probeCtx context.Context) (execproc.ProcessIdentity, error) {
		return ports.topology(probeCtx, pid)
	})
	if err != nil {
		return OwnerProcess{}, 0, nil, err
	}
	live, liveErr := ports.live(pid)
	if err := ctx.Err(); err != nil {
		return OwnerProcess{}, 0, nil, err
	}
	if after.PID != pid || after.Birth != owner.Birth || after.ParentPID != before.ParentPID || after.Zombie || liveErr != nil || !exactOwnerIdentity(owner, live) {
		return OwnerProcess{}, 0, nil, errors.Join(errors.New("creator identity or parent changed during registration"), liveErr)
	}
	wantParent := OwnerProcess{PID: before.ParentPID, Birth: timefmt.Format(parent.StartedAt), Exe: parent.Exe}
	if parentErr != nil || parentLiveErr != nil || parent.StartedAt.IsZero() || !filepath.IsAbs(parent.Exe) || !exactOwnerIdentity(wantParent, parentLive) {
		return owner, before.ParentPID, nil, nil
	}
	return owner, before.ParentPID, &wantParent, nil
}
