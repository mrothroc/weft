//go:build unix

package executor

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
)

const fleetGitUpdateHook = "fleetgit/hooks/update"

func TestFleetGitServerUpdateHook(t *testing.T) {
	for _, name := range []string{"first creation", "overwrite", "equal OID update", "delete", "delete with only hook", "outside namespace"} {
		t.Run(name, func(t *testing.T) {
			f := newFleetGitFixture(t)
			managedCommit(t, f.checkout, "result")
			head := gitfixture.Run(t, f.checkout, "rev-parse", "HEAD")
			ref := f.descriptor.ResultRef
			if name != "first creation" && name != "outside namespace" {
				gitfixture.Run(t, f.checkout, "push", f.results, f.descriptor.BaseOID+":"+ref)
			}
			gitfixture.Run(t, f.results, "config", "receive.denyDeletes", "true")
			gitfixture.Run(t, f.results, "config", "receive.denyNonFastForwards", "true")
			hook, err := os.ReadFile(fleetGitUpdateHook)
			if err != nil {
				t.Fatalf("read versioned fleet Git hook: %v", err)
			}
			// #nosec G703 -- installs the hook into this test-owned bare repository under t.TempDir.
			if err := os.WriteFile(filepath.Join(f.results, "hooks", "update"), hook, 0700); err != nil {
				t.Fatal(err)
			}
			before := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname) %(objectname)")

			if name == "equal OID update" {
				// Ordinary git push omits equal-OID commands as up to date.
				// Send the actual same-OID update directly to receive-pack.
				report := fleetGitEqualUpdate(t, f, ref)
				if !strings.Contains(report, "ng "+ref+" hook declined") {
					t.Errorf("server did not refuse explicit equal-OID update: %q", report)
				}
			} else {
				refspec := head + ":" + ref
				wantRefusal := "hook declined"
				switch name {
				case "outside namespace":
					refspec = head + ":refs/heads/main"
				case "delete":
					refspec, wantRefusal = ":"+ref, "deletion prohibited"
				case "delete with only hook":
					// Prove the hook independently of receive.denyDeletes.
					gitfixture.Run(t, f.results, "config", "receive.denyDeletes", "false")
					refspec = ":" + ref
				}
				cmd := exec.CommandContext(t.Context(), "git", "-C", f.checkout, "push", "--porcelain", f.results, refspec)
				out, err := cmd.CombinedOutput()
				if name == "first creation" {
					if err != nil {
						t.Fatalf("server rejected allowed creation: %v\n%s", err, out)
					}
					if got := gitfixture.Run(t, f.results, "rev-parse", ref); got != head {
						t.Fatalf("created ref = %s, want %s", got, head)
					}
					return
				}
				if err == nil || !strings.Contains(string(out), wantRefusal) {
					t.Errorf("raw push %s did not receive %q: %v\n%s", refspec, wantRefusal, err, out)
				}
			}
			if got := gitfixture.Run(t, f.results, "for-each-ref", "--format=%(refname) %(objectname)"); got != before {
				t.Fatalf("server changed refs after a refusal from %q to %q", before, got)
			}
		})
	}
}

func fleetGitEqualUpdate(t *testing.T, f fleetGitFixture, ref string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "-C", f.checkout, "pack-objects", "--stdout")
	cmd.Stdin = strings.NewReader("")
	pack, err := cmd.Output()
	if err != nil {
		t.Fatalf("generate empty pack: %v", err)
	}
	update := fmt.Sprintf("%s %s %s\x00report-status\n", f.descriptor.BaseOID, f.descriptor.BaseOID, ref)
	var wire bytes.Buffer
	fmt.Fprintf(&wire, "%04x%s0000", len(update)+4, update)
	wire.Write(pack)
	cmd = exec.CommandContext(t.Context(), "git", "receive-pack", "--stateless-rpc", f.results)
	cmd.Stdin = &wire
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	report, err := cmd.Output()
	if err != nil || !bytes.Contains(report, []byte("unpack ok\n")) {
		t.Fatalf("receive-pack failed before hook evaluation: %v, report=%q, stderr=%q", err, report, &stderr)
	}
	return string(report)
}
