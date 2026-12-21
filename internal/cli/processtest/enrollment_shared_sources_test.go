//go:build unix

package processtest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// These are approved real-tree bytes, not assertions inferred by an analyzer.
// They preserve the decoder's full assertions, strict concurrent outcomes, CLI and
// processtest forwarders, attested child/recovery descriptors and the 0700
// construction, including imports. Behavioral arms above call the real APIs.
// Runtime reachability and drain evidence remain independent coordinator gates.
func testEnrollmentSharedSources(t *testing.T) {
	t.Run("build_routes", testEnrollmentBuildRoutes)
	// Host-only recorder overrides use the same attested child route as other
	// explicit fixtures: pin its real producer, not a parallel descriptor.
	pins := map[string]string{
		"internal/testutil/enrollmenttest/legacy_unix.go":              "20c426ef60202b9567763159c3af7562abb15d4ce362f49ec95b92fe61b46256",
		"internal/cli/enrolltest/enrollment_shared_test.go":            "b2dfca9e9ecfbd8320c28c1678e4bdf91e76b49915dc07a144807ef35f3f5068",
		"internal/cli/enrolltest/adhoc_enroll_recorder_test.go":        "c1055215074329f387df11c9e4562ea32c25f9e9cb7f8628be858442d53589bd",
		"internal/cli/processtest/adhoc_enroll_bootstrap_race_test.go": "12e87863e96afbeebd2107cf217780e41a56257ac8ad68874002482e0fb7bc56",
		"internal/cli/enrollment_shared_test.go":                       "18e54ea775d865b9cc8d1fc1bc5c7dcad7eb98b040b0a515ba115c334744701a",
		"internal/cli/processtest/enrollment_shared_test.go":           "6e129b1a1232904627c49e99eeb91a4f87c8714dbeece580075d68d13cd16389",
		"internal/cli/processtest/fixture_environment_test.go":         "a1fce71692e07c0b74444721292ceced1e190c80ee814f400dff9b34f22ad319",
		"internal/testutil/cliartifact/wal_module.go":                  "2cfe9e2997a480e1699f9e6860ce92e26a8d419475097f3e062027c98c4bcd4a",
		"internal/testutil/enrollmenttest/barrier_unix.go":             "c36aadc7d8bffb1e826f49c9feb2ec15d8a30ffab26601828a8d7742743b8ff7",
		"internal/testutil/enrollmenttest/bootstrap_overlay_unix.go":   "7a44240e9163c2a6f453395d0e37d34d7dbef1a176c1b26a859cc3a8308c4570",
		"internal/testutil/enrollmenttest/fixture_unix.go":             "8f8028cea9e25327f69d27d09d3e0efd5221e6cf2c3e359b776aae14d1f00239",
		"internal/testutil/enrollmenttest/inputs.go":                   "96e5215780c379cf7b2d0a1cc44cf903859795225032bb1ff22fdc2d4c2d2053",
		"internal/testutil/enrollmenttest/outcome_unix.go":             "7c97aaf6b61fd948fae7e78777b413f8a397acea90a1e808e6ea26c18f285276",
		"internal/testutil/enrollmenttest/overlay_unix.go":             "315b522b1786beb287b8e554f8304cadb2ce04f3f3905575372415bdc5c00145",
		"internal/testutil/enrollmenttest/read.go":                     "20b7e63a0c77d41b2b52854f8a8048e82f77e0698558ca7c6e2b0e23aaf01891",
		"internal/testutil/enrollmenttest/result_unix.go":              "230eddb586db5b8372053b482b3cdf7bb48812149e20babe1fa1ccf3a2228125",
		"internal/testutil/enrollmenttest/snapshot_unix.go":            "140e4813919f5a49ac8453bec9112468dce155bd5d3a34016532f48ffecb5da7",
		"internal/testutil/enrollmenttest/trace_overlay_unix.go":       "836f96da5b598c796b2e208b34279b02ef6da29a9d0f4f8eac30ffb9c854473a",
		"internal/testutil/enrollmenttest/wal_overlay_unix.go":         "f200b7d8577d3d799e12a377917c17e34d2fc27fc309e7a6b9cd4cf73c3e3480",
		"internal/testutil/enrollmenttest/fd_overlay_unix.go":          "d0d1fc93d3e987714a0013a6c8840326392cd49f747daf483568cb8f212949e4",
		"internal/testutil/enrollmenttest/natural_unix.go":             "a99537b94b718a76d440fa38bf72a1304e6b773be207dcd21fe1b9eaafadcf0f",
		"internal/testutil/enrollmenttest/owner_overlay_unix.go":       "183f96c18c437c19807f12c98380a8687278f0cda370150ea298cecb08348c53",
		"internal/testutil/enrollmenttest/ordinary_build_unix.go":      "1da4a89168d9e45f257e4613adfc8dcbdde82c58caca21e7e315e8ed4900eff8",
		"internal/testutil/enrollmenttest/ordinary_faults_unix.go":     "76b78f9fc615e0e010536efc428342dc40798efab6205b78109a5247daa2e44e",
		"internal/testutil/enrollmenttest/ordinary_recipe_unix.go":     "b17065c8bd7c83cb96376cb764662a08b816e74b522e450d87a186dd2a768060",
		"internal/testutil/enrollmenttest/ordinary_recorder_unix.go":   "a8c0a6a1cde597f9b2441720f8443411c7d9879ae5ebc5e19bb8c6c49718558e",
		"internal/testutil/enrollmenttest/ordinary_sql_unix.go":        "b90d600506fc035ba144b98572b81a1600c0383acb41898baf49efc75c0aa718",
		"internal/testutil/enrollmenttest/scenario_unix.go":            "f6f05a1e8474e197f87deaf27aee35047ba4535beb5854537fd9391be3d6b07a",
		"internal/testutil/enrollmenttest/wal_scenario_unix.go":        "e5b70a5b1c05cacd530f8763d9a18a7096d42e0cb21f9d31d3fb3b0a4714b510",
		"internal/testutil/enrollmenttest/wal_build_unix.go":           "e52cc9f5ed7e62dd8529de71537970c2c8fb7cdae6f935a04fddf6dba7515ac0",
		"internal/testutil/enrollmenttest/wal_handoff_unix.go":         "2462eae5dfd5e97a8eb01264ca8d76d5b620d7b8a5548aeecd3f833e1265f726",
		"internal/testutil/enrollmenttest/wal_recovery_unix.go":        "acfdee0daf7a093ad3d43d47f3ebf572acd68db7bcf1c601992fe3adbd971670",
		"internal/testutil/enrollmenttest/mutation_unix.go":            "3a930abba7135bf8b2b6e00100b75f4cc906a0e7a51983814790089005bdc2b8",
	}
	t.Run("completeness", func(t *testing.T) {
		for _, path := range []string{
			"internal/cli/enrolltest/adhoc_enroll_recorder_test.go",
			"internal/cli/enrollment_shared_test.go",
			"internal/cli/enrolltest/enrollment_shared_test.go",
		} {
			if pins[path] == "" {
				t.Errorf("shared_refused: missing pin for %s", path)
			}
		}

		if err := checkEnrollmentSharedPins(cliartifact.RepositoryPath("internal/testutil/enrollmenttest"), pins); err != nil {
			t.Fatal(err)
		}
	})
	for _, name := range []string{"file_without_pin", "pin_without_file"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := root.Close(); err != nil {
					t.Error(err)
				}
			}()
			copiedPins := make(map[string]string, len(pins))
			for path, pin := range pins {
				copiedPins[path] = pin
				if !strings.HasPrefix(path, "internal/testutil/enrollmenttest/") {
					continue
				}
				raw, err := os.ReadFile(cliartifact.RepositoryPath(path))
				if err != nil {
					t.Fatal(err)
				}
				if err := root.WriteFile(filepath.Base(path), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			const extra = "unlisted.go"
			want := "file without pin: " + extra
			if name == "file_without_pin" {
				if err := root.WriteFile(extra, []byte("package fixture\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				copiedPins["internal/testutil/enrollmenttest/"+extra] = "missing"
				want = "pin without file: " + extra
			}
			err = checkEnrollmentSharedPins(dir, copiedPins)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("shared_refused: lost completeness control %s: %v", name, err)
			}
			t.Log(err)
		})
	}
	for path, want := range pins {
		t.Run(path, func(t *testing.T) {
			raw, err := os.ReadFile(cliartifact.RepositoryPath(path))
			if err != nil {
				t.Fatal(err)
			}
			if err = checkEnrollmentSharedSource(path, raw, want); err != nil {
				t.Fatal(err)
			}
		})
	}
	// Source shells are parsed before their byte comparison: missing roots,
	// multiplicity and import drift cannot be hidden by a matching body name.
	sample := []byte(`package fixture
import "testing"
func TestRoot(t *testing.T) { t.Fatal("assertion") }
`)
	want := fmt.Sprintf("%x", sha256.Sum256(sample))
	if err := checkEnrollmentSharedSource("fixture.go", sample, want); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]string{
		"lost_root":    strings.ReplaceAll(string(sample), "TestRoot", "lostRoot"),
		"multiplicity": string(sample) + "func TestRoot(t *testing.T) {}\n",
		"import":       strings.ReplaceAll(string(sample), "testing", "os"),
		"assertion":    strings.ReplaceAll(string(sample), "t.Fatal", "t.Log"),
	} {
		t.Run(name, func(t *testing.T) {
			if err := checkEnrollmentSharedSource("fixture.go", []byte(change), want); err == nil {
				t.Fatalf("shared_refused: lost source control %s", name)
			}
		})
	}
}

