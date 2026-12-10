package cliartifact

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCLIExecutableProofCounts(t *testing.T) {
	// This root is explicitly selected through the build-context owner.
	before := [4]int64{proofMetrics.sourceHashes.Load(), proofMetrics.attests.Load(), proofMetrics.lists.Load(), proofMetrics.sidecars.Load()}
	first, err := CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	initial := [4]int64{proofMetrics.sourceHashes.Load(), proofMetrics.attests.Load(), proofMetrics.lists.Load(), proofMetrics.sidecars.Load()}
	infoNative, e := os.Stat(first)
	if e != nil {
		t.Fatal(e)
	}
	_, native := digestFileIdentity(infoNative)
	rosters, comparisons := proofMetrics.sourceRosters.Load(), proofMetrics.sourceComparisons.Load()
	started := time.Now()
	for range 5 {
		sourceBefore := proofMetrics.sourceHashes.Load()
		witnessBefore := sourceWitnessTotal()
		path, e := CLIExecutable()
		if e != nil || path != first {
			t.Fatalf("repeat driver: %s %v", path, e)
		}
		if native {
			if rise := proofMetrics.sourceHashes.Load() - sourceBefore; rise > 0 {
				witnesses := sourceWitnessesSince(witnessBefore)
				if len(witnesses) == 0 {
					t.Fatalf("driver_cache_refused: repeat rehashed source with no witness (rise=%d)", rise)
				}
				t.Logf("driver_cache_witness: rehash=%d witnesses=%+v", rise, witnesses)
			}
		}
	}
	repeatElapsed := time.Since(started)
	final := [4]int64{proofMetrics.sourceHashes.Load(), proofMetrics.attests.Load(), proofMetrics.lists.Load(), proofMetrics.sidecars.Load()}
	if runtime.GOOS == "linux" {
		if got, matched := proofMetrics.sourceRosters.Load()-rosters, proofMetrics.sourceComparisons.Load()-comparisons; got != 5 || matched != 5 {
			t.Errorf("five ready acquisitions used %d rosters and %d comparisons, want five each", got, matched)
		}
	}
	if native {
		for i := 1; i < len(final); i++ {
			if final[i] != initial[i] {
				t.Errorf("driver_cache_refused: repeat probes %v -> %v, want %v", initial, final, initial)
			}
		}
	}
	if initial[1]-before[1] != 1 || initial[2]-before[2] != 1 || initial[3]-before[3] != 1 {
		t.Fatalf("driver_cache_refused: first proof not observed: %v -> %v", before, initial)
	}
	if !native {
		for i := 1; i < 4; i++ {
			if final[i]-initial[i] != 5 {
				t.Fatal("uncacheable driver did not verify every request")
			}
		}
	}
	t.Logf("PROBES calls=6 warm_repeats=5 warm_elapsed=%s driver_bytes=%d first=%v final=%v compiles=%d key_wait=%d compile_wait_ns=%d source_hint_count=%d source_hint_ns=%d", repeatElapsed, infoNative.Size(), initial, final, proofMetrics.compiles.Load(), proofMetrics.keyWaits.Load(), proofMetrics.compileWaitNanos.Load(), proofMetrics.sourceHints.Load(), proofMetrics.sourceHintNanos.Load())
	// Replacing the sidecar, even with identical bytes, invalidates the proof.
	raw, e := os.ReadFile(first + ".verified.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = writeDriverSidecar(first, raw); e != nil {
		t.Fatal(e)
	}
	if _, e = CLIExecutable(); e != nil {
		t.Fatal(e)
	}
	if proofMetrics.attests.Load() != final[1]+1 {
		t.Fatal("driver_cache_refused: replaced proof did not reverify")
	}
	// Identical rebuilt bytes at a different inode must repeat independent probes.
	info, e := os.Stat(first)
	if e != nil {
		t.Fatal(e)
	}
	body, e := os.ReadFile(first)
	if e != nil {
		t.Fatal(e)
	}
	root, e := os.OpenRoot(filepath.Dir(first))
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = root.Close() }()
	if e = root.WriteFile("rebuilt", body, 0700); e != nil {
		t.Fatal(e)
	}
	if e = root.Rename("rebuilt", filepath.Base(first)); e != nil {
		t.Fatal(e)
	}
	if e = root.Chtimes(filepath.Base(first), info.ModTime(), info.ModTime()); e != nil {
		t.Fatal(e)
	}
	if _, e = CLIExecutable(); e != nil {
		t.Fatal(e)
	}
	if proofMetrics.attests.Load() != final[1]+2 {
		t.Fatal("driver_cache_refused: rebuilt driver did not reverify")
	}
	// A mismatching executable must fail on every attempt, then recover only
	// after the original bytes are restored and independently verified again.
	damaged := append([]byte(nil), body...)
	damaged[len(damaged)-1] ^= 1
	if e = root.WriteFile(filepath.Base(first), damaged, 0700); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if _, e = CLIExecutable(); e == nil {
			t.Fatal("driver_cache_refused: mismatching executable silently accepted")
		}
	}
	if e = root.WriteFile(filepath.Base(first), body, 0700); e != nil {
		t.Fatal(e)
	}
	if _, e = CLIExecutable(); e != nil {
		t.Fatal(e)
	}

	// Hold the actual compiler semaphore. A completed hit must finish while held.
	artifacts.compileMu.Lock()
	done := make(chan error, 1)
	go func() { _, e := acquireCLIDriver(t.Context(), Default, nil, artifacts.env); done <- e }()
	select {
	case e := <-done:
		artifacts.compileMu.Unlock()
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(2 * time.Second):
		artifacts.compileMu.Unlock()
		<-done
		t.Fatal("driver_cache_refused: hit waited behind unrelated compile")
	}
}

