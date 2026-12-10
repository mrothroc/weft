package cliartifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
)

type sourceStamp struct {
	Identity digestIdentity
	Mode     os.FileMode
	Link     string
}
type sourceSnapshot struct {
	Paths   map[string]sourceStamp
	Ignored map[string]bool
}

var sourceProofs = struct {
	sync.Mutex
	snapshots map[string]sourceSnapshot
}{snapshots: map[string]sourceSnapshot{}}

// sourceWitness names the first stamp difference fresh observed, so a cache miss
// can be attributed instead of surfacing only as an unexplained sourceHashes rise.
// A witness is recorded in the same critical section as the miss it explains
// (validateSourceOnce holds sourceProofs across fresh, capture and digest), so a
// rise caused by a miss is always accompanied by one.
type sourceWitness struct {
	Seq      uint64
	Path     string
	Wanted   sourceStamp
	Observed sourceStamp
	Err      error
}

// sourceWitnessRetain bounds the witness history; the total keeps it monotonic.
const sourceWitnessRetain = 16

var sourceWitnessLog struct {
	sync.Mutex
	total  uint64
	recent []sourceWitness
}

func recordSourceWitness(w sourceWitness) {
	sourceWitnessLog.Lock()
	defer sourceWitnessLog.Unlock()
	sourceWitnessLog.total++
	w.Seq = sourceWitnessLog.total
	sourceWitnessLog.recent = append(sourceWitnessLog.recent, w)
	if n := len(sourceWitnessLog.recent); n > sourceWitnessRetain {
		sourceWitnessLog.recent = append(sourceWitnessLog.recent[:0], sourceWitnessLog.recent[n-sourceWitnessRetain:]...)
	}
}

func sourceWitnessTotal() uint64 {
	sourceWitnessLog.Lock()
	defer sourceWitnessLog.Unlock()
	return sourceWitnessLog.total
}

func sourceWitnessesSince(after uint64) []sourceWitness {
	sourceWitnessLog.Lock()
	defer sourceWitnessLog.Unlock()
	var out []sourceWitness
	for _, w := range sourceWitnessLog.recent {
		if w.Seq > after {
			out = append(out, w)
		}
	}
	return out
}

func stampSourcePath(path string) (sourceStamp, error) { return sourcePathStamp(path, true) }

// Capture uses opened descriptors. A hit compares cheap path metadata with
// that captured identity; any difference invokes the original full verifier.
// Binary/recipe proof keys always retain the opened-descriptor path above.
func sourcePathStamp(path string, opened bool) (sourceStamp, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return sourceStamp{Link: "absent"}, nil
	}
	if err != nil {
		return sourceStamp{}, err
	}
	if opened && info.Mode().IsRegular() {
		f, e := openDigestFile(path)
		if e != nil {
			return sourceStamp{}, e
		}
		info, e = f.Stat()
		_ = f.Close()
		if e != nil {
			return sourceStamp{}, e
		}
	}
	key, ok := digestFileIdentity(info)
	if !ok {
		return sourceStamp{}, errUncacheableIdentity
	}
	s := sourceStamp{Identity: key, Mode: info.Mode()}
	if info.Mode()&os.ModeSymlink != 0 {
		s.Link, err = filepath.EvalSymlinks(path)
		if err != nil {
			return sourceStamp{}, err
		}
		resolved, err := os.Stat(path)
		if err != nil {
			return sourceStamp{}, err
		}
		target, ok := digestFileIdentity(resolved)
		if !ok {
			return sourceStamp{}, errUncacheableIdentity
		}
		s.Link += fmt.Sprintf("/%v/%v", target, resolved.Mode())
	}
	return s, nil
}
func (s sourceSnapshot) fresh() bool {
	start := time.Now()
	defer func() { proofMetrics.sourceHintNanos.Add(time.Since(start).Nanoseconds()) }()
	proofMetrics.sourceHints.Add(int64(len(s.Paths)))
	for path, want := range s.Paths {
		got, err := sourcePathStamp(path, false)
		if err != nil || got != want {
			recordSourceWitness(sourceWitness{Path: path, Wanted: want, Observed: got, Err: err})
			return false
		}
	}
	return true
}

