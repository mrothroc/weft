package cli

import (
	"testing"
)

func TestStartupVersionClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"flag", []string{"--version"}, true},
		{"true", []string{"--version=true"}, true},
		{"command", []string{"version"}, true},
		{"persistent value", []string{"--db", "ignored", "version"}, true},
		{"false", []string{"--version=false"}, false},
		{"terminator", []string{"--", "--version"}, false},
		{"flag as value", []string{"--db", "--version"}, false},
		{"command as value", []string{"--db", "version"}, false},
		{"help wins", []string{"--help", "--version"}, false},
		{"command help", []string{"version", "--help"}, false},
		{"unknown flag", []string{"--version", "--unknown"}, false},
		{"other command", []string{"plugin", "list"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := startupVersionRequested(resolveInvocation(rootCmd, tc.args)); got != tc.want {
				t.Fatalf("classification %v = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}
