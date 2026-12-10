package cliartifact

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLedgerPathRule(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	// A directory named .weft outside HOME (as the real ~/.weft is, seen from inside
	// run-isolated), and a symlink whose target lies inside it.
	elsewhere := filepath.Join(t.TempDir(), "account", ".weft")
	if err := os.MkdirAll(elsewhere, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	// The repository given through a symlink, reached by its real path (as a /tmp
	// checkout is on macOS, where /tmp resolves to /private/tmp).
	realRepo := t.TempDir()
	repoLink := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(realRepo, repoLink); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		ok   bool
	}{
		{filepath.Join(t.TempDir(), "evidence", "ledger.jsonl"), true},
		{filepath.Join(home, "job", "ledger.jsonl"), true}, // $JOB_OUT may sit under HOME
		{"relative/ledger.jsonl", false},
		{filepath.Join(repo, "ledger.jsonl"), false},
		{filepath.Join(home, ".weft", "ledger.jsonl"), false},
		{filepath.Join(home, "x", "..", ".weft", "l"), false},
		{filepath.Join(elsewhere, "ledger.jsonl"), false},
		{filepath.Join(elsewhere, "deeper", "ledger.jsonl"), false},
		{filepath.Join(link, "ledger.jsonl"), false},
		{filepath.Join(home, ".WEFT", "ledger.jsonl"), false}, // case-insensitive volumes name ~/.weft this way too
	} {
		_, err := checkLedgerPath(c.path, repo)
		if (err == nil) != c.ok {
			t.Fatalf("%q: err=%v, want ok=%v", c.path, err, c.ok)
		}
	}
	for _, pair := range [][2]string{{repoLink, realRepo}, {realRepo, repoLink}} {
		if _, err := checkLedgerPath(filepath.Join(pair[1], "ledger.jsonl"), pair[0]); err == nil {
			t.Fatalf("repository %q reached as %q was accepted", pair[0], pair[1])
		}
	}
}

func ledgerDir(t *testing.T, ledger string) (string, string) {
	t.Helper()
	directory := t.TempDir()
	if ledger != "" {
		root, err := os.OpenRoot(directory)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		if err := writeLedgerSidecar(root, ledger); err != nil {
			t.Fatal(err)
		}
	}
	return directory, filepath.Join(directory, "context.json")
}

func readLedger(t *testing.T, path string) []acquisitionRecord {
	t.Helper()
	file, err := os.Open(path) // #nosec G304 -- a ledger inside this test's t.TempDir.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var records []acquisitionRecord
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var r acquisitionRecord
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			t.Fatalf("incomplete ledger line %q: %v", scanner.Text(), err)
		}
		records = append(records, r)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func TestAcquisitionRecordedFromEntry(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "ledger.jsonl")
	_, manifest := ledgerDir(t, ledger)
	t.Setenv(contextEnv, manifest)
	if got, err := recordAcquisition(entryCLIExecutable, Default, func() (string, error) { return "/driver", nil }); err != nil || got != "/driver" {
		t.Fatalf("%q %v", got, err)
	}
	failure := errors.New("handoff missing")
	if _, err := recordAcquisition(entryCompile, EnrollmentWAL, func() (string, error) { return "", failure }); !errors.Is(err, failure) {
		t.Fatalf("lost the acquisition error: %v", err)
	}
	records := readLedger(t, ledger)
	if len(records) != 2 {
		t.Fatalf("records %+v", records)
	}
	first, second := records[0], records[1]
	if first.Entry != string(entryCLIExecutable) || first.Kind != string(Default) || first.Outcome != "ok" || first.PID != os.Getpid() || first.Binary == "" || first.StartUnixNano <= 0 || first.DurationNano < 0 {
		t.Fatalf("first record %+v", first)
	}
	if second.Entry != string(entryCompile) || second.Kind != string(EnrollmentWAL) || second.Outcome != "error" {
		t.Fatalf("second record %+v", second)
	}
}

