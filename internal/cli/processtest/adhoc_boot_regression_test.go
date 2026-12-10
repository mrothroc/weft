package processtest

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestOrdinaryProjectCommandsDoNotRequireAdhocAuthority(t *testing.T) {
	testOrdinaryProjectCommands(t, []string{"home_is_project_lazy_store", "home_is_project_existing_store", "two_projects_separate_home"})
}

func TestAdhocReferenceGenericBootDoesNotProbeEnrolledIssuer(t *testing.T) {
	testOrdinaryProjectCommands(t, []string{"enrolled", "quarantined"})
}

func testOrdinaryProjectCommands(t *testing.T, names []string) {
	t.Helper()
	isolateExecutionCredentialBuild(t)
	checkout, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	host := buildExecutionCredentialBinary(t, checkout, "./cmd/weft")
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			roots := []string{home}
			enrolled := name == "enrolled" || name == "quarantined"
			if enrolled || name == "two_projects_separate_home" {
				roots = []string{t.TempDir(), t.TempDir()}
			} else {
				assertMarkerFreeAncestry(t, home)
			}
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			t.Setenv("WEFT_API_URL", "")
			t.Setenv("WEFT_NO_KEYCHAIN", "1")
			setExecutionCredentialRuntime(t)
			for _, root := range roots {
				if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("WEFT_DB", filepath.Join(root, ".weft", "sdlc.db"))
				if name == "home_is_project_existing_store" {
					db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "sdlc.db"))
					if err != nil {
						t.Fatal(err)
					}
					if err := errors.Join(db.PingContext(t.Context()), db.Close()); err != nil {
						t.Fatal(err)
					}
				}

				if enrolled {
					if err := os.WriteFile(filepath.Join(root, ".weft", "project-root"), nil, 0600); err != nil {
						t.Fatal(err)
					}
					t.Setenv(runtimepath.AuthorityEnv, "")
					journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
					if err := journal.Initialize(t.Context()); err != nil {
						t.Fatal(err)
					}
					layout, err := runtimepath.Resolve(os.Getenv(runtimepath.Env), home)
					if err != nil {
						t.Fatal(err)
					}
					cfg, err := journal.AdhocConfig(t.Context(), layout, runtimepath.Capture())
					if err != nil {
						t.Fatal(err)
					}
					authority, err := adhoclease.Open(t.Context(), cfg)
					if err != nil {
						t.Fatal(err)
					}
					if err = authority.Close(); err != nil {
						t.Fatal(err)
					}
					if name == "quarantined" {
						if err = os.Remove(filepath.Join(cfg.IssuerDirectory, "witness.json")); err != nil {
							t.Fatal(err)
						}
					}
					// A generic boot must not even resolve the configured authority location,
					// regardless of whether the existing journal has healthy issuer history.
					t.Setenv(runtimepath.AuthorityEnv, "invalid-relative-authority-sentinel")
				}
				if root == home {
					db := filepath.Join(root, ".weft", "sdlc.db")
					before := storeSnapshots(t, db)
					_, stderr, err := runExecutionHost(t, host, root, "projects", "create", "--name", "ordinary project")
					if err == nil || !strings.Contains(stderr, "NO_PROJECT_STORE") ||
						!strings.Contains(stderr, "If HOME intentionally serves as your project, run `weft init` there once. Existing configuration and data are preserved.") {
						t.Fatalf("expected HOME project refusal and upgrade guidance: %v\n%s", err, stderr)
					}
					if changed := changedStoreFiles(before, storeSnapshots(t, db)); len(changed) != 0 {
						t.Fatalf("HOME store changed: %v", changed)
					}
					continue
				}
				commands := [][]string{{"projects", "create", "--name", "ordinary project"}, {"projects", "list", "--json"}}
				for _, args := range commands {
					out, stderr, err := runExecutionHost(t, host, root, args...)
					t.Logf("%v: error=%v stdout=%s stderr=%s", args, err, out, stderr)
					if err != nil {
						t.Fatalf("ordinary project command required ad hoc authority: %v: %v\n%s", args, err, stderr)
					}
				}
			}
			for _, root := range roots {
				if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !enrolled && !os.IsNotExist(err) {
					t.Errorf("ordinary project commands initialized an ad hoc journal: %v", err)
				}
			}
			if _, err := os.Stat(filepath.Join(home, ".weft", "adhoc-authorities")); !enrolled && !os.IsNotExist(err) {
				t.Errorf("ordinary project commands initialized ad hoc issuer state: %v", err)
			}
		})
	}
}
