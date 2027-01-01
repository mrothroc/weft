package wirecompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
	"wefthq.dev/weft/core/jsonstrict"
)

const corePath = "wefthq.dev/weft/core"

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pin(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "go.mod")
	f, err := modfile.Parse(path, read(t, path), nil)
	if err != nil {
		t.Fatal(err)
	}
	if dir == "." && len(f.Replace) > 0 {
		t.Fatal("reader replacements forbidden")
	}
	for _, r := range f.Require {
		if r.Mod.Path == corePath && !r.Indirect {
			return r.Mod.Version
		}
	}
	t.Fatal("missing direct core requirement in ", path)
	return ""
}

func goOutput(t *testing.T, dir, work string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOWORK="+work)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %v: %v", args, err)
	}
	return b
}

func verifyBuild(t *testing.T, dir, work, version string) {
	t.Helper()
	var m struct {
		Main         bool
		Dir, Version string
		Replace      *json.RawMessage
	}
	b := goOutput(t, dir, work, "list", "-mod=readonly", "-m", "-json", corePath)
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if work == "off" {
		if m.Main || m.Replace != nil || m.Version != version {
			t.Fatalf("expected unreplaced published core %s", version)
		}
	} else if !m.Main || m.Dir != filepath.Join(dir, "core") {
		t.Fatalf("expected workspace core under %s", dir)
	}
}

func TestWireCompatibility(t *testing.T) {
	if os.Getenv("GOWORK") != "off" {
		t.Fatal("use make check-wire-compat with GOWORK=off for the reader")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "go.work")
	current, decoder := pin(t, root), pin(t, ".")
	if semver.Compare(decoder, current) >= 0 {
		t.Fatalf("reader %s must precede %s", decoder, current)
	}
	verifyBuild(t, ".", "off", decoder)
	verifyBuild(t, root, work, current)
	rows, err := readPolicy(read(t, "breaks.json"), current, decoder)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("workspace core %s (%s), published reader %s, %d declarations", current, root, decoder, len(rows))
	data := goOutput(t, root, work, "run", "-mod=readonly", "./tools/wirecompat/testdata/current.go")
	var cases map[string]json.RawMessage
	if err := jsonstrict.Decode(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 4 {
		t.Fatal("expected exactly four wire cases")
	}
	for _, name := range []string{command, worker, response, manifest} {
		t.Run(name, func(t *testing.T) {
			raw := cases[name]
			if len(raw) == 0 || raw[0] != '{' {
				t.Fatal("missing wire object")
			}
			if name == manifest {
				for _, replacement := range []string{`"name":"daemon:other"`, `"name":"daemon:resolve-pool-options-v1","composable":"yes"`} {
					bad := bytes.Replace(raw, []byte(`"name":"daemon:resolve-pool-options-v1"`), []byte(replacement), 1)
					if bytes.Equal(raw, bad) || decode(name, bad) == nil {
						t.Fatal("bad capability declaration escaped the reader check")
					}
				}
			}
			if err := rows.check(name, raw, func(d declaration) {
				t.Logf("declared break %s %s %s: %s, %s", decoder, name, d.Path, d.Reason, d.Upgrade)
			}); err != nil {
				t.Errorf("core %s refused %s: %v", decoder, name, err)
			}
		})
	}
	for k := range rows {
		t.Errorf("unused break for %s %s %s", decoder, k.record, k.path)
	}
}

// A selected v2 frame must never be sent to an unadvertised strict peer.
func TestGateAuditPeerMatrix(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	raw := goOutput(t, root, filepath.Join(root, "go.work"), "run", "-mod=readonly", "./tools/wirecompat/testdata/current.go", "effort")
	var cases map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{command: "$.gate.effort", worker: "$.record.effort"} {
		var detail *jsonstrict.Error
		if err := decode(name, cases[name]); !errors.As(err, &detail) || detail.Rule != "unknown_field" || detail.Path != path {
			t.Fatalf("misrouted %s: %v", name, err)
		}
	}
}
