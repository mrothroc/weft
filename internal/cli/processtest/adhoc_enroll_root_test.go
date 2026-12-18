//go:build darwin || linux

package processtest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const enrollProvider = "enroll-fixture"

// The launcher receives only the host binary path. The authority setting must
// travel through the real plugin environment and survive the second exec.
func TestEnrollProviderChild(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-2] != "serve-enroll-fixture" {
		return
	}
	if err := serveToolFixture(enrollProvider, replyEnroll); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func replyEnroll(writer *transport.Writer, req transport.Request) error {
	var in struct {
		Arguments struct {
			Action, Root string
			Confirm      bool
		}
	}
	if err := json.Unmarshal(req.Params, &in); err != nil {
		return err
	}
	if in.Arguments.Action != "enroll" || !in.Arguments.Confirm || !filepath.IsAbs(in.Arguments.Root) {
		return errors.New("invalid enrollment request")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// #nosec G702 -- The test wrapper supplies the private cliartifact host.
	cmd := exec.CommandContext(ctx, os.Args[len(os.Args)-1], "-test.run=^TestAdhocEnrollProcess$", "--", "enroll-cli",
		"adhoc", "enroll", "--root", in.Arguments.Root, "--json")
	blocked := append(coreplugin.CredentialEnvKeys(), "WEFT_DB")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains(blocked, key)
	})
	var out, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		return err
	}
	result, err := json.Marshal(coreplugin.CLIControlEnvelope{CLI: &coreplugin.CLIControl{
		Stdout: out.String(), Stderr: diag.String(), ExitCode: cmd.ProcessState.ExitCode(),
	}})
	if err != nil {
		return err
	}
	return writer.WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: result})
}

func invokeEnrollmentPlugin(t *testing.T, f enrollmenttest.Fixture) ([]byte, []byte, error) {
	t.Helper()
	cmd := enrollmenttest.Child(t, f.Inputs, "enroll-cli", "adhoc_issuers", "enroll", "--root", f.Root, "--confirm")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	project := readJSONProject{root: t.TempDir(), home: f.Inputs.Home}
	cliFixtureGit(t, project.root, "init", "--quiet")
	dir := ".weft/plugins/" + enrollProvider + "/"
	project.write(t, dir+"plugin.yaml", `name: enroll-fixture
version: 1.0.0
transport: stdio
binary: ./provider
components:
  tools:
    enabled: true
bundle:
  tools:
    - name: adhoc_issuers
      schema_path: schema.json
`, 0600)
	project.write(t, dir+"schema.json", `{"type":"object","properties":{"action":{"type":"string","enum":["enroll"]},"root":{"type":"string"},"confirm":{"type":"boolean"}}}`, 0600)
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	// The enforced environment drops the TestMain marker. Restore just that
	// marker so the helper does not allocate a second HOME and clear overrides.
	script := "#!/bin/sh\nexport " + runtimeenv.MarkerEnv + "=1\n" +
		"exec " + quote(self) + " -test.run='^TestEnrollProviderChild$' -- serve-enroll-fixture " + quote(cmd.Path) + "\n"
	project.write(t, dir+"provider", script, 0700)
	cmd.Dir = project.root
	var out, diag bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	err = cmd.Run()
	return out.Bytes(), diag.Bytes(), err
}

func TestPluginServedEnrollHonoursAuthorityRootOverride(t *testing.T) {
	cliartifact.ParallelProcess(t)
	for _, mode := range []string{"enforce", "observe", "unset", "relative"} {
		t.Run(mode, func(t *testing.T) {
			f := enrollmenttest.NewFixture(t)
			f.Setenv("WEFT_PLUGIN_ENV_MODE", "enforce")
			homeRoot := filepath.Join(f.Inputs.Home, ".weft", "adhoc-authorities")
			want := filepath.Join(f.Inputs.AuthorityDir, "private keys=here")
			f.Setenv(runtimepath.AuthorityEnv, want)
			switch mode {
			case "observe":
				f.Setenv("WEFT_PLUGIN_ENV_MODE", mode)
			case "unset":
				f.Inputs = f.Inputs.WithEnv(runtimepath.AuthorityEnv, nil)
				want = homeRoot
			case "relative":
				f.Setenv(runtimepath.AuthorityEnv, "relative")
			}
			out, diag, err := invokeEnrollmentPlugin(t, f)
			if mode != "unset" {
				if _, e := os.Lstat(homeRoot); !errors.Is(e, os.ErrNotExist) {
					t.Errorf("plugin enrollment touched HOME authority subtree: %v", e)
				}
			}
			if mode == "relative" {
				if err == nil || len(out) != 0 || !bytes.Contains(diag, []byte("adhoc_enrollment_unavailable")) {
					t.Fatalf("expected invalid root refusal: %s %s %v", out, diag, err)
				}
				return
			}
			var got struct {
				enrollmenttest.Result
				Meta struct {
					Serving struct{ ID string } `json:"serving_plugin"`
				} `json:"_meta"`
			}
			if err != nil || json.Unmarshal(out, &got) != nil || got.Meta.Serving.ID != enrollProvider {
				t.Fatalf("expected plugin-served enrollment: %v %s %s", err, out, diag)
			}
			store := admissionstore.New(filepath.Join(f.Root, ".weft", "daemon.db"))
			recorded, ok, err := store.RecordedAuthorityRoot(t.Context())
			if err != nil || !ok || recorded != want {
				t.Fatalf("wrong recorded authority root (recorded=%t, err=%v)", ok, err)
			}
			entries, err := os.ReadDir(want)
			if err != nil || len(entries) != 1 || !entries[0].IsDir() {
				t.Fatalf("expected a single issuer under selected root: %v", err)
			}
			for _, name := range []string{"witness.json", got.IssuerEpoch + ".key"} {
				info, err := os.Lstat(filepath.Join(want, entries[0].Name(), name))
				if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
					t.Fatalf("missing or unsafe issuer file %s: %v", name, err)
				}
			}
			out, diag, err = f.Invoke(t)
			if replay := enrollmentResultFromOutput(t, f.Root, out, diag, err); replay != got.Result {
				t.Fatal("direct replay changed plugin enrollment")
			}
		})
	}
}

