package moduleproxy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newPublicationFixture writes a minimal root workspace that requires the two
// nested modules. It commits the fixture so a test can tag the published
// version and then stage a change. Everything lives under t.TempDir().
func newPublicationFixture(t *testing.T, coreVersion string) string {
	t.Helper()
	repo := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GOMODCACHE", filepath.Join(home, "mod"))
	t.Setenv("GOENV", "off")
	t.Setenv("GOWORK", "off")
	t.Setenv(PublishedEnv, "0")
	files := map[string]string{
		"LICENSE":              "fixture license\n",
		"go.mod":               "module wefthq.dev/weft\n\ngo 1.24.0\n\nrequire (\n\twefthq.dev/weft/core " + coreVersion + "\n\twefthq.dev/weft/sdlc-contract v0.1.0\n)\n",
		"go.sum":               "",
		"core/go.mod":          "module wefthq.dev/weft/core\n\ngo 1.24.0\n",
		"core/api.go":          "package core\nconst Value = 1\n",
		"sdlc-contract/go.mod": "module wefthq.dev/weft/sdlc-contract\n\ngo 1.24.0\n",
	}
	for path, content := range files {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "--template=", "-b", "main"},
		{"add", "--force", "."},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
			"-c", "commit.gpgSign=false", "commit", "-qm", "fixture"},
	} {
		if _, err := git(repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

// addOrigin points repo's origin at a reachable bare repository. The bare
// remote may carry no tags; ls-remote still succeeds.
func addOrigin(t *testing.T, repo, remote string) {
	t.Helper()
	if _, err := git(repo, "remote", "add", "origin", remote); err != nil {
		t.Fatal(err)
	}
}

func newBareOrigin(t *testing.T) string {
	t.Helper()
	remote := t.TempDir()
	if _, err := git(remote, "init", "--bare", "-q"); err != nil {
		t.Fatal(err)
	}
	return remote
}

func tagFixture(t *testing.T, repo, tag string) {
	t.Helper()
	if _, err := git(repo, "-c", "tag.gpgSign=false", "tag", tag, "HEAD"); err != nil {
		t.Fatal(err)
	}
}

func stageCoreChange(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "core", "api.go"), []byte("package core\nconst Value = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := git(repo, "add", "core/api.go"); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshSumsRefusesPublishedTag(t *testing.T) {
	repo := newPublicationFixture(t, "v0.1.0")
	addOrigin(t, repo, newBareOrigin(t))
	tagFixture(t, repo, "core/v0.1.0")
	tagFixture(t, repo, "sdlc-contract/v0.1.0")
	stageCoreChange(t, repo)

	err := RefreshSums(repo)
	if !errors.Is(err, ErrCheckout) {
		t.Fatalf("expected the published-tag refusal, got %v", err)
	}
	for _, want := range []string{"wefthq.dev/weft/core", "v0.1.0", "v0.1.1"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not name %q", err, want)
		}
	}
}

func TestRefreshSumsAcceptsNextVersion(t *testing.T) {
	repo := newPublicationFixture(t, "v0.1.1")
	addOrigin(t, repo, newBareOrigin(t))
	tagFixture(t, repo, "core/v0.1.0")
	tagFixture(t, repo, "sdlc-contract/v0.1.0")
	stageCoreChange(t, repo)

	if err := RefreshSums(repo); err != nil {
		t.Fatalf("an untagged core v0.1.1 must refresh: %v", err)
	}
	sums, err := os.ReadFile(filepath.Join(repo, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sums), "wefthq.dev/weft/core v0.1.1 ") {
		t.Fatalf("go.sum does not pin the bumped core version:\n%s", sums)
	}
}

func TestRefreshSumsUnchangedPublishedTagPasses(t *testing.T) {
	repo := newPublicationFixture(t, "v0.1.0")
	addOrigin(t, repo, newBareOrigin(t))
	tagFixture(t, repo, "core/v0.1.0")
	tagFixture(t, repo, "sdlc-contract/v0.1.0")

	if err := RefreshSums(repo); err != nil {
		t.Fatalf("an unchanged published module must still refresh: %v", err)
	}
}

func TestRefreshSumsUnreachableRemoteRefuses(t *testing.T) {
	repo := newPublicationFixture(t, "v0.1.0")
	addOrigin(t, repo, newBareOrigin(t))
	tagFixture(t, repo, "core/v0.1.0")
	tagFixture(t, repo, "sdlc-contract/v0.1.0")
	if err := RefreshSums(repo); err != nil {
		t.Fatalf("seed the sums with a reachable origin: %v", err)
	}

	bogus := "file://" + filepath.Join(t.TempDir(), "does-not-exist.git")
	if _, err := git(repo, "remote", "set-url", "origin", bogus); err != nil {
		t.Fatal(err)
	}
	err := RefreshSums(repo)
	if !errors.Is(err, ErrCheckout) {
		t.Fatalf("expected the unreachable-origin refusal, got %v", err)
	}
	if !strings.Contains(err.Error(), "origin") {
		t.Fatalf("refusal %q does not name origin", err)
	}
	// The pre-commit path stays on local tags, so it works offline.
	if err := CheckSums(repo); err != nil {
		t.Fatalf("check-sums must use local tags only: %v", err)
	}
}

// TestRefreshSumsRemoteOnlyPublishedTagRefuses exercises the injectable tag
// seam for a version that exists on origin but not as a local tag. Its content
// cannot be compared, so the explicit publication step refuses rather than
// guessing. The stub never touches the network.
func TestRefreshSumsRemoteOnlyPublishedTagRefuses(t *testing.T) {
	repo := newPublicationFixture(t, "v0.1.0")
	stageCoreChange(t, repo)

	original := listTags
	t.Cleanup(func() { listTags = original })
	listTags = func(string, bool) (map[string]struct{}, error) {
		return map[string]struct{}{"core/v0.1.0": {}}, nil
	}
	err := RefreshSums(repo)
	if !errors.Is(err, ErrCheckout) {
		t.Fatalf("expected the remote-only published-tag refusal, got %v", err)
	}
	for _, want := range []string{"wefthq.dev/weft/core", "v0.1.0", "v0.1.1"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not name %q", err, want)
		}
	}
}

// TestRefreshSumsSuggestsNextUntaggedBump verifies the suggested bump skips a
// patch version that is already tagged.
func TestRefreshSumsSuggestsNextUntaggedBump(t *testing.T) {
	repo := newPublicationFixture(t, "v0.1.0")
	addOrigin(t, repo, newBareOrigin(t))
	for _, tag := range []string{"core/v0.1.0", "core/v0.1.1", "sdlc-contract/v0.1.0"} {
		tagFixture(t, repo, tag)
	}
	stageCoreChange(t, repo)

	err := RefreshSums(repo)
	if !errors.Is(err, ErrCheckout) {
		t.Fatalf("expected the published-tag refusal, got %v", err)
	}
	if !strings.Contains(err.Error(), "v0.1.2") {
		t.Fatalf("refusal %q should suggest the next untagged version v0.1.2", err)
	}
}
