package cli

import (
	"strings"
	"testing"
)

// The user-facing `daemon` command noun was retired (release "Worker CLI + MCP
// redesign"). These tests pin the tombstone contract: the command is hidden
// from help/completion, and any invocation — bare or with the former
// subcommand args — errors with guidance to the replacements, with no
// back-compat alias and no passthrough.

// TestDaemonNoun_Removed_Bare asserts `weft daemon` errors with guidance that
// names both replacement commands.
func TestDaemonNoun_Removed_Bare(t *testing.T) {
	err := daemonCmd.RunE(daemonCmd, nil)
	if err == nil {
		t.Fatal("expected `weft daemon` to error (command removed)")
	}
	for _, want := range []string{"weft worker start", "weft scheduler start", "removed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to mention %q", err.Error(), want)
		}
	}
}

// TestDaemonNoun_Removed_Start proves the retired `weft daemon start` path
// resolves to the tombstone (not a real subcommand) and returns the same
// removed-command error — no passthrough, no alias. rootCmd.Find walks the
// command tree exactly as cobra would at dispatch, without triggering
// PersistentPreRun/App boot.
func TestDaemonNoun_Removed_Start(t *testing.T) {
	resolved, remaining, err := rootCmd.Find([]string{"daemon", "start"})
	if err != nil {
		t.Fatalf("Find(daemon start): %v", err)
	}
	if resolved != daemonCmd {
		t.Fatalf("`daemon start` resolved to %q, want the daemon tombstone", resolved.CommandPath())
	}
	// "start" is left as an arbitrary arg because the tombstone has no
	// subcommands — it will be handed to RunE, which always errors.
	if len(remaining) != 1 || remaining[0] != "start" {
		t.Fatalf("remaining args = %v, want [start] (no real subcommand consumed it)", remaining)
	}
	if resolved.HasSubCommands() {
		t.Fatal("daemon tombstone must carry no subcommands (no passthrough)")
	}
	// FParseErrWhitelist.UnknownFlags makes cobra ignore retired flags
	// (`--mode=worker`, `--json`, …) instead of failing at flag parsing with a
	// bare "unknown flag" error — so `weft daemon start --mode=worker` still
	// reaches the removed-command guidance.
	if !resolved.FParseErrWhitelist.UnknownFlags {
		t.Error("daemon tombstone must whitelist unknown flags so retired flags reach the guidance error")
	}
	// Behavioral proof: the retired flags parse without an "unknown flag"
	// error, so cobra hands control to RunE (which errors with guidance)
	// rather than failing at flag parsing.
	for _, retired := range [][]string{{"--mode=worker"}, {"--mode=scheduler"}, {"--json"}, {"--by", "executor"}} {
		if perr := resolved.ParseFlags(retired); perr != nil {
			t.Errorf("retired flags %v must be tolerated (not 'unknown flag'), got: %v", retired, perr)
		}
	}
	if runErr := resolved.RunE(resolved, remaining); runErr == nil ||
		!strings.Contains(runErr.Error(), "weft worker start") ||
		!strings.Contains(runErr.Error(), "weft scheduler start") {
		t.Fatalf("`daemon start` error = %v, want removed-command guidance naming worker+scheduler", runErr)
	}
}

// TestDaemonNoun_HiddenFromHelp asserts the tombstone is registered but hidden,
// so `weft daemon` is absent from --help and shell completion.
func TestDaemonNoun_HiddenFromHelp(t *testing.T) {
	if !daemonCmd.Hidden {
		t.Error("daemon tombstone must be Hidden (absent from --help/completion)")
	}
	registered := false
	for _, c := range rootCmd.Commands() {
		if c == daemonCmd {
			registered = true
			if !c.IsAvailableCommand() {
				// IsAvailableCommand returns false for hidden commands, so
				// it will not surface in the visible help listing.
				break
			}
			t.Error("daemon tombstone appears as an available (visible) command")
		}
	}
	if !registered {
		t.Error("daemon tombstone is not registered on rootCmd")
	}
}
