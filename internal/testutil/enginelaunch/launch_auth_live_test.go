//go:build engine_push_live && (darwin || linux)

package enginelaunch

import (
	"strings"
	"testing"
)

func TestSanitizeLiveAuthFailure(t *testing.T) {
	message := "codex exited with code 1: Not inside a trusted directory and --skip-git-repo-check was not specified. /Users/operator/private sk-secret-marker https://user:password@example.invalid token=secret"
	got := sanitizeLiveAuthFailure(message)
	if !strings.Contains(got, "Not inside a trusted directory") {
		t.Fatalf("startup diagnosis lost: %s", got)
	}
	for _, secret := range []string{"/Users", "operator", "sk-secret", "password", "example.invalid", "token=secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("unsafe diagnostic contains %q", secret)
		}
	}
	if got := sanitizeLiveAuthFailure(strings.Repeat(message, 100)); len(got) > 512 {
		t.Fatalf("diagnostic exceeds bound: %d", len(got))
	}
	if got := sanitizeLiveAuthFailure(""); got != "[empty failed-event message]" {
		t.Fatalf("empty diagnosis: %q", got)
	}
}
