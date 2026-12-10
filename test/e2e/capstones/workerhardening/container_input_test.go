//go:build darwin || linux

package workerhardening

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const hardeningContainerRecipe = "test/e2e/testdata/worker-hardening/run-linux-arm64.sh"

// These labels and contents are independent of the recipe's generated manifest.
var hardeningInputCanaries = map[string]string{
	".env":                        "synthetic ignored input canary\n",
	"untracked-source-canary.txt": "synthetic untracked input canary\n",
	"credentials.json":            "synthetic denied input canary\n",
	"neutral-ignore-canary.txt":   "synthetic neutral ignored input canary\n",
}

type hardeningInputFixture struct {
	root, recipe, selected, version string
}

func hardeningInputGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	//nolint:gosec // G702: fixed git operates only on this test's synthetic temporary repository, with hooks disabled and no shell.
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root,
		"-c", "core.hooksPath=/dev/null", "-c", "core.excludesFile=/dev/null",
		"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
	// Darwin temporary-directory warnings are diagnostics, not object IDs or
	// ignored-path data. Keep the exact stdout oracle and preserve stderr.
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("input fixture git %v: %v\n%s\n%s", args, err, out, diagnostic.String())
	}
	if diagnostic.Len() != 0 {
		t.Logf("input fixture git diagnostic: %s", diagnostic.String())
	}
	return strings.TrimSpace(string(out))
}

