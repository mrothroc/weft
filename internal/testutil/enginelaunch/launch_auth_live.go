//go:build engine_push_live && (darwin || linux)

package enginelaunch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
)

// RunLiveLaunchAuthentication is an opt-in native-auth smoke check, not a mock.
// It leaves the existing provider environment and HOME intact and supplies no
// credentials. Completion of the trivial prompt demonstrates the selected setup.
func RunLiveLaunchAuthentication(t *testing.T, kind string, factory func(string, bool, string) executor.AdapterFactory) {
	t.Helper()
	if os.Getenv("WEFT_ENGINE_LAUNCH_LIVE") != "1" {
		t.Skip("set WEFT_ENGINE_LAUNCH_LIVE=1 only after coordinator approval")
	}
	model := os.Getenv("WEFT_ENGINE_LAUNCH_LIVE_MODEL")
	if model == "" {
		t.Fatal("explicit nonsecret model selector required")
	}
	surface := os.Getenv("WEFT_ENGINE_LAUNCH_LIVE_SURFACE")
	if surface != "adhoc" && surface != "pool" {
		t.Fatal("explicit adhoc or pool surface required")
	}
	binary, err := exec.LookPath(kind)
	if err != nil {
		t.Fatal("selected native engine unavailable")
	}
	root := t.TempDir()
	launchGit(t, root, "init", "-q", "-b", "main")
	// Supply fixture-only identity and bypass inherited signing/hooks without
	// changing the native engine environment or any user Git configuration.
	launchGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath="+filepath.Join(root, ".git", "fixture-hooks"),
		"commit", "--allow-empty", "-qm", "seed")
	adapter, err := factory(binary, surface == "pool", root)(executor.ExecutorConfig{Model: model, ExecutionTimeout: 2 * time.Minute})
	if err != nil {
		t.Fatal("native adapter construction failed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "auth-control", Description: "Reply with exactly WEFT_AUTH_OK. Do not use tools, inspect files, or change any configuration."}}
	events, err := adapter.Execute(ctx, root, quest)
	if err != nil {
		t.Fatal("native authentication control did not start")
	}
	complete, marker, failed := false, false, false
	failure := "none"
	for event := range events {
		switch e := event.(type) {
		case executor.CompleteEvent:
			complete = true
			for _, evidence := range e.Evidence {
				if strings.Contains(evidence.Content, "WEFT_AUTH_OK") {
					marker = true
				}
			}
		case executor.FailedEvent:
			failed = true
			failure = sanitizeLiveAuthFailure(e.Reason)
		}
	}
	if ctx.Err() != nil || failed || !complete || !marker {
		t.Fatalf("native authentication/completion not demonstrated; failed event: %s", failure)
	}
	t.Log("real adapter completed trivial authenticated prompt with existing native setup")
}

// Native stderr may contain arbitrary provider responses, credentials or paths.
// Publish only a small diagnostic vocabulary, never arbitrary substrings. This
// retains startup/trust/authentication errors without inspecting secret values.
func sanitizeLiveAuthFailure(message string) string {
	const limit = 512
	const vocabulary = " cli execution failed executing codex pi exited with code error exit status stderr stdout not inside a trusted directory and skip-git-repo-check was specified git repository check please run login authentication unauthorized forbidden invalid api key credentials permission denied no such file or exec executable found in path start process timed out after context deadline exceeded cancelled canceled signal killed native output complete unavailable configuration launch "
	var out strings.Builder
	for _, word := range strings.Fields(message) {
		clean := strings.Trim(word, "\"':,.;()[]")
		if !strings.Contains(vocabulary, " "+strings.ToLower(clean)+" ") || clean == "" {
			clean = "[redacted]"
		}
		if out.Len()+len(clean)+1 > limit {
			break
		}
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(clean)
	}
	if out.Len() == 0 {
		return "[empty failed-event message]"
	}
	return out.String()
}