// Git remains the sole interpreter of local policy. Unsupported policy shapes
// simply retain full validation; they never qualify for a successful fast hit.
func captureSourceSnapshot(c BuildContext) (sourceSnapshot, error) {
	s := sourceSnapshot{Paths: map[string]sourceStamp{}, Ignored: map[string]bool{}}
	ctx := context.Background()
	config, err := c.SourceGit.output(ctx, c.Root, "config", "--local", "--list")
	if err != nil {
		return s, err
	}
	for _, line := range strings.Split(string(config), "\n") {
		key, _, _ := strings.Cut(line, "=")
		key = strings.ToLower(key)
		if strings.HasPrefix(key, "include") || key == "extensions.worktreeconfig" || key == "core.splitindex" || key == "core.sparsecheckout" || key == "core.sparsecheckoutcone" || key == "index.sparse" {
			return s, unsupported("source policy needs uncached validation")
		}
	}
	add := func(path string) error {
		st, e := stampSourcePath(path)
		if e == nil {
			s.Paths[path] = st
		}
		return e
	}
	for _, path := range []string{c.SourceGit.Path, c.SourceGit.Home} {
		if e := add(path); e != nil {
			return s, e
		}
	}
	shared, e := c.SourceGit.output(ctx, c.Root, "rev-parse", "--shared-index-path")
	if e != nil || strings.TrimSpace(string(shared)) != "" {
		return s, unsupported("source index needs uncached validation")
	}
	staged, e := c.SourceGit.output(ctx, c.Root, "ls-files", "--sparse", "--stage", "-z")
	if e != nil {
		return s, e
	}
	for _, entry := range strings.Split(string(staged), "\x00") {
		if entry != "" && !strings.HasPrefix(entry, "100644 ") && !strings.HasPrefix(entry, "100755 ") && !strings.HasPrefix(entry, "120000 ") && !strings.HasPrefix(entry, "160000 ") {
			return s, unsupported("source index shape needs uncached validation")
		}
	}
	for _, arg := range []string{"--absolute-git-dir", "--git-common-dir"} {
		raw, e := c.SourceGit.output(ctx, c.Root, "rev-parse", arg)
		if e != nil {
			return s, e
		}
		dir := trimSourceLineEnding(string(raw))
		if malformedSourcePath(dir) {
			return s, unsupported("source binding needs uncached validation")
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(c.Root, dir)
		}
		for _, rel := range []string{"config", "config.worktree", "index", "HEAD", "commondir", "info/exclude", "info/sparse-checkout"} {
			if e = add(filepath.Join(dir, rel)); e != nil {
				return s, e
			}
		}
		// Covers creation of index/config/exclude inputs which were absent at capture.
		for _, rel := range []string{".", "info"} {
			if e = add(filepath.Join(dir, rel)); e != nil {
				return s, e
			}
		}
	}
	excludes, e := c.SourceGit.output(ctx, c.Root, "config", "--path", "--get", "core.excludesFile")
	if e == nil {
		path := trimSourceLineEnding(string(excludes))
		if malformedSourcePath(path) {
			return s, unsupported("source excludes needs uncached validation")
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(c.Root, path)
		}
		if e = add(path); e != nil {
			return s, e
		}
	}
	if e != nil {
		var exit *exec.ExitError
		if !errors.As(e, &exit) || exit.ExitCode() != 1 {
			return s, e
		}
	}
	ignored, e := c.SourceGit.output(ctx, c.Root, "ls-files", "-z", "--others", "--ignored", "--directory", "--exclude-standard")
	if e != nil {
		return s, e
	}
	for _, name := range strings.Split(string(ignored), "\x00") {
		if strings.HasSuffix(name, "/") {
			s.Ignored[filepath.Clean(filepath.Join(c.Root, name))] = true
		}
	}
	names, e := c.SourceGit.names(ctx, c.Root)
	if e != nil {
		return s, e
	}
	for _, name := range strings.Split(string(names), "\x00") {
		if name != "" {
			if e = add(filepath.Join(c.Root, name)); e != nil {
				return s, e
			}
		}
	}
	e = filepath.WalkDir(c.Root, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if path != c.Root && d.Name() == ".git" {
			if e = add(path); e != nil {
				return e
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if e = add(path); e != nil {
				return e
			}
			if s.Ignored[path] {
				return filepath.SkipDir
			}
		}
		if d.Name() == ".gitignore" {
			return add(path)
		}
		return nil
	})
	return s, e
}
func validateSourceOnce(c BuildContext) error {
	proofMetrics.sourceValidations.Add(1)
	if c.SourceGit.Path == "" {
		source, err := sourceDigest(c.Root)
		if err != nil || source != c.SourceSHA {
			return unsupported("source changed after context capture")
		}
		return nil
	}
	if requireVerifiedContent() {
		return validateLinuxSource(c)
	}
	key := contextDigest(c)
	sourceProofs.Lock()
	defer sourceProofs.Unlock()
	if prior, ok := sourceProofs.snapshots[key]; ok && prior.fresh() {
		return nil
	}
	delete(sourceProofs.snapshots, key)
	before, err := captureSourceSnapshot(c)
	// A non-cacheable policy still executes exactly the full authoritative check.
	source, e := sourceDigestWithGit(context.Background(), c.Root, c.SourceGit)
	if e != nil || source != c.SourceSHA {
		return unsupported("source changed after context capture")
	}
	if err == nil {
		after, afterErr := captureSourceSnapshot(c)
		if afterErr == nil && stableSourceSnapshots(before, after) {
			sourceProofs.snapshots[key] = after
		}
	}
	return nil
}

