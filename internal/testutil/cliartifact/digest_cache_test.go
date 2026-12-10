package cliartifact

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

const requireExt4Collision = "WEFT_TEST_REQUIRE_EXT4_TIMESTAMP_COLLISION"

func logRewriteMount(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "linux" {
		kernel, err := exec.CommandContext(t.Context(), "uname", "-sr").CombinedOutput()
		t.Logf("kernel uname -sr: %s (err=%v)", strings.TrimSpace(string(kernel)), err)
		out, err := exec.CommandContext(t.Context(), "findmnt", "-no", "FSTYPE,OPTIONS", "-T", dir).CombinedOutput()
		t.Logf("findmnt -no FSTYPE,OPTIONS -T %q: %s (err=%v)", dir, strings.TrimSpace(string(out)), err)
		fields := strings.Fields(string(out))
		if os.Getenv(requireExt4Collision) == "1" && (err != nil || len(fields) == 0 || fields[0] != "ext4") {
			t.Fatal("collision setup requires an observed ext4 mount")
		}
		return
	}
	out, err := exec.CommandContext(t.Context(), "df", "-P", dir).CombinedOutput()
	t.Logf("df -P %q: %s (err=%v)", dir, strings.TrimSpace(string(out)), err)
}

func statRewriteFile(t *testing.T, file *os.File) (os.FileInfo, digestIdentity, bool) {
	t.Helper()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	key, native := digestFileIdentity(info)
	return info, key, native
}

func logRewriteIdentity(t *testing.T, before, after digestIdentity) {
	t.Helper()
	t.Logf("identity before: dev=%d ino=%d size=%d mtime_ns=%d ctime_ns=%d", before.dev, before.inode, before.size, before.mtime, before.ctime)
	t.Logf("identity after:  dev=%d ino=%d size=%d mtime_ns=%d ctime_ns=%d", after.dev, after.inode, after.size, after.mtime, after.ctime)
}

func openRewriteFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func writeRewriteFile(t *testing.T, file *os.File, data []byte) {
	t.Helper()
	if _, err := file.WriteAt(data, 0); err != nil {
		t.Fatal(err)
	}
}

func witnessNativeRewrite(t *testing.T, file *os.File, good, changed []byte, capture func()) {
	t.Helper()
	logRewriteMount(t, filepath.Dir(file.Name()))
	if len(good) != len(changed) || bytes.Equal(good, changed) {
		t.Fatal("fixture requires different bytes of the same length")
	}
	var before, after digestIdentity
	readback := make([]byte, len(changed))
	for attempt := 1; attempt <= 512; attempt++ {
		writeRewriteFile(t, file, good)
		_, initial, native := statRewriteFile(t, file)
		if !native {
			t.Fatal("collision setup requires native file identity")
		}
		capture()
		_, before, _ = statRewriteFile(t, file)
		writeRewriteFile(t, file, changed)
		_, after, _ = statRewriteFile(t, file)
		if before != initial || before != after {
			continue
		}
		if _, err := file.ReadAt(readback, 0); err != nil || !bytes.Equal(readback, changed) {
			t.Fatalf("collision setup did not write the changed bytes: read %q, err=%v", readback, err)
		}
		t.Logf("kernel witness: attempt=%d file=%q verified_sha256=%s current_sha256=%s", attempt, file.Name(), bytesDigest(good), bytesDigest(readback))
		logRewriteIdentity(t, before, after)
		return
	}
	logRewriteIdentity(t, before, after)
	if os.Getenv(requireExt4Collision) == "1" {
		t.Fatal("collision setup failed: no equal native key after 512 observed rewrites")
	}
	t.Skip("no equal native key after 512 observed rewrites")
}