func TestDriverProofSameSizeRewrite(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux driver content proof policy")
	}
	names := []string{"executable", "receipt", "sidecar"}
	// Kernel witness: a real same-size in-place rewrite whose native identity
	// collides. The metadata stamp still matches, so the driver ready decision
	// must refuse the changed bytes on content rather than on the stamp.
	for selected, name := range names {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			paths := make([]string, len(names))
			good := make([][]byte, len(names))
			var target *os.File
			for index, role := range names {
				paths[index] = filepath.Join(dir, role)
				good[index] = []byte("verified " + role)
				file := openRewriteFile(t, paths[index])
				writeRewriteFile(t, file, good[index])
				if index == selected {
					target = file
				}
			}
			changed := bytes.Clone(good[selected])
			changed[0] = 'V'
			var before string
			witnessNativeRewrite(t, target, good[selected], changed, func() {
				stamp, err := proofFileStamp(paths...)
				if err != nil || stamp == "" {
					t.Fatalf("initial driver proof stamp: stamp=%q err=%v", stamp, err)
				}
				before = stamp
			})
			after, err := proofFileStamp(paths...)
			if err != nil || after == "" {
				t.Fatalf("could not read rewritten proof files: stamp=%q err=%v", after, err)
			}
			if !proofStampMatches(before, after, err) {
				t.Fatalf("witness did not preserve the metadata stamp: before=%q after=%q", before, after)
			}
			key := publishedDriverProofKey(t)
			defer captureDriverProofEntry(t, key)()
			fresh := func(string) bool {
				current, err := proofFileStamp(paths...)
				return proofStampMatches(before, current, err)
			}
			content := &driverProofContent{
				executablePath: paths[0],
				recipePath:     paths[1],
				sidecarPath:    paths[2],
				executableSHA:  bytesDigest(good[0]),
				recipeSHA:      bytesDigest(good[1]),
				sidecarSHA:     bytesDigest(good[2]),
			}
			seedDriverProof(t, key, paths[0], fresh, content)
			assertDriverProofRefused(t, paths[0], name)
		})
	}
	// Deterministic replay: model the pre-rewrite proof stamp under the current
	// identity without asking the kernel for a timestamp collision.
	t.Run("replay", func(t *testing.T) {
		key := publishedDriverProofKey(t)
		t.Cleanup(captureDriverProofEntry(t, key))
		dir := t.TempDir()
		fakeExecutable := filepath.Join(dir, "executable")
		fakeReceipt := filepath.Join(dir, "receipt")
		fakeSidecar := fakeExecutable + ".verified.json"
		paths := []string{fakeExecutable, fakeReceipt, fakeSidecar}
		original := [][]byte{[]byte("verified replay executable"), []byte("verified replay receipt"), []byte("verified replay sidecar")}
		for index, path := range paths {
			if err := os.WriteFile(path, original[index], 0600); err != nil {
				t.Fatal(err)
			}
		}
		content := func() *driverProofContent {
			return &driverProofContent{
				executablePath: fakeExecutable,
				recipePath:     fakeReceipt,
				sidecarPath:    fakeSidecar,
				executableSHA:  bytesDigest(original[0]),
				recipeSHA:      bytesDigest(original[1]),
				sidecarSHA:     bytesDigest(original[2]),
			}
		}
		replayedFresh := func() func(string) bool {
			stamp, err := proofFileStamp(paths...)
			if err != nil || stamp == "" {
				t.Fatalf("replayed driver proof stamp: stamp=%q err=%v", stamp, err)
			}
			return func(string) bool {
				current, err := proofFileStamp(paths...)
				return proofStampMatches(stamp, current, err)
			}
		}
		// Positive control: unchanged bytes are accepted from the replayed entry;
		// the same expectations installed for the changed roles must match here.
		t.Run("unchanged", func(t *testing.T) {
			seedDriverProof(t, key, fakeExecutable, replayedFresh(), content())
			got, err := CLIExecutable()
			if err != nil || got != fakeExecutable {
				t.Fatalf("replayed unchanged proof refused: got=%q err=%v", got, err)
			}
		})
		for index, role := range names {
			t.Run(role, func(t *testing.T) {
				file := openRewriteFile(t, paths[index])
				writeRewriteFile(t, file, original[index])
				_, before, native := statRewriteFile(t, file)
				changed := bytes.Clone(original[index])
				changed[0] ^= 1
				writeRewriteFile(t, file, changed)
				_, after, _ := statRewriteFile(t, file)
				logRewriteIdentity(t, before, after)
				if !native {
					t.Fatal("replay fixture requires native file identity")
				}
				t.Logf("replayed the pre-rewrite proof stamp under the current %s identity", role)
				seedDriverProof(t, key, fakeExecutable, replayedFresh(), content())
				assertDriverProofRefused(t, fakeExecutable, role)
				writeRewriteFile(t, file, original[index])
			})
		}
	})
}