const (
	sourceByteLimit = 64 << 20
	sourceViewLimit = 8192
)

type sourceByteFile struct {
	name string
	key  digestIdentity
	fileComparison
}

type sourceByteProof struct {
	roster   []byte
	dirs     map[string][]*sourceByteFile
	size     int
	files    int
	complete bool
}

func (p *sourceByteProof) retire() {
	for _, files := range p.dirs {
		for _, f := range files {
			f.retire()
		}
	}
}

func (p *sourceByteProof) capture(path string) ([]byte, error) {
	// #nosec G704 -- the path belongs to the existing Git-selected source roster and is opened with the same semantics as its authoritative os.ReadFile.
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	key, native := digestFileIdentity(info)
	if !native || !info.Mode().IsRegular() || info.Size() > int64(sourceByteLimit-p.size) || p.files >= sourceViewLimit {
		p.complete = false
		return io.ReadAll(file)
	}
	raw := make([]byte, int(info.Size()))
	if _, err := io.ReadFull(file, raw); err != nil {
		return nil, err
	}
	var end [1]byte
	n, endErr := file.Read(end[:])
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	afterKey, ok := digestFileIdentity(after)
	if !ok || key != afterKey || n != 0 || !errors.Is(endErr, io.EOF) {
		if ok && key == afterKey && key.size == 0 {
			// Some virtual regular files report zero size and supply content.
			p.complete = false
			return os.ReadFile(path)
		}
		return nil, unsupported("source changed during verification")
	}
	dir, leaf := filepath.Split(path)
	p.dirs[filepath.Clean(dir)] = append(p.dirs[filepath.Clean(dir)], &sourceByteFile{
		name: leaf, key: key,
		fileComparison: fileComparison{expected: raw, view: mapLiveFile(file, len(raw))},
	})
	p.size += len(raw)
	p.files++
	return raw, nil
}