func checkEnrollmentSharedSource(path string, raw []byte, want string) error {
	f, err := parser.ParseFile(token.NewFileSet(), path, raw, parser.AllErrors)
	if err != nil {
		return fmt.Errorf("shared_refused: source parse %s: %w", path, err)
	}
	if strings.HasPrefix(path, "internal/testutil/enrollmenttest/") {
		var producer ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "New" && fmt.Sprint(sel.X) == "admissionstore" {
					producer = n
				}
			case *ast.CompositeLit:
				if sel, ok := v.Type.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Store" || sel.Sel.Name == "Config") && fmt.Sprint(sel.X) == "admissionstore" {
					producer = n
				}
			}
			return true
		})
		if producer != nil {
			return fmt.Errorf("shared_refused: non-test constructor producer %s", path)
		}
	}
	seen := map[string]bool{}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if seen[fn.Name.Name] {
			return fmt.Errorf("shared_refused: declaration multiplicity %s", fn.Name.Name)
		}
		seen[fn.Name.Name] = true
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != want {
		return fmt.Errorf("shared_refused: unlisted source bytes %s", path)
	}
	return nil
}

func checkEnrollmentSharedPins(dir string, pins map[string]string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("shared_refused: source inventory: %w", err)
	}
	const prefix = "internal/testutil/enrollmenttest/"
	files := make(map[string]bool)
	var failures []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files[name] = true
		if _, ok := pins[prefix+name]; !ok {
			failures = append(failures, "shared_refused: file without pin: "+name)
		}
	}
	for path := range pins {
		if strings.HasPrefix(path, prefix) && !files[strings.TrimPrefix(path, prefix)] {
			failures = append(failures, "shared_refused: pin without file: "+strings.TrimPrefix(path, prefix))
		}
	}
	sort.Strings(failures)
	var errs []error
	for _, failure := range failures {
		errs = append(errs, errors.New(failure))
	}
	return errors.Join(errs...)
}