func TestDigestCacheSameSizeRewrite(t *testing.T) {
	good, evil := []byte("good"), []byte("evil")
	expected := bytesDigest(good)
	if runtime.GOOS == "linux" {
		t.Run("linux_native_collision", func(t *testing.T) {
			file := openRewriteFile(t, filepath.Join(t.TempDir(), "input"))
			var verifier *digestVerifier
			witnessNativeRewrite(t, file, good, evil, func() {
				verifier = newDigestVerifier()
				if actual, err := verifier.digest(file.Name(), expected); err != nil || actual != expected {
					t.Fatalf("initial verification: digest=%s err=%v", actual, err)
				}
			})
			assertDigestMismatch(t, verifier, file.Name(), expected, evil)
		})
	}
	t.Run("verification", func(t *testing.T) {
		dir := t.TempDir()
		logRewriteMount(t, dir)
		file := openRewriteFile(t, filepath.Join(dir, "input"))
		writeRewriteFile(t, file, good)
		_, before, native := statRewriteFile(t, file)
		verifier := newDigestVerifier()
		for range 2 {
			if actual, err := verifier.digest(file.Name(), expected); err != nil || actual != expected {
				t.Fatalf("unchanged verification: digest=%s err=%v", actual, err)
			}
		}
		var after digestIdentity
		for range 1024 {
			writeRewriteFile(t, file, evil)
			_, after, _ = statRewriteFile(t, file)
			if runtime.GOOS != "darwin" || !native || before != after {
				break
			}
		}
		logRewriteIdentity(t, before, after)
		if runtime.GOOS == "darwin" && native && before == after {
			t.Fatal("Darwin fixture did not observe a changed native identity")
		}
		if runtime.GOOS == "linux" {
			// Model the observed collision even when this rewrite crossed a tick.
			verifier.entries[after] = expected
			t.Logf("replayed prior verified digest %s under the current native key", expected)
		}
		assertDigestMismatch(t, verifier, file.Name(), expected, evil)
		writeRewriteFile(t, file, good)
		if actual, err := verifier.digest(file.Name(), expected); err != nil || actual != expected {
			t.Fatalf("restored verification: digest=%s err=%v", actual, err)
		}
	})
}

func assertDigestMismatch(t *testing.T, verifier *digestVerifier, path, expected string, changed []byte) {
	t.Helper()
	actual, err := verifier.digest(path, expected)
	if want := bytesDigest(changed); !errors.Is(err, errDigestMismatch) || actual != want {
		t.Errorf("changed bytes accepted or misclassified: digest=%s err=%v, want digest=%s and %v", actual, err, want, errDigestMismatch)
	}
}

