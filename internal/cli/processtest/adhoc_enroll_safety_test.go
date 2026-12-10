//go:build darwin || linux

package processtest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollRotateUncertainResult(t *testing.T) {
	f := enrollmentFixture{newIssuerProcessFixture(t, "normal", false).root}
	first := f.enroll(t)
	cmd := enrollmentChild(t, "enroll-cli", "adhoc", "enroll", "--root", f.root, "--rotate", "--json")
	cmd.Env = append(cmd.Env, "GO_WEFT_ENROLL_BROKEN_OUTPUT=1")
	diagnostic, writeErr := cmd.CombinedOutput()
	if writeErr == nil {
		t.Fatal("broken acknowledgement reported success")
	}
	enrollmentKind(t, nil, diagnostic, writeErr, "adhoc_enrollment_unavailable")
	next := f.enroll(t)
	if next.IssuerID != first.IssuerID || next.IssuerEpoch == first.IssuerEpoch {
		t.Fatal("output failure reset committed rotation")
	}
	assertEnrollmentExport(t, f, next)
	third := f.enroll(t, "--rotate")
	if third.IssuerEpoch == next.IssuerEpoch {
		t.Fatal("later explicit rotation was deduplicated")
	}
}

func TestAdhocEnrollReadOnlyDisposition(t *testing.T) {
	cliartifact.ParallelProcess(t)
	f := newEnrollmentFixtureExplicit(t)
	f.seed(t)
	binary := buildEnrollmentOverlay(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	trace := filepath.Join(t.TempDir(), "dsns")
	fault := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.ReadOnly, Path: trace}
	f.enrollFault(t, fault)
	recorded, e := os.ReadFile(trace)
	if e != nil || len(bytes.Split(bytes.TrimSpace(recorded), []byte("\n"))) < 3 {
		t.Fatal("read-only DSN recorder did not observe classification and snapshot")
	}
	t.Run("open_sites", func(t *testing.T) {
		control := fault
		control.Path = filepath.Join(t.TempDir(), "sites")
		path := filepath.Join(f.root, ".weft", "daemon.db")
		if out, err := f.faultChild(t, control, "enrollment-proof-control", "read_sites", path).CombinedOutput(); err != nil {
			t.Fatalf("real read-only entries: %v %s", err, out)
		}
		raw, err := os.ReadFile(control.Path)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, line := range bytes.Split(raw, []byte("\n")) {
			site, _, _ := bytes.Cut(line, []byte(" "))
			seen[string(site)] = true
		}
		for _, site := range []string{"recorded_authority_root", "adhoc_config_mode", "enrollment_reader", "open_existing_issuer"} {
			if !seen[site] {
				t.Errorf("missing read-only site %s", site)
			}
		}
	})
	for _, entry := range []enrollmenttest.SQLControl{enrollmenttest.ExecDB, enrollmenttest.ExecConn, enrollmenttest.ExecTx} {
		control := fault
		control.SQL = entry
		cmd := f.faultChild(t, control, "enroll-cli", "adhoc", "enroll", "--root", f.root, "--json")
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("healthy enrollment attempted SQL execution")) {
			t.Fatalf("SQL execution fault did not fire via %s: %v %s", entry, err, out)
		}
		t.Logf("SQL execution fault hit via %s", entry)
		t.Run("admission_exec_"+string(entry), func(t *testing.T) {
			path := "file:" + filepath.Join(f.root, ".weft", "daemon.db") + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"
			enrollmentProofPanic(t, f, control, "dsn", path, "healthy enrollment attempted SQL execution")
		})
		t.Run("authority_exec_"+string(entry), func(t *testing.T) {
			path := "file:" + filepath.Join(f.root, ".weft", "daemon.db") + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"
			enrollmentProofPanic(t, f, control, "authority_sql", path, "healthy enrollment attempted SQL execution")
		})
	}
	// The writer guard has a real-entry positive control on another fresh root.
	fresh := explicitEnrollmentFixture{root: t.TempDir(), inputs: f.inputs}
	out, diag, e := fresh.invokeFault(t, fault)
	if e == nil || !bytes.Contains(append(out, diag...), []byte("healthy enrollment constructed writable authority plumbing")) {
		t.Fatalf("writer-entry positive control did not fire: %v %s", e, diag)
	}
	for _, action := range []string{"authority_writer", "admission_writer"} {
		t.Run(action, func(t *testing.T) {
			enrollmentProofPanic(t, f, fault, action, "",
				"healthy enrollment constructed writable authority plumbing")
		})
	}
	for _, tc := range []struct{ name, dsn string }{
		{"mode", "mode=rw&_pragma=query_only(1)&_pragma=busy_timeout(0)"},
		{"query_only", "mode=ro&_pragma=query_only(0)&_pragma=busy_timeout(0)"},
		{"busy_timeout", "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1)"},
	} {
		t.Run("dsn_"+tc.name, func(t *testing.T) {
			enrollmentProofPanic(t, f, fault, "dsn", "file:"+filepath.Join(t.TempDir(), "proof.db")+"?"+tc.dsn,
				"writable enrollment classification DSN")
		})
	}
}

func TestAdhocEnrollIsolationNegativeControl(t *testing.T) {
	// The observer HOME is synthetic even for the deliberately attributable write.
	home := t.TempDir()
	observerLayout, e := runtimepath.Resolve("", home)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.MkdirAll(observerLayout.Root, 0700); e != nil {
		t.Fatal(e)
	}
	home, e = filepath.EvalSymlinks(home)
	if e != nil {
		t.Fatal(e)
	}
	checker, e := cliartifact.AbsRepositoryPath("tools/check-runtime-isolation/check.py")
	if e != nil {
		t.Fatal(e)
	}
	for _, write := range []bool{false, true} {
		script := "pass"
		if write {
			script = "import os,pathlib; p=pathlib.Path(os.environ['HOME'])/'.weft';p.mkdir(exist_ok=True);(p/'enroll-marker').write_text('fixture')"
		}
		cmd := cliartifact.InOriginalCLIDir(exec.Command("python3", "-B", checker, "python3", "-c", script))
		cmd.Env = append(os.Environ(), "HOME="+home, "WEFT_RUNTIME_DIR=", "PYTHONDONTWRITEBYTECODE=1")
		out, e := cmd.CombinedOutput()
		if !write {
			if e != nil {
				t.Fatalf("unchanged synthetic observer: %v %s", e, out)
			}
		} else {
			exit, ok := e.(*exec.ExitError)
			if !ok || exit.ExitCode() != 1 || !bytes.Contains(out, []byte("weft_home_isolation_created")) || !bytes.Contains(out, []byte("enroll-marker")) {
				t.Fatalf("synthetic write not detected: %v %s", e, out)
			}
		}
	}
}
