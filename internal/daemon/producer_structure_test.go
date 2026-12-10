package daemon_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Producer code is present before the legacy deletion. Keep this census shared
// with the post-deletion structural check so both commits guard the new path.
func producerSchedulingFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, pattern := range []string{"producer*.go", filepath.Join("dispatch", "scheduler*.go"), filepath.Join("dispatch", "admissionstore", "scheduler*.go"), filepath.Join("daemonproto", "scheduler*.go"), filepath.Join("..", "cli", "daemon_scheduler*.go"), filepath.Join("..", "cli", "scheduler.go")} {
		found, err := filepath.Glob(pattern)
		if err != nil || len(found) == 0 {
			t.Fatalf("missing scheduling corpus %s: %v", pattern, err)
		}
		files = append(files, found...)
	}
	return files
}
func TestSchedulerProducer_ProducerNoExecutionPath(t *testing.T) {
	forbidden := regexp.MustCompile(`\b(RuntimeDispatcher|DispatchAttempt|QueueLeaseClaimer|startupExecutor|drainAttemptSource)\b|\bNewRunnerRuntime\s*\(|\.\s*Execute\s*\(|\bTO` + `DO\b|panic\(\s*"not ` + `implemented|IMPLEMENT_ME`)
	seenProducer := false
	for _, file := range producerSchedulingFiles(t) {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if file == "producer.go" {
			seenProducer = true
		}
		if forbidden.Match(raw) {
			t.Errorf("scheduler execution/placeholder path remains in %s", file)
		}
	}
	if !seenProducer {
		t.Fatal("producer.go omitted from structural census")
	}
}