func testVerifiedDigestCache(t *testing.T) {
	fixture := func(t *testing.T) (*digestVerifier, *os.File, string, *int) {
		t.Helper()
		dir := t.TempDir()
		logRewriteMount(t, dir)
		file := openRewriteFile(t, filepath.Join(dir, "input"))
		writeRewriteFile(t, file, []byte("good"))
		// Normalize to a timestamp representable even by microsecond APIs.
		stamp := time.Unix(1700000000, 0)
		if err := os.Chtimes(file.Name(), stamp, stamp); err != nil {
			t.Fatal(err)
		}
		cache := newDigestVerifier()
		calls := new(int)
		cache.hash = func(f io.Reader) (string, error) { *calls++; return hashOpenedFile(f) }
		expected, err := cache.digest(file.Name(), "")
		if err != nil {
			t.Fatal(err)
		}
		return cache, file, expected, calls
	}
	verifyRepeat := func(t *testing.T, cache *digestVerifier, path, expected string, native bool, calls *int) {
		t.Helper()
		if _, err := cache.digest(path, expected); err != nil {
			t.Fatal(err)
		}
		want := 1
		if !native {
			want = 2
		}
		t.Logf("capture and unchanged verification: hashes=%d want=%d", *calls, want)
		if *calls != want {
			t.Errorf("capture and unchanged verification hashed %d times, want %d", *calls, want)
		}
	}
	good, evil := []byte("good"), []byte("evil")
	t.Run("same_size_restored_mtime", func(t *testing.T) {
		cache, file, expected, calls := fixture(t)
		path := file.Name()
		info, oldKey, native := statRewriteFile(t, file)
		verifyRepeat(t, cache, path, expected, native, calls)
		var newKey digestIdentity
		for range 1024 {
			writeRewriteFile(t, file, evil)
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			changed, key, _ := statRewriteFile(t, file)
			newKey = key
			if !os.SameFile(info, changed) || info.Size() != changed.Size() || !info.ModTime().Equal(changed.ModTime()) || oldKey.dev != newKey.dev {
				t.Fatal("fixture did not preserve device, inode, size and exact mtime")
			}
			if !native || oldKey.ctime != newKey.ctime {
				break
			}
		}
		logRewriteIdentity(t, oldKey, newKey)
		if native && oldKey.ctime == newKey.ctime {
			t.Fatal("fixture did not change ctime")
		}
		assertDigestMismatch(t, cache, path, expected, evil)
		if runtime.GOOS == "linux" {
			// Exercise the indistinguishable-key case as well as the real
			// ctime advance above. A timestamp tick must not make the red vanish.
			cache.entries[newKey] = expected
			assertDigestMismatch(t, cache, path, expected, evil)
		}
		replacement := path + ".new"
		if err := os.WriteFile(replacement, []byte("evil"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		replaced, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(info, replaced) || info.Size() != replaced.Size() || !info.ModTime().Equal(replaced.ModTime()) {
			t.Fatal("fixture did not replace inode with equal size and exact mtime")
		}
		replacementKey, _ := digestFileIdentity(replaced)
		logRewriteIdentity(t, newKey, replacementKey)
		assertDigestMismatch(t, cache, path, expected, evil)
	})
	t.Run("failed_not_cached", func(t *testing.T) {
		cache, file, expected, calls := fixture(t)
		path := file.Name()
		_, goodKey, native := statRewriteFile(t, file)
		verifyRepeat(t, cache, path, expected, native, calls)
		writeRewriteFile(t, file, evil)
		_, badKey, _ := statRewriteFile(t, file)
		logRewriteIdentity(t, goodKey, badKey)
		before := *calls
		for range 2 {
			assertDigestMismatch(t, cache, path, expected, evil)
		}
		if *calls != before+2 {
			t.Errorf("two failed verifications hashed %d times, want 2", *calls-before)
		}
		writeRewriteFile(t, file, good)
		if _, err := cache.digest(path, expected); err != nil {
			t.Fatal(err)
		}
		_, restoredKey, _ := statRewriteFile(t, file)
		writeRewriteFile(t, file, evil)
		_, laterBadKey, _ := statRewriteFile(t, file)
		logRewriteIdentity(t, restoredKey, laterBadKey)
		if runtime.GOOS == "linux" {
			cache.entries[laterBadKey] = expected
		}
		assertDigestMismatch(t, cache, path, expected, evil)
	})
}

func BenchmarkDigestVerification(b *testing.B) {
	for _, size := range []int64{4, 32 << 20, 128 << 20} {
		b.Run(fmt.Sprintf("%d_bytes", size), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "input")
			file, err := os.Create(path)
			if err != nil {
				b.Fatal(err)
			}
			if err := file.Truncate(size); err != nil {
				_ = file.Close()
				b.Fatal(err)
			}
			if err := file.Close(); err != nil {
				b.Fatal(err)
			}
			verifier := newDigestVerifier()
			expected, err := verifier.digest(path, "")
			if err != nil {
				b.Fatal(err)
			}
			var hashes int
			verifier.hash = func(f io.Reader) (string, error) { hashes++; return hashOpenedFile(f) }
			b.ReportAllocs()
			for b.Loop() {
				if _, err := verifier.digest(path, expected); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(hashes)/float64(b.N), "hashes/op")
			b.ReportMetric(float64(size)*float64(hashes)/float64(b.N), "read-B/op")
		})
	}
}

