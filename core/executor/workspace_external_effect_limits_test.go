package executor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfake"
)

func effectOutputSnapshot(t *testing.T, data string, destinations []string) *effectSnapshot {
	t.Helper()
	root := t.TempDir()
	input := filepath.Join(root, "output")
	if err := os.WriteFile(input, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git unavailable")
	}
	// An empty configuration listing, as real Git prints with no config, lets
	// the advertisement reader establish its redirect policy.
	fake := gitfake.New(t, gitfake.Version("2.36.0"), "if [ \"$1\" = check-ref-format ]; then exec '"+realGit+"' \"$@\"; fi\nif [ \"$1\" = config ]; then exit 0; fi\ncat '"+input+"'\n")
	return &effectSnapshot{git: fake.Path, reader: root, env: os.Environ(), destinations: destinations}
}

func TestExternalEffectObjectOutputLimits(t *testing.T) {
	for _, mode := range []string{"command", "aggregate", "manifest", "file"} {
		t.Run(mode, func(t *testing.T) {
			switch mode {
			case "command":
				s := effectOutputSnapshot(t, strings.Repeat("x", effectAdvertisementLimit+1), nil)
				if _, err := (&effectGraphReader{snapshot: s}).read(t.Context(), s.reader, "version"); err == nil {
					t.Fatal("oversized graph command accepted")
				}
			case "aggregate":
				s := effectOutputSnapshot(t, "observation", nil)
				if _, err := (&effectGraphReader{snapshot: s, objectBytes: effectAggregateLimit}).read(t.Context(), s.reader, "version"); err == nil {
					t.Fatal("aggregate graph limit ignored")
				}
			case "manifest":
				_, ws := resultFixture(t)
				if _, err := writeEffectManifest(ws.RootDir, &effectManifest{Identity: strings.Repeat("x", effectAggregateLimit)}); err == nil {
					t.Fatal("oversized manifest accepted")
				}
			case "file":
				file, err := os.CreateTemp(t.TempDir(), "oversized-*")
				if err != nil {
					t.Fatal(err)
				}
				if err := file.Truncate(effectAggregateLimit + 1); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err := readEffectFile(file.Name(), effectAggregateLimit, true); err == nil {
					t.Fatal("oversized evidence file accepted")
				}
			}
		})
	}
}

func TestConfiguredGitRefsAggregateLimit(t *testing.T) {
	line := strings.Repeat("a", 40) + "\trefs/heads/foreign\n"
	data := strings.Repeat(line, effectAdvertisementLimit/len(line))
	s := effectOutputSnapshot(t, data, []string{"a", "b", "c", "d"})
	if _, err := s.postcheck(t.Context(), s.reader, effectOptions(t.Context())); err != nil {
		t.Fatalf("bounded aggregate control: %v", err)
	}
	s.destinations = append(s.destinations, "e")
	if _, err := s.postcheck(t.Context(), s.reader, effectOptions(t.Context())); err == nil {
		t.Fatal("aggregate advertisement limit ignored")
	}
}

