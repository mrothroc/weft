//go:build unix

package pi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestPiNativeWorkerSessionWithIgnoredArtifact(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	workspace := physicalTemp(t)
	if err := os.WriteFile(filepath.Join(workspace, ".gitignore"), []byte("/.weft/*\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", ".gitignore"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "base"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = workspace
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	binary, _ := nativePiFakeWithBeforeOutput(t, executortest.CommitCleanWorkspace+`
mkdir -p .weft/artifacts
printf '{}\n' > .weft/artifacts/design-verdict.json
fixture_commit "review verdict"
`)
	request := retainedRequest(t, physicalTemp(t), nil)
	factory := NewWorkerAdapterFactory(false, coreexecutor.VerbosityQuiet, func(string) (string, error) { return binary, nil })
	adapter, err := factory(executor.ExecutorConfig{
		Name: "pi", Model: "review-model",
		Invocation: &executor.InvocationSettings{Session: request},
	})
	if err != nil {
		t.Fatal(err)
	}
	events, err := adapter.Execute(t.Context(), workspace, &executor.Quest{
		Task: executor.TaskIdentity{ID: "fixture", Description: "- review the stored design"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var session coreexecutor.AffinitySession
	var completed bool
	for event := range events {
		switch ev := event.(type) {
		case executor.NativeSessionEvent:
			session = ev.Session
		case executor.CompleteEvent:
			if session.SessionID != "native-pi" || session.Digest == "" || filepath.Dir(session.Locator) != request.Directory {
				t.Fatalf("completion without a retained native session: %+v", session)
			}
			var stdout, stderr string
			for _, evidence := range ev.Evidence {
				switch evidence.Type {
				case executor.EvidenceTypeOutput:
					stdout = evidence.Content
				case executor.EvidenceTypeLogs:
					stderr = evidence.Content
				}
			}
			if stdout != "answer" || !strings.Contains(stderr, "nothing to commit") {
				t.Errorf("expected assistant text on stdout and Git diagnostics on stderr, got stdout=%q stderr=%q", stdout, stderr)
			}
			completed = true
		case executor.FailedEvent:
			t.Fatalf("native worker launch failed: %s", ev.Reason)
		}
	}
	if !completed {
		t.Fatal("native worker launch did not complete")
	}
}