func TestEnrollRefusesAuthorityRootMismatch(t *testing.T) {
	cliartifact.ParallelProcess(t)
	t.Run("before_preparation", testEnrollmentBeforePreparation)
	f := enrollmenttest.NewFixture(t)
	f.Setenv("WEFT_PLUGIN_ENV_MODE", "enforce")
	out, diag, err := f.Invoke(t)
	first := enrollmentResultFromOutput(t, f.Root, out, diag, err)
	journal := filepath.Join(f.Root, ".weft", "daemon.db")
	original := f.Inputs.AuthorityDir
	before := enrollmentFiles(t, journal, original)
	const kind = "adhoc_enrollment_authority_root_mismatch"
	for _, mode := range []string{"different", "existing", "rotate", "unset", "plugin"} {
		t.Run(mode, func(t *testing.T) {
			other := f
			target := filepath.Join(t.TempDir(), "missing")
			if mode == "existing" {
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
			}
			other.Setenv(runtimepath.AuthorityEnv, target)
			if mode == "unset" {
				other.Inputs = other.Inputs.WithEnv(runtimepath.AuthorityEnv, nil)
				target = filepath.Join(f.Inputs.Home, ".weft", "adhoc-authorities")
			}
			var out, diag []byte
			var err error
			switch mode {
			case "plugin":
				out, diag, err = invokeEnrollmentPlugin(t, other)
			case "rotate":
				out, diag, err = other.Invoke(t, "--rotate")
			default:
				out, diag, err = other.Invoke(t)
			}
			if mode == "existing" {
				if entries, e := os.ReadDir(target); e != nil || len(entries) != 0 {
					t.Errorf("changed conflicting root: %v", e)
				}
			} else if _, e := os.Lstat(target); !errors.Is(e, os.ErrNotExist) {
				t.Errorf("created conflicting root: %v", e)
			}
			if !reflect.DeepEqual(before, enrollmentFiles(t, journal, original)) {
				t.Error("mismatch changed journal or original authority")
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 || !bytes.Contains(diag, []byte(kind)) {
				t.Fatalf("expected %s, got %v %s %s", kind, err, out, diag)
			}
			if mode != "plugin" {
				enrollmentKind(t, out, diag, err, kind)
				if !bytes.Contains(diag, []byte(runtimepath.AuthorityEnv)) || bytes.Contains(diag, []byte(original)) || bytes.Contains(diag, []byte(target)) {
					t.Fatal("missing remedy or private path leaked")
				}
			}
		})
	}
	out, diag, err = f.Invoke(t)
	if replay := enrollmentResultFromOutput(t, f.Root, out, diag, err); replay != first {
		t.Fatal("mismatch changed issuer")
	}
}

// With no existing witness to check, only the recorded parent can prevent
// creation. Even a later refusal at the writer would leave a receipt behind.
func testEnrollmentBeforePreparation(t *testing.T) {
	f := enrollmenttest.NewFixture(t)
	journal := filepath.Join(f.Root, ".weft", "daemon.db")
	if err := admissionstore.New(journal).Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", journal)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), "INSERT INTO _dispatch_admission_meta(key,value) VALUES(?,?)", adhoclease.AuthorityRootKey, f.Inputs.AuthorityDir)
	if err = errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	other := f
	other.Setenv(runtimepath.AuthorityEnv, filepath.Join(t.TempDir(), "other"))
	before := enrollmentFiles(t, journal)
	out, diag, err := other.Invoke(t)
	enrollmentKind(t, out, diag, err, "adhoc_enrollment_authority_root_mismatch")
	if _, err := os.Lstat(other.Inputs.AuthorityDir); !os.IsNotExist(err) {
		t.Errorf("conflicting parent created: %v", err)
	}
	if !reflect.DeepEqual(before, enrollmentFiles(t, journal)) {
		t.Error("conflict changed the eligible journal")
	}
	out, diag, err = f.Invoke(t)
	enrollmentResultFromOutput(t, f.Root, out, diag, err)
}
