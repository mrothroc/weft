package redaction

import (
	"strings"
	"testing"
)

func emptyDiagnosticInventory(t *testing.T) {
	t.Helper()
	for _, key := range EnvKeys() {
		t.Setenv(key, "")
	}
}

func TestDiagnosticUnregisteredCredentials(t *testing.T) {
	emptyDiagnosticInventory(t)
	for _, tc := range []struct{ input, secret, keep string }{
		{"fatal: https://alice:opaque-passphrase@proxy.invalid/ refused", "alice:opaque-passphrase", "proxy.invalid"},
		{"HTTPS://encoded%40login@proxy.invalid/repo", "encoded%40login", "proxy.invalid"},
		{"ssh://opaque-login@", "opaque-login", "ssh://"},
		{"opaque-login@host: Permission denied (publickey).", "opaque-login", "Permission denied (publickey)"},
		{"decoded@login@host: Permission denied (publickey).", "decoded@login", "host: Permission denied"},
		{"'Decoded Login'@host: Permission denied (publickey).", "Decoded Login", "Permission denied"},
		{"opaque-login@[2001:db8::1]:repo", "opaque-login", "2001:db8::1"},
		{"opaque-login@host's password:", "opaque-login", "password:"},
		{"Decoded Login@host: Permission denied (publickey).", "Decoded", "Permission denied"},
		{"Decoded Login@host's password:", "Decoded", "password:"},
		{`ssh: Decoded\ Login@host: Permission denied (publickey).`, "Decoded", "Permission denied"},
		{"debug1: Authenticating to host:22 as 'transformed-login'", "transformed-login", "Authenticating to host:22"},
		{"Authentication failed for 'transformed-login'", "transformed-login", "Authentication failed"},
		{"--password=x causal-marker", "=x", "causal-marker"},
		{"--proxy-user alice:p causal-marker", "alice:p", "causal-marker"},
		{"-u alice:p causal-marker", "alice:p", "causal-marker"},
		{"-c private.setting=opaque-value causal-marker", "opaque-value", "causal-marker"},
		{"https://host/repo?token=x&mode=safe", "token=x", "https://host"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got := SanitizeDiagnostic(tc.input)
			if strings.Contains(got, tc.secret) || !strings.Contains(got, tc.keep) {
				t.Fatalf("unsafe or unattributable diagnostic: %q", got)
			}
		})
	}
}

func TestDiagnosticBenignControls(t *testing.T) {
	emptyDiagnosticInventory(t)
	for _, input := range []string{
		"https://host.invalid/repo?mode=safe",
		"contact person@example.invalid for details",
		"source.go:123 refs/heads/main 0123456789abcdef Permission denied (publickey)",
	} {
		if got := SanitizeDiagnostic(input); got != input {
			t.Fatalf("benign attribution changed: %q => %q", input, got)
		}
	}
}

func TestDiagnosticDefaultPreservesPathsAndMasksCredentials(t *testing.T) {
	emptyDiagnosticInventory(t)
	input := `store "/abs/x" does not exist; request https://alice:opaque-passphrase@proxy.invalid/repo` + "\nssh: opaque-login@host.invalid: Permission denied (publickey)."
	got := SanitizeDiagnostic(input)
	if !strings.HasPrefix(got, `store "/abs/x" does not exist; request `) || strings.Contains(got, "alice") || strings.Contains(got, "opaque-passphrase") || strings.Contains(got, "opaque-login") || !strings.Contains(got, "host.invalid") || !strings.Contains(got, "proxy.invalid/repo") || strings.Contains(got, "<path>") {
		t.Fatalf("default path/credential policy changed: %q", got)
	}
	for _, sanitize := range []func(string) string{
		func(text string) string { return SanitizeDiagnosticWithRoots(text, nil) },
		func(text string) string { return SanitizeDiagnosticForPublication(text, nil) },
		SanitizeDiagnosticForCache,
	} {
		safe := sanitize(input)
		if strings.Contains(safe, "/abs/x") || !strings.Contains(safe, "<path>") || strings.Contains(safe, "alice") || strings.Contains(safe, "opaque-passphrase") || strings.Contains(safe, "opaque-login") || !strings.Contains(safe, "host.invalid") || !strings.Contains(safe, "proxy.invalid/repo") {
			t.Fatalf("observer path/credential policy weakened: %q", safe)
		}
	}
}

func TestDiagnosticStreamDefaultPreservesPathsAndMasksCredentials(t *testing.T) {
	emptyDiagnosticInventory(t)
	input := `store "/abs/x" does not exist; request https://alice:opaque-passphrase@proxy.invalid/repo` + "\nssh: opaque-login@host.invalid: Permission denied (publickey)."
	for at := 0; at <= len(input); at++ {
		stream, err := NewDiagnosticStream()
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(append(append(stream.Push(input[:at]), stream.Push(input[at:])...), stream.Finish()...), "")
		if !strings.Contains(got, `"/abs/x"`) || strings.Contains(got, "alice") || strings.Contains(got, "opaque-passphrase") || strings.Contains(got, "opaque-login") || !strings.Contains(got, "host.invalid") || !strings.Contains(got, "proxy.invalid/repo") || strings.Contains(got, "<path>") {
			t.Fatalf("default stream split %d changed path/credential policy: %q", at, got)
		}
	}
}
