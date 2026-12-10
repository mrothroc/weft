//go:build unix

package trust

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersistentProjectResultDelivery(t *testing.T) {
	for _, override := range []bool{false, true} {
		t.Run(fmt.Sprintf("runtime_override_%t", override), func(t *testing.T) {
			f := newFixture(t, override, baseWorkflow, "")
			f.dispatch()
			f.waitSettled("delivered")
			f.assertGitExecution()
			if status := f.taskObject()["status"]; status != "delivered" {
				t.Fatalf("fixture execution did not complete: %v", status)
			}
			branch, head, base := f.observed("branch"), f.observed("head"), f.observed("base")
			f.git("merge-base", "--is-ancestor", base, head)
			if f.git("rev-parse", branch) != head || f.git("show", head+":answer.txt") != "delivered" {
				t.Error("cleanup failed to retain committed delivery on its branch")
			}
			if _, err := os.Stat(f.observed("cwd")); !os.IsNotExist(err) {
				t.Errorf("successful workspace not cleaned: %v", err)
			}
			source, err := os.ReadFile(filepath.Join(f.env.Root, "answer.txt"))
			if err != nil || string(source) != "base\n" {
				t.Errorf("source checkout changed: %q %v", source, err)
			}
			t.Log("characterization: real dispatch, project Git cwd, retained commit/branch, unchanged source, cleanup and no push pass today")
			summary := f.terminalReason("delivered")
			descriptor := fmt.Sprintf("workspace_result_ref repository_common_dir=%q branch=%s base_commit=%s head_commit=%s", f.observed("common"), branch, base, head)
			if !strings.HasSuffix(summary, "; "+descriptor) {
				t.Errorf("terminal report omitted exact workspace result descriptor %q: %s", descriptor, summary)
			}
		})
	}
}

func TestPersistentProjectUnreachableResult(t *testing.T) {
	for _, fault := range []string{"branch_missing", "head_unreachable"} {
		for _, override := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/runtime_override_%t", fault, override), func(t *testing.T) {
				f := newFixture(t, override, baseWorkflow, fault)
				f.dispatch()
				settled := f.waitSettled("blocked", "escalated")
				switch settled {
				case "blocked", "escalated":
					t.Logf("%s unreachable result settled as %s", fault, settled)
				case "":
					// A nonterminal recovery diagnostic is the other valid refusal
					// of an unreachable result; assertNotDelivered checks its
					// final_state below.
					t.Logf("%s unreachable result stayed nonterminal on the recovery diagnostic", fault)
				default:
					t.Fatalf("%s unreachable result settled as %q, want blocked, escalated or nonterminal recovery", fault, settled)
				}
				f.assertGitExecution()
				branch, head := f.observed("branch"), f.observed("head")
				// Repair only the disposable fixture ref so fixture removal cannot leak a registration.
				f.git("update-ref", branch, head)
				f.assertNotDelivered(fault)
				if _, err := os.Stat(f.observed("cwd")); err != nil {
					t.Errorf("%s completion refusal did not retain result workspace: %v", fault, err)
				}
				for _, entry := range f.history() {
					if entry["new_status"] == "completed" || entry["new_status"] == "delivered" {
						t.Errorf("%s result was unreachable but received Complete: %v", fault, entry)
					}
				}
			})
		}
	}
}

func TestPersistentProjectProvisionFailure(t *testing.T) {
	for _, override := range []bool{false, true} {
		t.Run(fmt.Sprintf("runtime_override_%t", override), func(t *testing.T) {
			f := newFixture(t, override, baseWorkflow, "provision_error")
			f.dispatch()
			f.waitSettled("blocked")
			if _, err := os.Stat(filepath.Join(f.observation, "add-refused")); err != nil {
				t.Fatalf("real managed worktree-add failure was not reached: %v", err)
			}
			if _, err := os.Stat(filepath.Join(f.observation, "cwd")); !os.IsNotExist(err) {
				t.Errorf("partial workspace entered executor after Provision error: %v", err)
			}
			f.assertNotDelivered("provision_error")
			if status := f.taskObject()["status"]; status != "blocked" {
				t.Fatalf("provision failure was not reported once as blocked: %v", status)
			}
			reason := f.terminalReason("blocked")
			t.Logf("characterization: add refusal reached, zero engine entries, blocked reason=%q", reason)
			if !strings.HasPrefix(reason, "WORKSPACE_FAILURE:") {
				t.Errorf("provision terminal report lacks typed WORKSPACE_FAILURE class: %s", reason)
			}
		})
	}
}
