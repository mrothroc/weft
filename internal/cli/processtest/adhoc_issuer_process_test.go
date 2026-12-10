package processtest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const issuerFixtureID = "fixture-provider"

type issuerProcessFixture struct {
	root, trace, host string
	cfg               adhoclease.Config
	grant             adhoclease.Grant
	privateReferences [][]byte
}

func newIssuerProcessFixture(t *testing.T, mode string, enroll bool) issuerProcessFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cold-cache"))
	t.Setenv("WEFT_DB", "")
	t.Setenv("WEFT_LOG_LEVEL", "DEBUG")
	authorityRoot := t.TempDir()
	if err := os.Chmod(authorityRoot, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepath.AuthorityEnv, authorityRoot)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "provider")
	self, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".weft", "plugins", issuerFixtureID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	script := "#!/bin/sh\nexport GO_WEFT_TEST_ISOLATED=1\nexport ISSUER_FIXTURE_TRACE=" + quote(trace) + "\nexport ISSUER_FIXTURE_MODE=" + quote(mode) + "\nexec " + quote(self) + " -test.run=^TestIssuerContextProviderProcess$ -- issuer-provider\n"
	if err = writeIssuerFixtureFile(filepath.Join(dir, "provider"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "name: " + issuerFixtureID + "\nversion: 1.0.0\ntransport: stdio\nbinary: provider\ndependencies:\n  - name: unrelated\n    version: 1.0.0\ncomponents:\n  daemon:\n    enabled: true\n    config:\n      adhoc_issuer_inspection: verification-only-v1\n"
	if err = writeIssuerFixtureFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	// Disabled storage plus a deliberately unusable unrelated owner prove the
	// operation is independent of full App/storage and unrelated transport load.
	unrelated := filepath.Join(root, ".weft", "plugins", "unrelated")
	if err = os.Mkdir(unrelated, 0700); err != nil {
		t.Fatal(err)
	}
	if err = writeIssuerFixtureFile(filepath.Join(unrelated, "plugin.yaml"), []byte("name: unrelated\nversion: 1.0.0\ntransport: stdio\nbinary: absent\ncomponents:\n  storage:\n    enabled: true\n  meta:\n    enabled: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = writeIssuerFixtureFile(filepath.Join(root, ".weft", "config.yaml"), []byte("plugins_disabled: [weft-local]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f := issuerProcessFixture{root: root, trace: trace, host: filepath.Join(cliartifact.RepositoryPath("."), "weft")}
	if binary := os.Getenv("GO_WEFT_ISSUER_TEST_BINARY"); binary != "" {
		f.host = binary
	}
	if !enroll {
		return f
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	journal := admissionstore.New(path)
	if err = journal.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	f.cfg, err = journal.AdhocConfig(t.Context(), layout, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	authority, err := adhoclease.Open(t.Context(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = authority.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "issuer-export-fixture", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "export-fixture-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := authority.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: root, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	f.grant = grant
	f.privateReferences = [][]byte{[]byte(grant.Run.Lease.Token), []byte(grant.OwnerID)}
	if err = authority.Close(); err != nil {
		t.Fatal(err)
	}
	return f
}

func writeIssuerFixtureFile(path string, data []byte, mode os.FileMode) (err error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

func readIssuerFixtureFile(p string) ([]byte, error) { return enrollmenttest.ReadFixtureFile(p) }
