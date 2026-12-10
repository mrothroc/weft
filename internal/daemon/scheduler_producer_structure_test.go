package daemon_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var schedulerExecutionSource = regexp.MustCompile(`\b(RuntimeDispatcher|DispatchAttempt|QueueLeaseClaimer|startupExecutor|drainAttemptSource)\b|\bNewRunnerRuntime\s*\(|\.\s*Execute\s*\(`)
var schedulerPlaceholderSource = regexp.MustCompile(`\bTO` + `DO\b|panic\(\s*"not ` + `implemented|IMPLEMENT_ME`)

func schedulerSourceViolation(source string) bool {
	return schedulerExecutionSource.MatchString(source) || schedulerPlaceholderSource.MatchString(source)
}

// No legacy allowlist: scan every production scheduler file and the composition
// root. Source controls prove the check refuses both execution and placeholders.
func TestSchedulerProducer_NoExecutionPath(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("scheduler", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("scheduler corpus missing: %v", err)
	}
	files = append(files, producerSchedulingFiles(t)...)
	files = append(files, "daemon.go", "scheduler_payload.go", filepath.Join("..", "cli", "daemon_runtime.go"))
	scanned := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		if schedulerSourceViolation(string(source)) {
			t.Errorf("scheduler execution/placeholder path remains in %s", file)
		}
	}
	if scanned < 3 {
		t.Fatal("scheduler source corpus was not scanned")
	}
	for _, source := range []string{
		"package scheduler; func run(){aliased.NewRunnerRuntime()}",
		"package scheduler; type RuntimeDispatcher struct{}",
		"package scheduler; func run(){owned.Execute(ctx, root, spec)}",
		"package scheduler; func drainAttemptSource(){}",
		"package scheduler; // TO" + "DO " + "implement submission",
		"package scheduler; func run(){panic(\"not implemented\")}",
	} {
		if !schedulerSourceViolation(source) {
			t.Errorf("source guard accepted negative control: %s", source)
		}
	}
	if schedulerSourceViolation("package scheduler; func submit(){service.SubmitSchedulerWindow(ctx, backend, contract, window, limit, owner)}") {
		t.Fatal("source guard rejected Service submission control")
	}
}
