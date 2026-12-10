//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stubHost(t *testing.T, dir, body string) string {
	t.Helper()
	var err error
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(dir, "weft")
	if err := os.WriteFile(host, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return host
}
func TestInstalledHostSelectionAndRepositoryRefusal(t *testing.T) {
	repo := t.TempDir()
	install := t.TempDir()
	installed := stubHost(t, install, "exit 97\n")
	candidate := stubHost(t, repo, "exit 98\n")
	t.Setenv("PATH", install)
	got, err := resolveHost(repo, "")
	if err != nil || got != installed {
		t.Fatalf("PATH host=%q err=%v", got, err)
	}
	alias := filepath.Join(install, "candidate-link")
	if err := os.Symlink(candidate, alias); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{candidate, alias} {
		if _, err := resolveHost(repo, host); err == nil || err.Error() != "installed weft host resolves inside tested repository" {
			t.Fatalf("candidate accepted: host=%q err=%v", host, err)
		}
	}
	t.Setenv("PATH", repo)
	if _, err := resolveHost(repo, ""); err == nil {
		t.Fatal("PATH candidate accepted")
	}
	if got, err := resolveHost(repo, installed); err != nil || got != installed {
		t.Fatalf("explicit installed override=%q err=%v", got, err)
	}
	if _, err := resolveHost(repo, "relative/weft"); err == nil {
		t.Fatal("relative override accepted")
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := resolveHost(repo, ""); err == nil || err.Error() != "installed weft host absent" {
		t.Fatalf("missing installed host did not refuse: %v", err)
	}
	// Selection is read-only: these stubs would fail if invoked.
}

func TestInstalledHostVersionAndFingerprint(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	pool := t.TempDir()
	host := stubHost(t, dir, `[ "$#" = 1 ] && [ "$1" = '--version' ] || exit 9
[ "$HOME" = '`+home+`' ] || exit 8
[ "$WEFT_RUNTIME_DIR" = '`+pool+`' ] || exit 7
[ "$WEFT_BUNDLED_PLUGIN_CACHE" = '`+filepath.Join(pool, "bundle-cache")+`' ] || exit 6
printf '%s\n' 'weft version installed-fixture'
`)
	var record baseline
	if err := recordInstalledHost(context.Background(), host, dir, home, pool, &record); err != nil {
		t.Fatal(err)
	}
	want, err := hashFile(host)
	if err != nil {
		t.Fatal(err)
	}
	if record.HostPath != host || record.HostSHA256 != want || record.HostVersion != "weft version installed-fixture" {
		t.Fatalf("installed provenance missing: %+v", record)
	}
}

func TestFixtureUsesInstalledHostAndPrivateWritablePaths(t *testing.T) {
	install := t.TempDir()
	home := t.TempDir()
	owned := t.TempDir()
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	owned, err = filepath.EvalSymlinks(owned)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, ".weft", "unsafe-cache"))
	pool := filepath.Join(owned, "runtime")
	cache := filepath.Join(pool, "bundle-cache")
	host := stubHost(t, install, `[ "$WEFT_RUNTIME_DIR" = '`+pool+`' ] || exit 8
[ "$WEFT_BUNDLED_PLUGIN_CACHE" = '`+cache+`' ] || exit 7
[ -z "${WEFT_TASK_TOKEN+x}" ] || exit 6
mkdir -p "$WEFT_RUNTIME_DIR" "$WEFT_BUNDLED_PLUGIN_CACHE"
printf lock > "$WEFT_BUNDLED_PLUGIN_CACHE/stub.lock"
if [ "$1" = '--version' ]; then printf '%s\n' 'weft version installed-fixture'; exit 0; fi
[ "$1" = '--db' ] && [ "$2" = '`+filepath.Join(owned, "project", ".weft", "sdlc.db")+`' ] || exit 5
[ "$4" = 'create' ] || exit 4
case "$3" in
 projects) printf '%s\n' '{"id":"project-fixture","_meta":{"serving_plugin":{"id":"weft-local","origin":"bundled"}}}' ;;
 tasks) printf '%s\n' '{"id":"task-fixture","project_id":"project-fixture","status":"todo","_meta":{"serving_plugin":{"id":"weft-local","origin":"bundled"}}}' ;;
 *) exit 3 ;;
esac
`)
	// A candidate build is forbidden even in this fixture. No real go/weft lookup.
	marker := filepath.Join(install, "unexpected-build")
	if err := os.WriteFile(filepath.Join(install, "go"), []byte("#!/bin/sh\nprintf called > '"+marker+"'\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", install+":/usr/bin:/bin")
	var record baseline
	s, err := prepareFixture(context.Background(), host, home, owned, &record)
	if err != nil {
		t.Fatal(err)
	}
	if s.Host != host || s.Task != "task-fixture" || s.ProjectID != "project-fixture" {
		t.Fatalf("fixture identity=%+v", s)
	}
	if _, err := os.Stat(filepath.Join(s.Project, "weft")); !os.IsNotExist(err) {
		t.Fatal("host copied or built into temp project")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("candidate build attempted")
	}
	if _, err := os.Stat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
		t.Fatal("fixture wrote home/.weft")
	}
	if _, err := os.Stat(filepath.Join(cache, "stub.lock")); err != nil {
		t.Fatal("private cache not used")
	}
	if !strings.HasPrefix(s.Runtime, owned+string(os.PathSeparator)) {
		t.Fatal("runtime escaped owned temp directory")
	}
}
