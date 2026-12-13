//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollActionableRecovery(t *testing.T) {
	path := "internal/daemon/adhoclease/continuity.go"
	raw, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	needle := "func (w *Continuity) boundary(stage string) error {"
	if bytes.Count(raw, []byte(needle)) != 1 {
		t.Fatal("missing durability boundary")
	}
	raw = bytes.Replace(raw, []byte(needle), []byte(needle+`
 if stage==os.Getenv("GO_WEFT_ACTIONABLE_FAULT") {
  actionableFaultCount++
  if os.Getenv("GO_WEFT_ACTIONABLE_SECOND")!="1"||actionableFaultCount==2{os.Exit(77)}
 }
 `), 1)
	raw = append(raw, []byte("\nvar actionableFaultCount int\n")...)
	binary := buildEnrollmentOverlay(t, map[string][]byte{path: raw})
	for _, tc := range []struct {
		name, state, stage string
		rotate, second     bool
	}{
		{"enrolling-before-commit", "ENROLLING", "enrolling", false, false},
		{"enrolling-after-commit", "ENROLLING", "database_commit", false, false},
		{"prepared-previous", "PREPARED", "prepared", true, false},
		{"prepared-target", "PREPARED", "database_commit", true, true},
		{"inconsistent", "inconsistent witness", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sqliteguardtest.SetStoreBudgetFromDeadline(t)
			f := newEnrollmentFixture(t)
			root, engine, _, _, deps := cliWorkflowFixture(t)
			f.root = root
			t.Setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			if tc.rotate {
				f.seed(t)
			}
			if tc.stage == "" {
				store := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
				if err := store.Initialize(t.Context()); err != nil {
					t.Fatal(err)
				}
				cfg := enrollmentConfig(t, root)
				directory, err := os.OpenRoot(filepath.Dir(cfg.IssuerDirectory))
				if err != nil {
					t.Fatal(err)
				}
				mkdirErr := directory.Mkdir(filepath.Base(cfg.IssuerDirectory), 0700)
				closeErr := directory.Close()
				if mkdirErr != nil || closeErr != nil {
					t.Fatalf("partial directory fixture: %v %v", mkdirErr, closeErr)
				}
			} else {
				t.Setenv("GO_WEFT_ACTIONABLE_FAULT", tc.stage)
				if tc.second {
					t.Setenv("GO_WEFT_ACTIONABLE_SECOND", "1")
				}
				var args []string
				if tc.rotate {
					args = []string{"--rotate"}
				}
				out, diag, err := f.invoke(t, args...)
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != 77 || len(out) != 0 {
					t.Fatalf("fault not reached: %v %s", err, diag)
				}
				t.Setenv("GO_WEFT_ACTIONABLE_FAULT", "")
			}
			cfg := enrollmentConfig(t, root)
			before := enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
			for _, args := range [][]string{nil, {"--rotate"}} {
				out, diag, err := f.invoke(t, args...)
				enrollmentKind(t, out, diag, err, "adhoc_enrollment_recovery_required")
				var envelope struct {
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal(diag, &envelope); err != nil {
					t.Fatal(err)
				}
				for _, part := range []string{tc.state, "weft tasks dispatch --placement adhoc --root", root, "--executor <engine> --prompt"} {
					if !strings.Contains(envelope.Error.Message, part) {
						t.Errorf("refusal missing %q: %s", part, envelope.Error.Message)
					}
				}
				if strings.Contains(envelope.Error.Message, "--plugin") {
					t.Error("recovery command invented a plugin flag")
				}
				if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
					t.Fatal("refusal changed partial state")
				}
			}
			if tc.stage == "" {
				return
			}
			installCLIFixtureTool(t, deps)
			var output bytes.Buffer
			tasksDispatchCmd.SetOut(&output)
			tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--root", root, "--executor", "fixture", "--prompt", "Recover ad hoc issuer enrollment"})
			if err := tasksDispatchCmd.Execute(); err != nil {
				t.Fatalf("documented taskless recovery: %v\n%s", err, output.String())
			}
			if engine.calls == 0 || !strings.Contains(output.String(), "outcome=completed") {
				t.Fatal("recovery did not execute the fixture engine")
			}
			layout, err := runtimepath.Current()
			if err != nil {
				t.Fatal(err)
			}
			cfg, err = admissionstore.New(cfg.Path).ExistingAdhocConfig(t.Context(), layout, runtimepath.Capture())
			if err != nil {
				t.Fatal(err)
			}
			reader, err := adhoclease.OpenExistingIssuer(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			recovered, err := reader.ReferenceBootstrapForKey(t.Context(), "fixture-provider", "")
			closeErr := reader.Close()
			if err != nil || closeErr != nil {
				t.Fatalf("recovered export snapshot: %v %v", err, closeErr)
			}
			if len(recovered.Keys) != 1 {
				t.Fatal("recovery has no sole current epoch")
			}
			before = enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)
			got := f.enroll(t)
			for _, key := range recovered.Keys {
				if got.IssuerID != key.IssuerID || got.IssuerEpoch != key.IssuerEpoch {
					t.Fatal("enroll changed the recovered issuer or epoch")
				}
			}
			if !reflect.DeepEqual(before, enrollmentFiles(t, cfg.Path, cfg.IssuerDirectory)) {
				t.Fatal("verified enrollment wrote recovered state")
			}
		})
	}
}

type unsafeEnrollmentState struct{}

func (unsafeEnrollmentState) Error() string           { return "private-fixture-state" }
func (unsafeEnrollmentState) ErrorKind() string       { return "adhoc_enrollment_recovery_required" }
func (unsafeEnrollmentState) EnrollmentState() string { return "private-fixture-state" }

func TestAdhocEnrollRecoveryMessagePrivacy(t *testing.T) {
	message := safeEnrollmentError(unsafeEnrollmentState{}).Message
	if strings.Contains(message, "private-fixture-state") {
		t.Fatal("unvalidated state escaped sanitization")
	}
	if !strings.Contains(message, "inconsistent witness") || !strings.Contains(message, "weft tasks dispatch --placement adhoc") {
		t.Fatal("safe fallback lost actionable recovery")
	}
}

func TestAdhocEnrollRecoveryCommandQuoting(t *testing.T) {
	message := safeEnrollmentErrorAtRoot(unsafeEnrollmentState{}, "/source/a'b $value").Message
	if !strings.Contains(message, `--root '/source/a'\''b $value' --executor`) {
		t.Fatal("source root is not safely quoted in the recovery command")
	}
}