func TestNoLedgerRequestedChangesNothing(t *testing.T) {
	directory, manifest := ledgerDir(t, "")
	t.Setenv(contextEnv, manifest)
	if got, err := recordAcquisition(entryCLIExecutable, Default, func() (string, error) { return "/driver", nil }); err != nil || got != "/driver" {
		t.Fatalf("%q %v", got, err)
	}
	t.Setenv(contextEnv, "")
	if got, err := recordAcquisition(entryCLIExecutable, Default, func() (string, error) { return "/driver", nil }); err != nil || got != "/driver" {
		t.Fatalf("without a handoff: %q %v", got, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		t.Fatalf("wrote %v %v", entries, err)
	}
}

func TestRequestedLedgerFailsClosed(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for name, ledger := range map[string]string{
		"missing directory": filepath.Join(dir, "absent", "ledger.jsonl"),
		"a directory":       dir,
		"a symlink":         link,
	} {
		_, manifest := ledgerDir(t, ledger)
		t.Setenv(contextEnv, manifest)
		if _, err := recordAcquisition(entryCLIExecutable, Default, func() (string, error) { return "/driver", nil }); err == nil {
			t.Fatalf("%s: acquisition succeeded without its record", name)
		}
	}
	t.Run("unreadable sidecar", func(t *testing.T) {
		directory := t.TempDir()
		if err := os.WriteFile(filepath.Join(directory, ledgerSidecar), []byte("{"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(contextEnv, filepath.Join(directory, "context.json"))
		called := false
		if _, err := recordAcquisition(entryCLIExecutable, Default, func() (string, error) { called = true; return "/driver", nil }); err == nil || called {
			t.Fatalf("acquired past a malformed ledger request: called=%v err=%v", called, err)
		}
	})
}

func TestLedgerWriterFixture(t *testing.T) {
	if os.Getenv("LEDGER_WRITER_FIXTURE") != "1" {
		return
	}
	// Set after TestMain has validated the real handoff.
	if err := os.Setenv(contextEnv, os.Getenv("LEDGER_FIXTURE_MANIFEST")); err != nil {
		os.Exit(2)
	}
	for range 50 {
		if _, err := recordAcquisition(entryCLIExecutable, Default, func() (string, error) { return "/driver", nil }); err != nil {
			os.Exit(2)
		}
	}
}

func TestConcurrentWritersLeaveCompleteLines(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), "ledger.jsonl")
	_, manifest := ledgerDir(t, ledger)
	var writers []*exec.Cmd
	for range 4 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLedgerWriterFixture$") // #nosec G702 -- this test binary with a fixed fixture selector.
		cmd.Env = append(os.Environ(), "LEDGER_WRITER_FIXTURE=1", "LEDGER_FIXTURE_MANIFEST="+manifest)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		writers = append(writers, cmd)
	}
	pids := map[int]int{}
	for _, cmd := range writers {
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range readLedger(t, ledger) {
		pids[r.PID]++
	}
	if len(pids) != 4 {
		t.Fatalf("writers %v", pids)
	}
	for pid, n := range pids {
		if n != 50 {
			t.Fatalf("pid %d wrote %d records", pid, n)
		}
	}
}

func TestOwnerLedgerRequest(t *testing.T) {
	repo := t.TempDir()
	ledger := filepath.Join(t.TempDir(), "ledger.jsonl")
	t.Run("outer owner takes the variable", func(t *testing.T) {
		got, err := ownerLedger(false, "", []string{ledgerEnv + "=" + ledger}, repo)
		if err != nil || got != ledger {
			t.Fatalf("%q %v", got, err)
		}
	})
	t.Run("outer owner refuses an invalid request", func(t *testing.T) {
		if _, err := ownerLedger(false, "", []string{ledgerEnv + "=relative"}, repo); err == nil {
			t.Fatal("accepted a relative ledger")
		}
	})
	t.Run("nested outer owner inherits its handoff's request", func(t *testing.T) {
		_, manifest := ledgerDir(t, ledger)
		got, err := ownerLedger(false, "", []string{contextEnv + "=" + manifest}, repo)
		if err != nil || got != ledger {
			t.Fatalf("%q %v", got, err)
		}
	})
	t.Run("shim reads the record beside it, never its environment", func(t *testing.T) {
		shimDir, _ := ledgerDir(t, ledger)
		other := filepath.Join(t.TempDir(), "other.jsonl")
		got, err := ownerLedger(true, filepath.Join(shimDir, "go"), []string{ledgerEnv + "=" + other}, repo)
		if err != nil || got != ledger {
			t.Fatalf("%q %v", got, err)
		}
		bare, _ := ledgerDir(t, "")
		got, err = ownerLedger(true, filepath.Join(bare, "go"), []string{ledgerEnv + "=" + other}, repo)
		if err != nil || got != "" {
			t.Fatalf("shim without a record: %q %v", got, err)
		}
	})
}
