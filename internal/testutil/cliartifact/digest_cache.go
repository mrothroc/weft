package cliartifact

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// Linux filesystems can report a same-size in-place rewrite with unchanged
// coarse timestamps, so a matching native identity does not prove the bytes are
// the verified ones. Every reuse site consults this single policy instead of
// scattering GOOS checks; the identity key itself is untouched.
func requireVerifiedContent() bool { return runtime.GOOS == "linux" }

type digestIdentity struct {
	dev                digestDevice
	inode              uint64
	size, mtime, ctime int64
}
type digestVerifier struct {
	sync.Mutex
	entries map[digestIdentity]string
	exact   map[digestIdentity]*digestReference
	bytes   int64
	clock   uint64
	hash    func(io.Reader) (string, error)
}

func newDigestVerifier() *digestVerifier {
	return &digestVerifier{entries: map[digestIdentity]string{}, exact: map[digestIdentity]*digestReference{}, hash: hashOpenedFile}
}

var verifiedDigests = newDigestVerifier()

// A classified mismatch lets each verification boundary retain its own refusal.
var errDigestMismatch = unsupported("selected digest mismatch")
var errMappedInput = unsupported("mapped input fault during verification")

func hashOpenedFile(file io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// The copy is never shared with the filesystem. The view is strictly the live
// operand, and retirement waits for any current comparison to leave the view.
type fileComparison struct {
	expected []byte
	mu       sync.RWMutex
	view     []byte
}

func (p *fileComparison) retire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view != nil {
		unmapLiveFile(p.view)
		p.view = nil
	}
}

var comparisonBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

func (p *fileComparison) equal(file *os.File) (bool, error) {
	p.mu.RLock()
	if p.view != nil {
		defer p.mu.RUnlock()
		return equalLiveBytes(p.view, p.expected)
	}
	p.mu.RUnlock()
	buf := comparisonBuffers.Get().(*[32 << 10]byte)
	defer comparisonBuffers.Put(buf)
	var offset int
	for offset < len(p.expected) {
		want := p.expected[offset:min(offset+len(buf), len(p.expected))]
		n, err := file.ReadAt(buf[:len(want)], int64(offset))
		if err != nil || n != len(want) {
			return false, err
		}
		if !bytes.Equal(buf[:n], want) {
			return false, nil
		}
		offset += n
	}
	n, err := file.ReadAt(buf[:1], int64(offset))
	if errors.Is(err, io.EOF) {
		return n == 0, nil
	}
	return false, err
}

type digestReference struct {
	fileComparison
	sha  string
	used uint64
}

const (
	digestReferenceLimit = 128 << 20
	digestCacheLimit     = 256 << 20
	digestCacheEntries   = 4096
)

func (v *digestVerifier) reference(key digestIdentity) *digestReference {
	v.Lock()
	defer v.Unlock()
	ref := v.exact[key]
	if ref != nil {
		v.clock++
		ref.used = v.clock
	}
	return ref
}

func (v *digestVerifier) discardReference(key digestIdentity, ref *digestReference) {
	if ref == nil {
		return
	}
	v.Lock()
	if v.exact[key] == ref {
		delete(v.exact, key)
		v.bytes -= key.size
	}
	v.Unlock()
	ref.retire()
}

func (v *digestVerifier) rememberReference(key digestIdentity, ref *digestReference) {
	var retired []*digestReference
	v.Lock()
	if old := v.exact[key]; old != nil {
		retired = append(retired, old)
		v.bytes -= key.size
	}
	v.clock++
	ref.used = v.clock
	v.exact[key] = ref
	v.bytes += key.size
	for v.bytes > digestCacheLimit || len(v.exact) > digestCacheEntries {
		var oldest digestIdentity
		age := v.clock
		for id, candidate := range v.exact {
			if candidate.used < age {
				oldest, age = id, candidate.used
			}
		}
		retired = append(retired, v.exact[oldest])
		delete(v.exact, oldest)
		v.bytes -= oldest.size
	}
	v.Unlock()
	for _, old := range retired {
		old.retire()
	}
}

func (v *digestVerifier) hashCurrent(file *os.File, size int64, retain bool) (string, *digestReference, error) {
	limited := &io.LimitedReader{R: file, N: size}
	var reader io.Reader = limited
	var body bytes.Buffer
	if retain {
		body.Grow(int(size))
		reader = io.TeeReader(limited, &body)
	}
	proofMetrics.fileHashes.Add(1)
	proofMetrics.fileHashBytes.Add(size)
	sha, err := v.hash(reader)
	if err != nil {
		return "", nil, err
	}
	var end [1]byte
	n, err := file.Read(end[:])
	if limited.N != 0 || n != 0 || !errors.Is(err, io.EOF) {
		return "", nil, unsupported("digest input changed length during verification")
	}
	if !retain {
		return sha, nil, nil
	}
	return sha, &digestReference{fileComparison: fileComparison{expected: body.Bytes()}, sha: sha}, nil
}
func openDigestFile(path string) (*os.File, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(resolved))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Open(filepath.Base(resolved))
}
func (v *digestVerifier) digest(path, expected string) (string, error) {
	file, err := openDigestFile(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	before, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !before.Mode().IsRegular() {
		return "", unsupported("digest input is not regular")
	}
	key, cacheable := digestFileIdentity(before)
	actual := ""
	var prior, captured *digestReference
	if cacheable && requireVerifiedContent() {
		prior = v.reference(key)
		if prior != nil {
			proofMetrics.fileComparisons.Add(1)
			proofMetrics.fileCompareBytes.Add(key.size)
			equal, compareErr := prior.equal(file)
			if compareErr != nil {
				v.discardReference(key, prior)
				return "", compareErr
			}
			if equal {
				actual = prior.sha
			} else {
				v.discardReference(key, prior)
			}
		}
	} else if cacheable {
		v.Lock()
		actual = v.entries[key]
		v.Unlock()
	}
	if actual == "" {
		if requireVerifiedContent() {
			actual, captured, err = v.hashCurrent(file, before.Size(), cacheable && before.Size() <= digestReferenceLimit)
		} else {
			actual, err = v.hash(file)
		}
		if err != nil {
			return "", err
		}
	}
	after, err := file.Stat()
	if err != nil {
		return "", err
	}
	afterKey, afterCacheable := digestFileIdentity(after)
	if key != afterKey || cacheable != afterCacheable || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		v.discardReference(key, prior)
		if cacheable {
			v.Lock()
			delete(v.entries, key)
			v.Unlock()
		}
		return "", unsupported("digest input changed during verification")
	}
	if expected != "" && actual != expected {
		v.discardReference(key, prior)
		if cacheable {
			v.Lock()
			delete(v.entries, key)
			v.Unlock()
		}
		return actual, errDigestMismatch
	}
	// A capture without an expected value commits a stable, successfully read
	// identity. Verification with an expected value commits only after matching.
	if captured != nil {
		if key.size >= 1<<20 {
			captured.view = mapLiveFile(file, int(key.size))
		}
		v.rememberReference(key, captured)
	} else if cacheable && !requireVerifiedContent() {
		v.Lock()
		v.entries[key] = actual
		v.Unlock()
	}
	return actual, nil
}
func verifyFileDigest(path, expected string) (string, error) {
	if expected == "" {
		return "", unsupported("missing expected digest")
	}
	return verifiedDigests.digest(path, expected)
}
