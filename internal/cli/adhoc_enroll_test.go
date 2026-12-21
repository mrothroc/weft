package cli

import (
	"testing"
)

func TestAdhocEnrollCommandSurface(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"adhoc", "enroll"})
	if err != nil || cmd == nil || cmd.Name() != "enroll" {
		t.Fatalf("host enrollment command is not registered: %v", err)
	}
	for _, name := range []string{"root", "rotate", "json"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("enroll is missing flag --%s", name)
		}
	}
	for _, name := range []string{"plugin", "force", "expected-epoch", "finalize"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("enroll exposes an unapproved flag --%s", name)
		}
	}
}

func TestAdhocEnrollStaticEntry(t *testing.T) {
	for _, args := range [][]string{{"--verbose", "adhoc", "enroll", "--help"}, {"adhoc", "enroll", "--root", "/", "--json=false"}, {"adhoc", "enroll", "--", "extra"}, {"adhoc", "enroll", "--rotate=false"}, {"adhoc", "unknown"}, {"__complete", "adhoc", "enroll", "--"}} {
		if !issuerContextInvocation(resolveInvocation(rootCmd, args)) {
			t.Fatal("host enrollment entered ordinary startup", args)
		}
	}
	if issuerContextInvocation(resolveInvocation(rootCmd, []string{"--db", "adhoc", "version"})) {
		t.Fatal("unrelated flag value selected host ad hoc entry")
	}
}
