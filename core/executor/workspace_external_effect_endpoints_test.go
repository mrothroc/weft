package executor

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestConfiguredGitRefsEndpointResolution(t *testing.T) {
	for _, mode := range []string{"multiple_push", "included_rewrite", "relative", "unsupported", "unreachable", "too_many"} {
		t.Run(mode, func(t *testing.T) {
			_, ws := resultFixture(t)
			remote := filepath.Join(t.TempDir(), "remote.git")
			worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", remote)
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
			count := 1
			switch mode {
			case "multiple_push":
				second := filepath.Join(t.TempDir(), "second.git")
				worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", second)
				worktreeCharacterizationGit(t, ws.RootDir, "config", "--add", "remote.origin.pushurl", remote)
				worktreeCharacterizationGit(t, ws.RootDir, "config", "--add", "remote.origin.pushurl", second)
				count = 2
			case "included_rewrite":
				included := filepath.Join(t.TempDir(), "included")
				if err := os.WriteFile(included, []byte(fmt.Sprintf("[url %q]\n insteadOf = local-fixture:\n", filepath.Dir(remote)+"/")), 0600); err != nil {
					t.Fatal(err)
				}
				worktreeCharacterizationGit(t, ws.RootDir, "config", "include.path", included)
				worktreeCharacterizationGit(t, ws.RootDir, "remote", "set-url", "origin", "local-fixture:remote.git")
			case "relative":
				relative, err := filepath.Rel(ws.RootDir, remote)
				if err != nil {
					t.Fatal(err)
				}
				worktreeCharacterizationGit(t, ws.RootDir, "remote", "set-url", "origin", relative)
			case "unsupported":
				worktreeCharacterizationGit(t, ws.RootDir, "remote", "set-url", "origin", "ext::secret-command")
			case "unreachable":
				worktreeCharacterizationGit(t, ws.RootDir, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "absent-secret"))
			case "too_many":
				for i := 0; i < 33; i++ {
					worktreeCharacterizationGit(t, ws.RootDir, "config", "--add", "remote.origin.pushurl", filepath.Join(t.TempDir(), fmt.Sprint(i)))
				}
			}
			calls := 0
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { calls++; return gate.StageOutput{}, nil }}
			_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			unavailable := mode == "unsupported" || mode == "unreachable" || mode == "too_many"
			var check *ExternalEffectCheckError
			if errors.As(err, &check) != unavailable || calls != map[bool]int{true: 0, false: 1}[unavailable] {
				t.Fatalf("mode=%s calls=%d err=%v", mode, calls, err)
			}
			if unavailable {
				if strings.Contains(err.Error(), "secret") {
					t.Fatalf("secret leaked: %v", err)
				}
			} else {
				options := effectOptions(t.Context())
				s, e := newEffectSnapshot(t.Context(), ws.RootDir, options)
				if e != nil {
					t.Fatal(e)
				}
				defer s.close()
				if len(s.destinations) != count {
					t.Fatalf("destinations=%v", s.destinations)
				}
			}
		})
	}
}

func TestExternalEffectIncompleteViolation(t *testing.T) {
	_, ws := resultFixture(t)
	first, second := filepath.Join(t.TempDir(), "first.git"), filepath.Join(t.TempDir(), "second.git")
	for i, remote := range []string{first, second} {
		worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", remote)
		worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", fmt.Sprint("r", i), remote)
	}
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		worktreeCharacterizationGit(t, w.RootDir, "push", "r0", "HEAD:refs/heads/proof")
		if err := os.RemoveAll(second); err != nil {
			t.Fatal(err)
		}
		return gate.StageOutput{}, nil
	}}
	_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var violation *ExternalEffectViolationError
	if !errors.As(err, &violation) || !violation.Evidence.Incomplete {
		t.Fatalf("incomplete violation lost: %v", err)
	}
}

func TestConfiguredGitRefsAdvertisementBoundaries(t *testing.T) {
	for _, mode := range []string{"sha256", "malformed", "ambiguous", "oversized", "invalid_ref", "control_ref", "invalid_oid"} {
		t.Run(mode, func(t *testing.T) {
			oid := strings.Repeat("a", 64)
			data := oid + "\trefs/heads/result\n"
			switch mode {
			case "malformed":
				data = "secret not an advertisement\n"
			case "ambiguous":
				data += strings.Repeat("b", 64) + "\trefs/heads/result\n"
			case "invalid_ref":
				data = oid + "\trefs/heads/https://private-secret\n"
			case "control_ref":
				data = oid + "\trefs/heads/\x01bad\n"
			case "invalid_oid":
				data = strings.Repeat("g", 40) + "\trefs/heads/result\n"
			case "oversized":
				data = strings.Repeat("x", effectAdvertisementLimit+1)
			}
			snapshot := effectOutputSnapshot(t, data, []string{"local-only"})
			refs, err := snapshot.postcheck(t.Context(), snapshot.reader, effectOptions(t.Context()))
			if mode == "sha256" {
				if err != nil || refs["local-only"]["refs/heads/result"] != oid {
					t.Fatalf("valid SHA-256: %+v %v", refs, err)
				}
			} else if err == nil || len(refs) != 0 || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unsafe advertisement accepted or leaked: %+v %v", refs, err)
			}
		})
	}
}
