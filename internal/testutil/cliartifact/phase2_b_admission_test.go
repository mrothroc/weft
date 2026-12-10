//go:build unix

package cliartifact

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A named allowance, not a new default: only the R25 real-reap fixture opts in.
// macOS Gatekeeper may hold the first exec of a freshly built unsigned binary
// for seconds during its online check (6679-r8-shim-deadline.md).
type bExecAdmissionAllowance string

const bR25ReapedExecAdmission bExecAdmissionAllowance = "r25_reaped_refusal"

// A test-only launch capability. The coordinator ACK is evidence of an armed
// own-tree watchdog, not a substitute for the independent entry ceiling.
type bAdmission struct {
	Watchdog               string
	Guard, ExpectedGuard   []byte
	Binary, ExpectedBinary string
	Pool, Nonce            string
	Limit                  time.Duration
	ExecAdmission          bExecAdmissionAllowance
	Recursive              bool
	Package                string
}

func (a bAdmission) check(setup bool) error {
	if a.Watchdog == "" {
		return bRefusal("watchdog not armed")
	}
	if !a.Recursive || len(a.Guard) == 0 || !bytes.Equal(a.Guard, a.ExpectedGuard) || !bytes.Equal(a.Guard, bGuardBytes(a.Package, a.Pool, a.Nonce)) {
		return bRefusal("missing or changed independent guard")
	}
	maximum := 1500 * time.Millisecond
	if setup {
		maximum = 180 * time.Second
	}
	if a.ExecAdmission != "" {
		if setup || a.ExecAdmission != bR25ReapedExecAdmission || a.Limit != shimExecHangGuard {
			return bRefusal("exec-admission allowance outside R25 reaped-refusal")
		}
		maximum = shimExecHangGuard
	}
	if a.Limit <= 0 || a.Limit > maximum {
		return bRefusal("deadline outside admission bound")
	}
	root, err := os.OpenRoot(a.Pool)
	if err != nil {
		return bRefusal("missing ticket pool")
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return bRefusal("non-private ticket pool")
	}
	raw, err := root.ReadFile("nonce")
	if err != nil || string(raw) != a.Nonce {
		return bRefusal("ticket nonce mismatch")
	}
	for n := range 4 {
		if _, err := root.Stat(fmt.Sprintf("entry-%d", n)); !os.IsNotExist(err) {
			return bRefusal("ticket pool reused or unreadable")
		}
	}
	if a.Binary != "" || !setup {
		raw, err := bReadFixture(a.Binary)
		if err != nil || bytesDigest(raw) != a.ExpectedBinary {
			return bRefusal("unguarded or changed executable")
		}
	}
	return nil
}

