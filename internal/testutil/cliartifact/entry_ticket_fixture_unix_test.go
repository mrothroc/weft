//go:build unix

package cliartifact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func guardedFixtureOverlay(t *testing.T) (map[string][]byte, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	nonce := filepath.Base(directory)
	if err := os.WriteFile(filepath.Join(directory, "nonce"), []byte(nonce), 0600); err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{
		"tools/cli-test-build-context/p2_fixture_entry_guard.go": entryTicketSource(directory, nonce),
	}, directory
}

func guardedOwnerArtifact(t *testing.T) string {
	t.Helper()
	overlay, _ := guardedFixtureOverlay(t)
	return sharedArtifact(t, "./tools/cli-test-build-context", []string{"build"}, overlay, nil)
}

func testR15EntryTicket(t *testing.T) {
	checkShimGroupKill(t)
	overlay, directory := guardedFixtureOverlay(t)
	// This deliberately recursive fixture is a serial chain. Every copy enters
	// the independently compiled init before this mutable main can spawn.
	overlay["tools/cli-test-build-context/main.go"] = []byte(`package main
import("os";"os/exec")
func main(){cmd:=exec.Command(os.Args[0]);cmd.Stdout=os.Stdout;cmd.Stderr=os.Stderr;if err:=cmd.Run();err!=nil{os.Exit(97)}}
`)
	binary := sharedArtifact(t, "./tools/cli-test-build-context", []string{"build"}, overlay, nil)
	out, err, expired := runBoundedShim(t, binary, os.Environ())
	if expired || err == nil || !strings.Contains(out, "fixture_entry_ticket_refused: exhausted") {
		t.Fatalf("direct self-exec did not hit independent entry ceiling: timeout=%v err=%v output=%s", expired, err, out)
	}
	for n := range 4 {
		if _, err := os.Stat(filepath.Join(directory, "entry-"+string(rune('0'+n)))); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("WATCHED refusal: direct self-exec, four accepted entries, fifth refused before main; %s", strings.TrimSpace(out))
}