// publishedDriverProofKey ensures the real ready proof exists and returns its
// artifact key so a replay can install a modelling entry under it.
func publishedDriverProofKey(t *testing.T) string {
	t.Helper()
	realDriver, err := CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	artifacts.proofs.mu.Lock()
	defer artifacts.proofs.mu.Unlock()
	for key, entry := range artifacts.proofs.ready {
		if entry.path == realDriver {
			return key
		}
	}
	t.Fatal("could not locate the published driver proof for replay")
	return ""
}

// captureDriverProofEntry saves the currently published real entry and returns a
// restore that puts it back exactly, so a replay never perturbs later warm hits.
func captureDriverProofEntry(t *testing.T, key string) func() {
	t.Helper()
	artifacts.proofs.mu.Lock()
	original, ok := artifacts.proofs.ready[key]
	artifacts.proofs.mu.Unlock()
	if !ok {
		t.Fatal("published driver proof entry missing")
	}
	return func() {
		artifacts.proofs.mu.Lock()
		artifacts.proofs.ready[key] = original
		artifacts.proofs.mu.Unlock()
	}
}

func seedDriverProof(t *testing.T, key, fakePath string, fresh func(string) bool, content *driverProofContent) {
	t.Helper()
	artifacts.proofs.mu.Lock()
	artifacts.proofs.ready[key] = driverProofEntry{path: fakePath, fresh: fresh, content: content}
	artifacts.proofs.mu.Unlock()
}

// assertDriverProofRefused requires the ready decision to reject the seeded
// stale path: a hit is red, and either a refusal error or a reproved path is
// accepted.
func assertDriverProofRefused(t *testing.T, fakePath, label string) {
	t.Helper()
	got, err := CLIExecutable()
	if err == nil && got == fakePath {
		t.Errorf("ready driver proof accepted changed %s bytes: returned=%q", label, got)
	}
}

// TestDriverReadyProofCarriesContent pins the structural contract that the
// CLI-driver path can never publish a ready entry without the expected content
// the Linux reuse decision checks. The generic acquire() used by the cache
// tests carries no content by design and is not a driver entry.
func TestDriverReadyProofCarriesContent(t *testing.T) {
	real, err := CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	artifacts.proofs.mu.Lock()
	defer artifacts.proofs.mu.Unlock()
	found := false
	for key, entry := range artifacts.proofs.ready {
		if entry.path == real {
			found = true
		}
		if entry.content == nil {
			t.Errorf("CLI driver ready entry %q published without expected content", key)
		}
	}
	if !found {
		t.Fatal("no ready entry for the acquired CLI driver")
	}
}