func (f *sourceByteFile) current(dir *os.File, path string) (bool, error) {
	if handled, equal, err := f.compareView(dir, path); handled {
		return equal, err
	}
	var file *os.File
	var err error
	if dir != nil {
		file, err = openSourceChild(dir, f.name)
	} else {
		// #nosec G704 -- existing read-only Git-selected source path.
		file, err = os.Open(filepath.Join(path, f.name))
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	equal, err := f.equal(file)
	if errors.Is(err, errMappedInput) {
		return false, err
	}
	info, statErr := file.Stat()
	if statErr != nil {
		return false, statErr
	}
	key, native := digestFileIdentity(info)
	if !native || !info.Mode().IsRegular() || key != f.key {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !equal {
		return false, unsupported("source changed after context capture")
	}
	return true, nil
}

func compareSourceGroup(path string, files []*sourceByteFile) (bool, error) {
	// #nosec G704 -- existing read-only Git-selected source directories.
	dir, err := os.Open(path)
	if err != nil {
		dir = nil // Named files can be readable through a search-only directory.
	} else {
		defer func() { _ = dir.Close() }()
	}
	for _, f := range files {
		if equal, err := f.current(dir, path); !equal || err != nil {
			return false, err
		}
	}
	if dir == nil {
		return true, nil
	}
	opened, err := dir.Stat()
	if err != nil {
		return false, err
	}
	named, err := os.Stat(path)
	return err == nil && os.SameFile(opened, named), err
}

var linuxSourceProofs = struct {
	sync.Mutex
	entries map[string]*sourceByteProof
	flights map[string]chan struct{}
	bytes   int
	files   int
}{
	entries: make(map[string]*sourceByteProof),
	flights: make(map[string]chan struct{}),
}

func validateLinuxSource(c BuildContext) error {
	key := contextDigest(c)
	for {
		linuxSourceProofs.Lock()
		prior := linuxSourceProofs.entries[key]
		pending := linuxSourceProofs.flights[key]
		if prior == nil && pending == nil {
			pending = make(chan struct{})
			linuxSourceProofs.flights[key] = pending
			linuxSourceProofs.Unlock()
			return checkLinuxSource(c, key, nil, pending)
		}
		linuxSourceProofs.Unlock()
		if prior != nil {
			return checkLinuxSource(c, key, prior, nil)
		}
		<-pending
	}
}

func forgetSourceProof(key string, prior *sourceByteProof) {
	linuxSourceProofs.Lock()
	if linuxSourceProofs.entries[key] == prior {
		delete(linuxSourceProofs.entries, key)
		linuxSourceProofs.bytes -= prior.size
		linuxSourceProofs.files -= prior.files
	}
	linuxSourceProofs.Unlock()
	prior.retire()
}

func checkLinuxSource(c BuildContext, key string, prior *sourceByteProof, pending chan struct{}) error {
	if pending != nil {
		defer finishSourceFlight(key, pending)
	}
	proofMetrics.sourceRosters.Add(1)
	names, err := c.SourceGit.names(context.Background(), c.Root)
	if err != nil {
		return unsupported("source changed after context capture")
	}
	if prior != nil && bytes.Equal(names, prior.roster) {
		proofMetrics.sourceComparisons.Add(1)
		matched := true
		for path, files := range prior.dirs {
			ok, err := compareSourceGroup(path, files)
			if err != nil {
				forgetSourceProof(key, prior)
				return unsupported("source changed after context capture: " + err.Error())
			}
			if !ok {
				matched = false
				break
			}
		}
		if matched {
			return nil
		}
	}
	if prior != nil {
		forgetSourceProof(key, prior)
		linuxSourceProofs.Lock()
		if linuxSourceProofs.flights[key] == nil && linuxSourceProofs.entries[key] == nil {
			pending = make(chan struct{})
			linuxSourceProofs.flights[key] = pending
			defer finishSourceFlight(key, pending)
		}
		linuxSourceProofs.Unlock()
	}
	next := &sourceByteProof{roster: names, dirs: make(map[string][]*sourceByteFile), complete: pending != nil}
	source, err := sourceDigestFromNames(c.Root, names, next)
	if err != nil || source != c.SourceSHA {
		next.retire()
		return unsupported("source changed after context capture")
	}
	linuxSourceProofs.Lock()
	retained := next.complete && next.size+linuxSourceProofs.bytes <= sourceByteLimit && next.files+linuxSourceProofs.files <= sourceViewLimit
	if retained {
		linuxSourceProofs.entries[key] = next
		linuxSourceProofs.bytes += next.size
		linuxSourceProofs.files += next.files
	}
	linuxSourceProofs.Unlock()
	if !retained {
		next.retire()
	}
	return nil
}

func finishSourceFlight(key string, pending chan struct{}) {
	linuxSourceProofs.Lock()
	delete(linuxSourceProofs.flights, key)
	close(pending)
	linuxSourceProofs.Unlock()
}
func proofFileStamp(paths ...string) (string, error) {
	h := sha256.New()
	for _, path := range paths {
		s, e := stampSourcePath(path)
		if e != nil {
			return proofStampFailure(e)
		}
		if s.Link == "absent" {
			return "", os.ErrNotExist
		}
		_, _ = fmt.Fprintf(h, "%s:%v\x00", path, s)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// Two captures straddle the authoritative hash. In particular an ignore/config
// query cannot bless metadata acquired after its result became stale.
func stableSourceSnapshots(before, after sourceSnapshot) bool {
	return reflect.DeepEqual(before.Paths, after.Paths) && reflect.DeepEqual(before.Ignored, after.Ignored) && before.fresh() && after.fresh()
}

// malformedSourcePath reports a path git could not have emitted as one value.
// Leading or trailing whitespace (including a lone CR or LF) and any embedded
// CR or LF both disqualify the fast path.
func malformedSourcePath(value string) bool {
	return strings.TrimSpace(value) != value || strings.ContainsAny(value, "\n\r")
}

func trimSourceLineEnding(value string) string {
	if line, ok := strings.CutSuffix(value, "\r\n"); ok {
		return line
	}
	return strings.TrimSuffix(value, "\n")
}
