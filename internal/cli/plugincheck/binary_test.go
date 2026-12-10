package plugincheck

import (
	"archive/zip"
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/gotestenv"
)

// Only this parser test compiles fixtures. Four tiny offline executables share
// one PRIVATE cache. All comparison edge cases stay synthetic. Missing Go or
// an unwritable private cache skips this test only; parser/assertion failures
// never skip. No network or pre-warmed module cache is required.
func TestRealBinaryVersions(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("real-binary fixture needs Go: %v", err)
	}
	root := t.TempDir()
	for _, dir := range []string{"proxy", "home", "cache", "modules", "bin", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			if os.IsPermission(err) {
				t.Skipf("private fixture cache is not writable: %v", err)
			}
			t.Fatal(err)
		}
	}
	publish := func(module, version, mod, source, main string) {
		t.Helper()
		// This fixture publishes only these two modules. Keep filesystem paths
		// rooted in TempDir with literal components, never caller-supplied paths.
		var dir string
		switch module {
		case "example.test/host":
			dir = filepath.Join(root, "proxy", "example.test", "host", "@v")
		case "example.test/plugin":
			dir = filepath.Join(root, "proxy", "example.test", "plugin", "@v")
		default:
			t.Fatalf("unsupported fixture module: %q", module)
		}
		if version == "." || version == ".." || filepath.Base(version) != version || strings.ContainsAny(version, `/\\`) {
			t.Fatalf("fixture version must be a single filename component: %q", version)
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		for suffix, data := range map[string]string{".mod": mod, ".info": fmt.Sprintf(`{"Version":%q,"Time":"2026-01-01T00:00:00Z"}`, version)} {
			if err := os.WriteFile(filepath.Join(dir, version+suffix), []byte(data), 0644); err != nil {
				t.Fatal(err)
			}
		}
		// Root confines the list write even if a path component is a symlink.
		proxyRoot, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = proxyRoot.Close() }()
		list, err := proxyRoot.OpenFile("list", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = list.Close() }()
		if _, err := list.WriteString(version + "\n"); err != nil {
			t.Fatal(err)
		}
		if err := list.Close(); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(dir, version+".zip"))
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		files := map[string]string{"go.mod": mod, "cmd/probe/main.go": main}
		if source != "" {
			files["lib.go"] = source
		}
		for name, body := range files {
			w, e := z.Create(module + "@" + version + "/" + name)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = w.Write([]byte(body)); e != nil {
				t.Fatal(e)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"v1.0.0", "v1.1.0", "v1.2.0"} {
		publish("example.test/host", v, "module example.test/host\ngo 1.20\n", "package host\nfunc Value() string {return \""+v+"\"}\n", "package main\nfunc main(){}\n")
		publish("example.test/plugin", v, "module example.test/plugin\ngo 1.20\nrequire example.test/host "+v+"\n", "", "package main\nimport (\"fmt\";\"example.test/host\")\nfunc main(){fmt.Println(host.Value())}\n")
	}
	install := func(module, version string) string {
		t.Helper()
		cmd := exec.Command(goBin, "install", module+"/cmd/probe@"+version)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + filepath.Dir(goBin), "HOME=" + filepath.Join(root, "home"), "GOPATH=" + filepath.Join(root, "gopath"), "GOBIN=" + filepath.Join(root, "bin"), "GOCACHE=" + filepath.Join(root, "cache"), "GOMODCACHE=" + filepath.Join(root, "modules"), "TMPDIR=" + filepath.Join(root, "tmp"), "GOPROXY=file://" + filepath.Join(root, "proxy"), "GOSUMDB=off", "GOWORK=off", "GOTOOLCHAIN=auto", "CGO_ENABLED=0", "GOENV=off", "GOFLAGS=-modcacherw"}
		cmd.Env = gotestenv.NoTelemetry(t, cmd.Env, filepath.Join(root, "home"))
		if out, err := cmd.CombinedOutput(); err != nil {
			if strings.Contains(string(out), "permission denied") {
				t.Skipf("private fixture cache unavailable: %s", out)
			}
			t.Fatalf("fixture build failed: %v\n%s", err, out)
		}
		return filepath.Join(root, "bin", "probe")
	}
	host, err := buildinfo.ReadFile(install("example.test/host", "v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if host.Main.Version != "v1.1.0" {
		t.Fatalf("host mutation did not land: %+v", host.Main)
	}
	for _, tc := range []struct{ v, outcome, direction string }{{"v1.1.0", "MATCH", "equal"}, {"v1.0.0", "DIVERGED", "host_version_higher"}, {"v1.2.0", "DIVERGED", "plugin_version_higher"}} {
		p, err := buildinfo.ReadFile(install("example.test/plugin", tc.v))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range p.Deps {
			if d.Path == host.Main.Path && d.Version == tc.v {
				found = true
			}
		}
		if !found {
			t.Fatalf("actual installed dependency mutation missing: %+v", p)
		}
		a := Compare(host, p)
		if a.Outcome != tc.outcome || len(a.Rows) != 1 || a.Rows[0].Direction != tc.direction {
			t.Fatalf("real binary envelope: %+v; want %s/%s", a, tc.outcome, tc.direction)
		}
	}
}