func TestLinuxDigestReferenceBackends(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux exact comparison")
	}
	t.Run("current_shared_bytes_and_fault", func(t *testing.T) {
		file := openRewriteFile(t, filepath.Join(t.TempDir(), "input"))
		expected := bytes.Repeat([]byte{'g'}, 1<<20)
		writeRewriteFile(t, file, expected)
		_, key, _ := statRewriteFile(t, file)
		verifier := newDigestVerifier()
		sha := bytesDigest(expected)
		if _, err := verifier.digest(file.Name(), sha); err != nil {
			t.Fatal(err)
		}
		prior := verifier.reference(key)
		if prior == nil {
			t.Fatal("missing reference")
		}
		t.Cleanup(prior.retire)
		if prior.view == nil {
			if os.Getenv(requireExt4Collision) == "1" {
				t.Fatal("ext4 proof run requires a live view")
			}
			t.Log("mapping unavailable, exercising the exact buffered backend")
		}
		if equal, err := prior.equal(file); err != nil || !equal {
			t.Fatalf("unchanged comparison: equal=%v err=%v", equal, err)
		}
		buffered := &fileComparison{expected: expected}
		if equal, err := buffered.equal(file); err != nil || !equal {
			t.Fatalf("unchanged buffered comparison: equal=%v err=%v", equal, err)
		}
		const rewrite = "import mmap, sys\nwith open(sys.argv[1], 'r+b') as f, mmap.mmap(f.fileno(), 0) as m:\n    m[-1:] = b'x'\n"
		// #nosec G204 -- fixed script and a test-owned path.
		if out, err := exec.CommandContext(t.Context(), "python3", "-c", rewrite, file.Name()).CombinedOutput(); err != nil {
			t.Fatalf("shared mapping write: %v: %s", err, out)
		}
		if equal, err := prior.equal(file); err != nil || equal {
			t.Fatalf("changed comparison: equal=%v err=%v", equal, err)
		}
		if equal, err := buffered.equal(file); err != nil || equal {
			t.Fatalf("changed buffered comparison: equal=%v err=%v", equal, err)
		}
		if prior.view != nil {
			if err := file.Truncate(0); err != nil {
				t.Fatal(err)
			}
			if equal, err := prior.equal(file); equal || !errors.Is(err, errMappedInput) {
				t.Fatalf("mapped truncate: equal=%v err=%v", equal, err)
			}
			if debug.SetPanicOnFault(false) {
				t.Fatal("fault policy not restored")
			}
		}
		verifier.discardReference(key, prior)
		if prior.view != nil || verifier.reference(key) != nil {
			t.Fatal("invalid reference retained")
		}
	})
	t.Run("retire_after_reader", func(t *testing.T) {
		var ref fileComparison
		started, retired := make(chan struct{}), make(chan struct{})
		ref.mu.RLock()
		go func() {
			close(started)
			ref.retire()
			close(retired)
		}()
		<-started
		// TryRLock stops succeeding when the retirement writer is waiting.
		// Observe the writer or a premature return without a timing threshold.
		for ref.mu.TryRLock() {
			ref.mu.RUnlock()
			select {
			case <-retired:
				ref.mu.RUnlock()
				t.Fatal("retirement returned while a reader held the view")
			default:
				runtime.Gosched()
			}
		}
		ref.mu.RUnlock()
		<-retired
	})
	t.Run("bounded_retention", func(t *testing.T) {
		verifier := newDigestVerifier()
		keys := []digestIdentity{{inode: 1, size: digestReferenceLimit}, {inode: 2, size: digestReferenceLimit}, {inode: 3, size: digestReferenceLimit}}
		for _, key := range keys {
			verifier.rememberReference(key, &digestReference{})
		}
		if verifier.reference(keys[0]) != nil || verifier.reference(keys[1]) == nil || verifier.reference(keys[2]) == nil {
			t.Fatal("reference capacity did not evict the oldest entry")
		}
	})
}