func hardeningInputWrite(t *testing.T, root, name, value string) {
	t.Helper()
	if !filepath.IsLocal(name) {
		t.Fatal("nonlocal fixture path")
	}
	files, err := os.OpenRoot(filepath.Clean(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Write result is authoritative.
	if err := files.WriteFile(name, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func newHardeningInputFixture(t *testing.T) hardeningInputFixture {
	t.Helper()
	f := hardeningInputFixture{root: t.TempDir()}
	recipe, err := hardeningReadFile(filepath.Join(e2eutil.FindRepoRoot(), hardeningContainerRecipe))
	if err != nil {
		t.Fatal(err)
	}
	f.recipe = filepath.Join(t.TempDir(), "recipe.sh")
	if err := hardeningWriteFile(f.recipe, recipe, 0600); err != nil {
		t.Fatal(err)
	}
	config, err := hardeningReadFile(filepath.Join(e2eutil.FindRepoRoot(), "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile("(?m)^toolchain go([0-9.]+)$").FindSubmatch(config)
	if len(match) != 2 {
		t.Fatal("fixture source must have a concrete toolchain directive")
	}
	f.version = string(match[1])
	hardeningInputGit(t, f.root, "init", "-q")
	hardeningInputWrite(t, f.root, "go.work", string(config))
	hardeningInputWrite(t, f.root, "tracked-source-control.txt", "tracked positive control\n")
	for name, value := range hardeningInputCanaries {
		hardeningInputWrite(t, f.root, name, value)
	}
	// Commit the neutral canary BEFORE adding its ignore rule. It passes the
	// credential and membership predicates and isolates selected-tree ignores.
	hardeningInputGit(t, f.root, "add", "go.work", "tracked-source-control.txt",
		"credentials.json", "neutral-ignore-canary.txt")
	hardeningInputGit(t, f.root, "commit", "-qm", "tracked controls")
	hardeningInputWrite(t, f.root, ".gitignore", "/.env\n/neutral-ignore-canary.txt\n")
	hardeningInputGit(t, f.root, "add", ".gitignore")
	hardeningInputGit(t, f.root, "commit", "-qm", "selected ignore rules")
	f.selected = hardeningInputGit(t, f.root, "rev-parse", "HEAD")
	tracked := strings.Fields(hardeningInputGit(t, f.root, "ls-files"))
	if !slices.Contains(tracked, "neutral-ignore-canary.txt") ||
		!slices.Contains(tracked, "credentials.json") || slices.Contains(tracked, "untracked-source-canary.txt") {
		t.Fatal("fixture membership discriminator invalid")
	}
	ignored := hardeningInputGit(t, f.root, "check-ignore", "--no-index", "neutral-ignore-canary.txt")
	if ignored != "neutral-ignore-canary.txt" {
		t.Fatalf("committed neutral canary is not ignored: response=%q", ignored)
	}
	matching := hardeningInputGit(t, f.root, "check-ignore", "--no-index", "--verbose", "--non-matching",
		"neutral-ignore-canary.txt", "credentials.json", "untracked-source-canary.txt")
	if !strings.Contains(matching, "::\tcredentials.json") ||
		!strings.Contains(matching, "::\tuntracked-source-canary.txt") {
		t.Fatal("credential/membership discriminators were masked by ignore rules")
	}
	return f
}

func hardeningInputCommand(t *testing.T, recipe string, want string, args ...string) string {
	t.Helper()
	//nolint:gosec // G702: fixed sh executes only the tracked test recipe or its owned mutation copy against synthetic Git fixtures.
	cmd := exec.CommandContext(t.Context(), "sh", append([]string{recipe}, args...)...)
	out, err := cmd.CombinedOutput()
	if want == "" {
		if err != nil {
			t.Fatalf("payload control: %v\n%s", err, out)
		}
	} else {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), want) {
			t.Fatalf("payload red missed %q: %v\n%s", want, err, out)
		}
	}
	return string(out)
}

func hardeningInputMembers(t *testing.T, archive string) map[string][]byte {
	t.Helper()
	data, err := hardeningReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	members := map[string][]byte{}
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		value, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, duplicate := members[header.Name]; duplicate {
			t.Fatal("duplicate payload member")
		}
		members[header.Name] = value
	}
	return members
}

func hardeningInputBuild(t *testing.T, f hardeningInputFixture, recipe, out, want string, extra ...string) string {
	t.Helper()
	return hardeningInputCommand(t, recipe, want, append([]string{"--worktree", f.root,
		"--revision", f.selected, "--payload-only", "--fixture-controls", "--output", out}, extra...)...)
}

func hardeningContainerInputControls(t *testing.T) {
	t.Run("MachineID", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		id := strings.Repeat("a", 32)
		for _, control := range []struct{ name, content, expected string }{
			{"missing", "", "machine-id missing"},
			{"uppercase", strings.Repeat("A", 32) + "\n", "malformed machine-id"},
			{"short", strings.Repeat("a", 31) + "\n", "malformed machine-id"},
			{"long", strings.Repeat("a", 33) + "\n", "malformed machine-id"},
			{"no-newline", id, "malformed machine-id"},
			{"mismatch", strings.Repeat("b", 32) + "\n", "machine-id differs from derived image record"},
			{"valid", id + "\n", ""},
		} {
			t.Run(control.name, func(t *testing.T) {
				root := t.TempDir()
				if control.name != "missing" {
					hardeningInputWrite(t, root, "machine-id", control.content)
				}
				hardeningInputCommand(t, f.recipe, control.expected, "--check-machine-id", filepath.Join(root, "machine-id"), "--machine-id", id)
			})
		}
	})
	t.Run("DerivedImagePlan", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		hardeningInputWrite(t, f.root, "go.work", "go 1.2\nuse .\n")
		hardeningInputWrite(t, f.root, "go.mod", "module fixture\n\ngo 1.2\n")
		hardeningInputWrite(t, f.root, "go.sum", "first checksum control\n")
		hardeningInputGit(t, f.root, "add", "go.work", "go.mod", "go.sum")
		hardeningInputGit(t, f.root, "commit", "-qm", "module plan controls")
		base := "golang@sha256:" + strings.Repeat("a", 64)
		machineID := strings.Repeat("c", 32)
		read := func() map[string]string {
			var raw map[string]json.RawMessage
			out := hardeningInputCommand(t, f.recipe, "", "--image-plan", base, "--worktree", f.root, "--machine-id", machineID)
			line := strings.Split(strings.TrimSpace(out), "IMAGE_PLAN=")
			if len(line) != 2 {
				t.Fatal("image plan receipt missing")
			}
			if err := json.Unmarshal([]byte(line[1]), &raw); err != nil {
				t.Fatal(err)
			}
			plan := make(map[string]string)
			for key, value := range raw {
				var text string
				if err := json.Unmarshal(value, &text); err == nil {
					plan[key] = text
				} else {
					plan[key] = string(value)
				}
			}
			return plan
		}
		first, again := read(), read()
		if first["tag"] != again["tag"] || first["machine_id"] != machineID || !strings.Contains(first["dockerfile"], "> /etc/machine-id") || first["run_network"] != "none" || first["goproxy"] != "off" ||
			!strings.Contains(first["dockerfile"], "go mod download all") || !strings.Contains(first["dockerfile"], "go mod verify") ||
			!strings.HasPrefix(first["dockerfile"], "FROM "+base+"\n") ||
			!strings.Contains(first["dockerfile"], "apt-get install -y --no-install-recommends jq") ||
			!strings.Contains(first["dockerfile"], "dpkg-query") ||
			strings.Contains(first["dockerfile"], "COPY ") || strings.Contains(first["dockerfile"], "ADD ") {
			t.Fatal("derived image plan lost pinned base, jq-only install, provenance or offline policy")
		}
		machineID = strings.Repeat("d", 32)
		if read()["tag"] == first["tag"] {
			t.Fatal("derived cache key omitted machine-id")
		}
		t.Log("red=ChangedMachineID changed the derived image key")
		machineID = first["machine_id"]
		base = "golang@sha256:" + strings.Repeat("b", 64)
		if read()["tag"] == first["tag"] {
			t.Fatal("derived cache key omitted base digest")
		}
		base = first["base"]
		hardeningInputWrite(t, f.root, "go.sum", "changed checksum control\n")
		hardeningInputGit(t, f.root, "add", "go.sum")
		hardeningInputGit(t, f.root, "commit", "-qm", "changed sum red control")
		if read()["tag"] == first["tag"] {
			t.Fatal("derived cache key omitted go.sum digest")
		}
		t.Log("red=ChangedGoSum changed the derived image key")
		first = read()
		data, err := hardeningReadFile(f.recipe)
		if err != nil {
			t.Fatal(err)
		}
		if err := hardeningWriteFile(f.recipe, append(data, []byte("# owned recipe hash control\n")...), 0600); err != nil {
			t.Fatal(err)
		}
		if read()["tag"] == first["tag"] {
			t.Fatal("derived cache key omitted recipe digest")
		}
	})
	t.Run("SelectedCommit", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		// None of these live edits may influence the selected commit or tag.
		hardeningInputWrite(t, f.root, "go.work", "go 9.9\ntoolchain go9.9.9\n")
		hardeningInputWrite(t, f.root, ".gitignore", "")
		hardeningInputWrite(t, f.root, "tracked-source-control.txt", "live edit\n")
		out := t.TempDir()
		hardeningInputBuild(t, f, f.recipe, out, "")
		members := hardeningInputMembers(t, filepath.Join(out, "source.tar"))
		if string(members["source/tracked-source-control.txt"]) != "tracked positive control\n" {
			t.Fatal("payload did not use selected tracked blob")
		}
		for name, value := range hardeningInputCanaries {
			if _, found := members["source/"+name]; found {
				t.Fatal("canary admitted:", name)
			}
			for _, data := range members {
				if bytes.Contains(data, []byte(value)) {
					t.Fatal("canary bytes admitted:", name)
				}
			}
		}
		var meta map[string]any
		if json.Unmarshal(members["__recipe__/manifest.json"], &meta) != nil ||
			meta["commit"] != f.selected || meta["toolchain"] != f.version || meta["image_tag"] != "golang:"+f.version {
			t.Fatal("selected toolchain/image provenance lost")
		}
		hardeningInputCommand(t, f.recipe, "", "--check-payload", filepath.Join(out, "source.tar"), "--fixture-controls")
	})
	for _, control := range []struct{ name, old, changed, canary string }{
		{"IgnoreFilterOnlyRed", "ignored = selected_ignored(worktree, entries, Path(private))",
			"ignored = set()  # Owned ignore-filter-only mutation.", "neutral-ignore-canary.txt"},
		{"CredentialRed", "if credential_path(path):  # Credential admission control.",
			"if False:  # Owned credential-admission mutation.", "credentials.json"},
		{"MembershipRed", "entries = tracked_entries(worktree, commit)",
			"entries = tracked_entries(worktree, commit)\n" +
				"    oid = git(worktree, \"hash-object\", \"-w\", \"--stdin\", data=CANARIES[\"untracked-source-canary.txt\"]).decode().strip()\n" +
				"    entries.append({\"path\": \"untracked-source-canary.txt\", \"mode\": \"100644\", \"kind\": \"blob\", \"oid\": oid})",
			"untracked-source-canary.txt"},
	} {
		t.Run(control.name, func(t *testing.T) {
			f := newHardeningInputFixture(t)
			data, err := hardeningReadFile(f.recipe)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(data), control.old) != 1 {
				t.Fatal("payload mutation source shape changed")
			}
			mutant := filepath.Join(t.TempDir(), "mutant.sh")
			if err := hardeningWriteFile(mutant, []byte(strings.Replace(string(data), control.old, control.changed, 1)), 0600); err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			assertion := "payload canary path admitted: " + control.canary
			hardeningInputBuild(t, f, mutant, out, assertion)
			archive := filepath.Join(out, "source.tar")
			// Prove the mutation admitted the file, not just that a fixture failed.
			// Then feed that exact payload to the unchanged inner checker.
			members := hardeningInputMembers(t, archive)
			if string(members["source/"+control.canary]) != hardeningInputCanaries[control.canary] {
				t.Fatal("mutation did not expose its independent canary")
			}
			hardeningInputCommand(t, f.recipe, assertion, "--check-payload", archive, "--fixture-controls")
			t.Logf("red=%s host-and-inner-assertion=%q; tracked source unchanged", control.name, assertion)
		})
	}
	t.Run("GoModFallback", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		hardeningInputGit(t, f.root, "rm", "go.work")
		// Test normalization independently of any installed or selected compiler.
		hardeningInputWrite(t, f.root, "go.mod", "module fixture\n\ngo 1.2\n")
		hardeningInputGit(t, f.root, "add", "go.mod")
		hardeningInputGit(t, f.root, "commit", "-qm", "fallback language directive")
		f.selected = hardeningInputGit(t, f.root, "rev-parse", "HEAD")
		out := t.TempDir()
		result := hardeningInputBuild(t, f, f.recipe, out, "")
		if !strings.Contains(result, "\"toolchain\": \"1.2.0\"") {
			t.Fatal("language directive was not normalized")
		}
	})
	t.Run("RejectAmbiguousToolchain", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		hardeningInputWrite(t, f.root, "go.work", "go 1.2\ntoolchain go1.2.3\ntoolchain go1.2.4\n")
		hardeningInputGit(t, f.root, "add", "go.work")
		hardeningInputGit(t, f.root, "commit", "-qm", "ambiguous fixture")
		f.selected = hardeningInputGit(t, f.root, "rev-parse", "HEAD")
		hardeningInputBuild(t, f, f.recipe, t.TempDir(), "ambiguous toolchain directives")
	})
	t.Run("RejectMalformedToolchain", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		hardeningInputWrite(t, f.root, "go.work", "go 1.2\ntoolchain\n")
		hardeningInputGit(t, f.root, "add", "go.work")
		hardeningInputGit(t, f.root, "commit", "-qm", "malformed fixture")
		f.selected = hardeningInputGit(t, f.root, "rev-parse", "HEAD")
		hardeningInputBuild(t, f, f.recipe, t.TempDir(), "malformed toolchain directive")
	})
	t.Run("RejectTrackedLink", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		hardeningInputWrite(t, f.root, "link-bytes", "outside")
		oid := hardeningInputGit(t, f.root, "hash-object", "-w", "link-bytes")
		hardeningInputGit(t, f.root, "update-index", "--add", "--cacheinfo", "120000,"+oid+",link")
		hardeningInputGit(t, f.root, "commit", "-qm", "link fixture")
		f.selected = hardeningInputGit(t, f.root, "rev-parse", "HEAD")
		hardeningInputBuild(t, f, f.recipe, t.TempDir(), "nonregular tracked input: link")
	})
	t.Run("ArchiveValidation", func(t *testing.T) {
		f := newHardeningInputFixture(t)
		out := t.TempDir()
		hardeningInputBuild(t, f, f.recipe, out, "")
		data, err := hardeningReadFile(filepath.Join(out, "source.tar"))
		if err != nil {
			t.Fatal(err)
		}
		for _, control := range []struct{ name, assertion string }{
			{"duplicate", "extra or duplicate archive path"},
			{"extra", "extra or duplicate archive path"},
			{"traversal", "unsafe source path"},
			{"link", "nonregular or extra archive entry"},
			{"content", "payload content/mode mismatch"},
			{"trailing", "trailing archive bytes outside manifest"},
		} {
			t.Run(control.name, func(t *testing.T) {
				var buffer bytes.Buffer
				writer := tar.NewWriter(&buffer)
				write := func(header *tar.Header, value []byte) {
					if err := writer.WriteHeader(header); err != nil {
						t.Fatal(err)
					}
					if _, err := writer.Write(value); err != nil {
						t.Fatal(err)
					}
				}
				reader := tar.NewReader(bytes.NewReader(data))
				for {
					header, err := reader.Next()
					if errors.Is(err, io.EOF) {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					value, err := io.ReadAll(reader)
					if err != nil {
						t.Fatal(err)
					}
					if header.Name == "source/tracked-source-control.txt" {
						switch control.name {
						case "duplicate":
							write(header, value)
						case "traversal":
							header.Name = "source/../escape"
						case "link":
							header.Typeflag, header.Linkname, header.Size = tar.TypeSymlink, "../escape", 0
							value = nil
						case "content":
							value[0] ^= 1
						}
					}
					write(header, value)
				}
				if control.name == "extra" {
					write(&tar.Header{Name: "source/extra", Mode: 0600, Typeflag: tar.TypeReg}, nil)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				if control.name == "trailing" {
					if _, err := buffer.WriteString("extra nonmanifest bytes"); err != nil {
						t.Fatal(err)
					}
				}
				archive := filepath.Join(t.TempDir(), "invalid.tar")
				if err := hardeningWriteFile(archive, buffer.Bytes(), 0600); err != nil {
					t.Fatal(err)
				}
				hardeningInputCommand(t, f.recipe, control.assertion, "--check-payload", archive, "--fixture-controls")
			})
		}
	})
	for _, args := range [][]string{
		{"-race=false", "-count=1"},
		{"-race", "-count=1", "-count=2"},
		{"-race", "-count=1", "-o=/tmp/output"},
		{"-race", "-count=1", "-parallel=8"},
	} {
		t.Run("RejectArguments/"+strings.Join(args, "_"), func(t *testing.T) {
			f := newHardeningInputFixture(t)
			want := "require exactly -race and -count=1"
			switch {
			case slices.Contains(args, "-count=2"):
				want = "duplicate go test flag"
			case slices.Contains(args, "-o=/tmp/output"):
				want = "unsafe or unsupported go test argument"
			case slices.Contains(args, "-parallel=8"):
				want = "e2e package must be serialized"
			}
			hardeningInputBuild(t, f, f.recipe, t.TempDir(), want,
				append([]string{"--"}, append(args, "./test/e2e/capstones/workerhardening")...)...)
		})
	}
}