func TestLinuxDriverRejectsSourceBeforeUse(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux driver source admission")
	}
	for _, test := range []string{"ready", "miss"} {
		t.Run(test, func(t *testing.T) {
			if _, err := CLIExecutable(); err != nil {
				t.Fatal(err)
			}
			c, err := readBuildHandoff()
			if err != nil {
				t.Fatal(err)
			}
			key := contextDigest(c)
			linuxSourceProofs.Lock()
			prior := linuxSourceProofs.entries[key]
			linuxSourceProofs.Unlock()
			if prior == nil {
				t.Fatal("missing current source proof")
			}
			var altered bool
			for _, files := range prior.dirs {
				for _, file := range files {
					if len(file.expected) != 0 {
						// Change the sealed reference in this serial fixture so
						// the real checkout can remain read-only.
						file.expected[0] ^= 1
						altered = true
						break
					}
				}
				if altered {
					break
				}
			}
			if !altered {
				t.Fatal("empty source proof")
			}
			t.Cleanup(func() { forgetSourceProof(key, prior) })
			env := artifacts.env
			if test == "miss" {
				env = replaceEnv(env, "GO_WEFT_CLI_STALE_SOURCE_CASE", t.Name())
			}
			compiles, attests, lists := proofMetrics.compiles.Load(), proofMetrics.attests.Load(), proofMetrics.lists.Load()
			got, err := acquireCLIDriver(t.Context(), Default, nil, env)
			if err == nil || got != "" || !strings.Contains(err.Error(), "source changed after context capture") {
				t.Fatalf("changed source admitted: path=%q err=%v", got, err)
			}
			if proofMetrics.compiles.Load() != compiles || proofMetrics.attests.Load() != attests || proofMetrics.lists.Load() != lists {
				t.Fatal("changed source reached compiler or probes")
			}
		})
	}
}

func TestArtifactReadyLookup(t *testing.T) {
	key := artifactKey("./ready-lookup", nil, nil, nil)
	artifacts.Lock()
	artifacts.paths[key] = "ready"
	artifacts.Unlock()
	defer func() { artifacts.Lock(); delete(artifacts.paths, key); artifacts.Unlock() }()
	artifacts.compileMu.Lock()
	done := make(chan error, 1)
	go func() {
		p, e := buildArtifactEnvironment(context.Background(), "./ready-lookup", nil, nil, nil, artifacts.env)
		if e == nil && p != "ready" {
			e = os.ErrNotExist
		}
		done <- e
	}()
	select {
	case e := <-done:
		artifacts.compileMu.Unlock()
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		artifacts.compileMu.Unlock()
		<-done
		t.Fatal("driver_cache_refused: ready artifact waited on compile semaphore")
	}
}

func TestCLIExecutableConcurrentProof(t *testing.T) {
	before := [4]int64{proofMetrics.attests.Load(), proofMetrics.lists.Load(), proofMetrics.sidecars.Load(), proofMetrics.compiles.Load()}
	sourceBefore := proofMetrics.sourceHashes.Load()
	environment := replaceEnv(artifacts.env, "GO_WEFT_CLI_CACHE_CONCURRENCY_CASE", t.Name())
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			<-start
			if _, err := acquireCLIDriver(t.Context(), Default, nil, environment); err != nil {
				t.Error(err)
			}
		})
	}
	started := time.Now()
	close(start)
	wg.Wait()
	elapsed := time.Since(started)
	after := [4]int64{proofMetrics.attests.Load(), proofMetrics.lists.Load(), proofMetrics.sidecars.Load(), proofMetrics.compiles.Load()}
	info, e := os.Stat(artifacts.root)
	if e != nil {
		t.Fatal(e)
	}
	_, native := digestFileIdentity(info)
	for i := range after {
		if native && after[i]-before[i] != 1 {
			t.Fatalf("driver_cache_refused: concurrent actual probes %v -> %v", before, after)
		}
	}
	sourceHashes := proofMetrics.sourceHashes.Load() - sourceBefore
	if runtime.GOOS == "linux" && sourceHashes > 1 {
		t.Errorf("driver_cache_refused: concurrent source hashes=%d want at most 1", sourceHashes)
	}
	t.Logf("ACTUAL_CONTENTION callers=8 elapsed=%s source_hashes=%d probes=%v key_waits=%d key_wait_ns=%d compiler_mutex_wait_ns=%d", elapsed, sourceHashes, after, proofMetrics.keyWaits.Load(), proofMetrics.keyWaitNanos.Load(), proofMetrics.compileWaitNanos.Load())
}
