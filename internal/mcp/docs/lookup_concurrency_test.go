package docs

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestGetExcluding_ConcurrentReadsAndRegistrations exercises every lock-release
// path in GetExcluding under concurrent readers and writers.
//
// Why this test exists: GetExcluding cannot use `defer pluginMu.RUnlock()`,
// because it must release the registry lock BEFORE invoking plugin-owned file
// I/O (a slow or hanging disk read must not block registration). That forces a
// manual unlock on every return path, which is precisely the shape that
// silently grows a missed unlock (deadlock) or a double unlock (panic) as the
// function is edited later.
//
// A `-race` run alone does NOT cover this: the race detector only reports
// conflicts that actually occur, so with no concurrent access it reports
// nothing and reads as green. The goroutines below are what give -race
// something to observe, and a missed/double unlock fails here as a hang or a
// panic rather than passing quietly.
//
// The four distinct exit paths are covered deliberately:
//  1. content-backed hit WITH a live source (unlock, then read outside the lock)
//  2. content-backed hit with NO source (unlock, then snapshot fallback)
//  3. disabled-owner skip, which must not consume the entry and must still
//     reach the terminal not-found unlock
//  4. unknown topic, the terminal not-found unlock at the bottom
func TestGetExcluding_ConcurrentReadsAndRegistrations(t *testing.T) {
	const (
		owner      = "test-concurrency-plugin"
		liveTopic  = "concurrency-live-topic"
		snapTopic  = "concurrency-snapshot-topic"
		offTopic   = "concurrency-disabled-topic"
		offOwner   = "test-concurrency-disabled-plugin"
		liveBody   = "live body from disk"
		snapBody   = "snapshot body"
		goroutines = 24
		iterations = 40
	)

	dir := t.TempDir()
	livePath := filepath.Join(dir, "live.md")
	if err := os.WriteFile(livePath, []byte(liveBody), 0600); err != nil {
		t.Fatal(err)
	}

	RegisterPluginTopicWithSource(owner, liveTopic, "live", "unused snapshot", livePath, os.ReadFile)
	RegisterPluginTopicWithContent(owner, snapTopic, "snapshot only", snapBody)
	RegisterPluginTopicWithContent(offOwner, offTopic, "disabled owner", "must not be served")

	disabled := map[string]struct{}{offOwner: {}}

	var wg sync.WaitGroup
	errs := make(chan string, goroutines*iterations)

	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				switch (g + i) % 4 {
				case 0: // path 1: live source
					if got, ok := GetExcluding(liveTopic, "", nil); !ok || got != liveBody {
						errs <- "live topic: ok=" + boolStr(ok) + " body=" + got
					}
				case 1: // path 2: snapshot-only
					if got, ok := GetExcluding(snapTopic, "", nil); !ok || got != snapBody {
						errs <- "snapshot topic: ok=" + boolStr(ok) + " body=" + got
					}
				case 2: // path 3: disabled owner must be skipped, then not-found
					if got, ok := GetExcluding(offTopic, "", disabled); ok {
						errs <- "disabled topic was served: " + got
					}
				case 3: // path 4: terminal not-found
					if _, ok := GetExcluding("concurrency-topic-that-does-not-exist", "", nil); ok {
						errs <- "unknown topic reported found"
					}
				}
				// Concurrent WRITER contending for the same mutex. This is what
				// turns a missed RUnlock into a hang instead of a pass.
				if i%8 == 0 {
					RegisterPluginTopicWithSource(owner, liveTopic, "live", "unused snapshot", livePath, os.ReadFile)
				}
				// Listing takes the same RLock; interleave it so a leaked read
				// lock surfaces here too.
				_ = TopicsExcluding(disabled)
			}
		}(g)
	}

	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