func TestExternalEffectIncompleteObjectGraphs(t *testing.T) {
	for _, phase := range []string{"baseline", "postcheck"} {
		for _, mode := range []string{"shallow", "grafts", "alternate", "promisor"} {
			t.Run(phase+"/"+mode, func(t *testing.T) {
				ws, remote, seed := effectPublicationFixture(t)
				makeIncomplete := func() {
					switch mode {
					case "shallow":
						path := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "shallow")
						if err := os.WriteFile(path, []byte(worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
					case "grafts":
						path := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "info/grafts")
						if err := os.WriteFile(path, []byte(worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
					case "alternate":
						path := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects/info/alternates")
						if err := os.WriteFile(path, []byte(filepath.Join(t.TempDir(), "absent-alternate")+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
					case "promisor":
						worktreeCharacterizationGit(t, ws.RootDir, "config", "extensions.partialClone", "fixture")
					}
				}
				if phase == "baseline" {
					makeIncomplete()
				}
				calls := 0
				engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
					calls++
					// A real remote delta requires complete attribution evidence.
					worktreeCharacterizationGit(t, remote, "update-ref", "refs/tags/foreign", seed)
					makeIncomplete()
					return gate.StageOutput{Data: "blocked"}, nil
				}}
				output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
				var unavailable *ExternalEffectCheckError
				var recovery *ExternalEffectRecoveryError
				if phase == "baseline" {
					if !errors.As(err, &unavailable) || calls != 0 {
						t.Fatalf("incomplete baseline entered engine: calls=%d err=%v", calls, err)
					}
				} else if !errors.As(err, &recovery) || calls != 1 || output.Data != nil {
					t.Fatalf("incomplete postcheck released output: %+v calls=%d err=%v", output, calls, err)
				}
			})
		}
	}
}

func TestExternalEffectCorruptObjectHashFailsClosed(t *testing.T) {
	_, ws := resultFixture(t)
	before, err := newEffectSnapshot(t.Context(), ws.RootDir, effectOptions(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	defer before.close()
	r := &effectGraphReader{snapshot: before}
	old := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
	replacement := effectCommitTree(t, ws.RootDir, worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD^{tree}"), "different object bytes", old)
	if !validResultObjectID(old) || !validResultObjectID(replacement) {
		t.Fatal("invalid fixture object id")
	}
	objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	target := filepath.Join(objects, old[:2], old[2:])
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	// Reuse Git's compressed object and the existing copy helper; no test
	// implements Git object encoding or hashing.
	if err := copyFile(filepath.Join(objects, replacement[:2], replacement[2:]), target, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.closure(t.Context(), ws.RootDir, old, "sha1"); err == nil {
		t.Fatal("parseable object with wrong hash accepted as complete graph")
	}
	if _, _, _, err := r.inventory(t.Context(), ws.RootDir); err == nil {
		t.Fatal("corrupt baseline inventory accepted")
	}
}

func TestConfiguredGitRefsEndpointCountLimit(t *testing.T) {
	_, ws := resultFixture(t)
	base := t.TempDir()
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", filepath.Join(base, "endpoint-00"))
	for i := 0; i < 32; i++ {
		worktreeCharacterizationGit(t, ws.RootDir, "config", "--add", "remote.origin.pushurl", filepath.Join(base, fmt.Sprintf("endpoint-%02d", i)))
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if _, destinations, err := effectDestinations(t.Context(), git, ws.RootDir); err != nil || len(destinations) != 32 {
		t.Fatalf("32-endpoint control failed: count=%d err=%v", len(destinations), err)
	}
	worktreeCharacterizationGit(t, ws.RootDir, "config", "--add", "remote.origin.pushurl", filepath.Join(base, "endpoint-32"))
	if _, _, err := effectDestinations(t.Context(), git, ws.RootDir); err == nil {
		t.Fatal("33 configured endpoints accepted")
	}
}

func TestConfiguredGitRefsIndependentDeadlines(t *testing.T) {
	for _, scope := range []string{"phase", "endpoint"} {
		t.Run(scope, func(t *testing.T) {
			s := effectOutputSnapshot(t, strings.Repeat("a", 40)+"\trefs/heads/control\n", []string{"local-only"})
			options := ExternalEffectCheckOptions{Timeout: 5 * time.Second, EndpointTimeout: 5 * time.Second}
			if _, err := s.postcheck(t.Context(), s.reader, options); err != nil {
				t.Fatalf("live deadline control failed: %v", err)
			}
			if scope == "phase" {
				options.Timeout = time.Nanosecond
			} else {
				options.EndpointTimeout = time.Nanosecond
			}
			if _, err := s.postcheck(t.Context(), s.reader, options); err == nil {
				t.Fatalf("%s deadline ignored", scope)
			}
		})
	}
}

func TestExternalEffectLocalEndpointMapping(t *testing.T) {
	for _, tc := range []struct{ destination, want string }{
		{"/local/repository", "/local/repository"},
		{"file:///local/repository", "/local/repository"},
		{"file://localhost/local/repository", "/local/repository"},
		{"file:/local/repository", ""},
		{"git@example.invalid:/local/repository", ""},
		{"file:///local/repository?query", ""},
		{"file:///local/repository#fragment", ""},
		{"file://user@localhost/local/repository", ""},
	} {
		t.Run(tc.destination, func(t *testing.T) {
			if got := localEffectDestination(tc.destination); got != tc.want {
				t.Fatalf("endpoint mapped outside its local-file spelling: got=%q want=%q", got, tc.want)
			}
		})
	}
}