func testBAdmission(t *testing.T) {
	pool := t.TempDir()
	if err := os.Chmod(pool, 0700); err != nil {
		t.Fatal(err)
	}
	deltaControlWrite(t, filepath.Join(pool, "nonce"), []byte("fresh"))
	binary := filepath.Join(pool, "fixture")
	deltaControlWrite(t, binary, []byte("fixture bytes"))
	good := bAdmission{Watchdog: "own-tree-ACK", Guard: entryTicketSource(pool, "fresh"), ExpectedGuard: entryTicketSource(pool, "fresh"), Binary: binary, ExpectedBinary: bytesDigest([]byte("fixture bytes")), Pool: pool, Nonce: "fresh", Limit: 1500 * time.Millisecond, Recursive: true, Package: "main"}
	if err := good.check(false); err != nil {
		t.Fatal(err)
	}
	t.Run("r25_exec_admission", func(t *testing.T) {
		admitted := good
		admitted.Limit = shimExecHangGuard
		admitted.ExecAdmission = bR25ReapedExecAdmission
		if err := admitted.check(false); err != nil {
			t.Fatalf("exec_admission_refused: R25 allowance: %v", err)
		}
	})
	t.Run("non_r25_exec_admission", func(t *testing.T) {
		ordinary := good
		ordinary.Limit = shimExecHangGuard
		if err := ordinary.check(false); err == nil {
			t.Fatal("exec_admission_scope_refused: non-R25 launch acquired exec allowance")
		}
	})
	t.Run("unknown_exec_admission", func(t *testing.T) {
		other := good
		other.Limit = shimExecHangGuard
		other.ExecAdmission = "another_probe"
		if err := other.check(false); err == nil {
			t.Fatal("exec_admission_scope_refused: unknown launch acquired exec allowance")
		}
	})
	t.Run("r25_exec_admission_exact", func(t *testing.T) {
		for _, limit := range []time.Duration{2 * time.Second, 29 * time.Second, 31 * time.Second} {
			other := good
			other.Limit = limit
			other.ExecAdmission = bR25ReapedExecAdmission
			if err := other.check(false); err == nil {
				t.Fatalf("exec_admission_scope_refused: R25 allowance drift: %s", limit)
			}
		}
	})
	t.Run("exec_admission_source", testBR25ExecAdmissionSource)
	for _, name := range []string{"watchdog", "guard", "binary", "nonce", "deadline", "population", "guard_and_claim"} {
		t.Run(name, func(t *testing.T) {
			bad := good
			switch name {
			case "watchdog":
				bad.Watchdog = ""
			case "guard":
				bad.Guard = []byte("mutated guard")
			case "binary":
				bad.ExpectedBinary = strings.Repeat("0", 64)
			case "nonce":
				bad.Nonce = "other"
				bad.Guard = bGuardBytes(bad.Package, bad.Pool, bad.Nonce)
				bad.ExpectedGuard = bad.Guard
			case "deadline":
				bad.Limit = 2 * time.Second
			case "population":
				bad.Recursive = false
			case "guard_and_claim":
				bad.Guard = []byte("changed")
				bad.ExpectedGuard = bad.Guard
			}
			if err := bad.check(false); err == nil {
				t.Fatal("admitted invalid launch: " + name)
			} else {
				t.Logf("WATCHED pre-Start refusal: %v", err)
			}
		})
	}
	t.Run("nonprivate", func(t *testing.T) {
		if err := os.Chmod(pool, 0755); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Chmod(pool, 0700); err != nil {
				t.Error(err)
			}
		}()
		if err := good.check(false); err == nil {
			t.Fatal("admitted non-private pool")
		}
	})
	// Every fixture gets a fresh pool: used tickets are never deleted/reset.
	deltaControlWrite(t, filepath.Join(pool, "entry-0"), nil)
	if err := good.check(false); err == nil {
		t.Fatal("admitted reused entry pool")
	}
}

func testPhase2BOwner(t *testing.T) {
	t.Run("admission", testBAdmission)
	t.Run("overlay_admission", testBOverlayAdmission)
	t.Run("guardian_contract", testBGuardianContract)
	t.Run("refusal_contract", testBRefusalContracts)
	t.Run("telemetry_ambient", func(t *testing.T) { testBAmbientTelemetry(t) })
	if os.Getenv("GO_WEFT_P2_OWNER_PROCESS") != "1" {
		return
	}
	if len(bOwnerProcessCases) == 0 {
		t.Fatal("process controls require Unix")
	}
	for _, tc := range bOwnerProcessCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(t)
		})
	}
}

var bOwnerProcessCases []deltaProcessCase

func bRefusal(reason string) error { return fmt.Errorf("phase2_B_admission: %s", reason) }

func bGuardBytes(pkg, pool, nonce string) []byte {
	if pkg != "main" && pkg != "processtest" && pkg != "cliartifact" {
		return nil
	}
	raw := entryTicketSource(pool, nonce)
	return []byte(strings.Replace(string(raw), "package main", "package "+pkg, 1))
}

func bReadFixture(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(filepath.Base(path))
}
