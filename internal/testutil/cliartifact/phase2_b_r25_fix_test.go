//go:build unix

package cliartifact

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type bR25OwnerOutcome struct {
	Output         string
	Receipt        bR25Receipt
	ProcessFailure error
}

func bR25CheckGreenPoison(marker bool, entries int) error {
	if marker || entries != 0 {
		return fmt.Errorf("r25_refused: green poison marker or guardian entry")
	}
	return nil
}
func bR25AcceptOutcome(scenario string, out bR25OwnerOutcome, infra error) error {
	if infra != nil {
		return infra
	}
	if !out.Receipt.ValidationAccepted {
		return fmt.Errorf("r25_refused: unvalidated outcome")
	}
	if scenario == "r25_poison" {
		if out.ProcessFailure == nil || out.Receipt.RootResult != "fail" || !out.Receipt.PoisonMarker || out.Receipt.GuardianEntries < 1 || !strings.Contains(out.Output, "phase2_B_poison_reached") {
			return fmt.Errorf("r25_refused: missing semantic poison failure")
		}
	} else {
		if out.ProcessFailure != nil {
			return out.ProcessFailure
		}
		if out.Receipt.RootResult != "pass" {
			return fmt.Errorf("r25_refused: green root did not pass")
		}
		if err := bR25CheckGreenPoison(out.Receipt.PoisonMarker, out.Receipt.GuardianEntries); err != nil {
			return err
		}
	}
	return nil
}
func bR25CheckFixtureAdditions(root string, keys []string) error {
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	expected := map[string]bool{}
	for _, base := range []string{"p2_b_owner_test.go", "p2_b_guard_test.go"} {
		key := filepath.Join(physical, "internal/cli/processtest", base)
		expected[key] = true
		info, err := os.Lstat(key)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("r25_refused: fixture symlink collision")
			}
			return fmt.Errorf("r25_refused: existing fixture file")
		}
		if !os.IsNotExist(err) {
			return err
		}
	}
	if len(keys) != 2 {
		return fmt.Errorf("r25_refused: fixture alias collision")
	}
	seen := map[string]bool{}
	for _, key := range keys {
		parent, err := filepath.EvalSymlinks(filepath.Dir(key))
		if err != nil {
			return err
		}
		canonical := filepath.Join(parent, filepath.Base(key))
		if key != canonical || !expected[canonical] || seen[canonical] {
			return fmt.Errorf("r25_refused: fixture alias collision")
		}
		seen[canonical] = true
	}
	return nil
}

func testBR25Fix(t *testing.T) {
	event := func(action, test string) string {
		raw, _ := json.Marshal(bR25Event{Action: action, Package: bR25Package, Test: test})
		return string(raw) + "\n"
	}
	prefix := event("start", "") + event("run", bR25Root)
	good := prefix + event("pass", bR25Root) + event("pass", "")
	t.Run("states", func(t *testing.T) {
		tests := []struct{ name, raw, want string }{
			{"cont_before_pause", prefix + event("cont", bR25Root) + event("pause", bR25Root) + event("pass", bR25Root) + event("pass", ""), "r25_refused: cont without pause"},
			{"double_pause", prefix + event("pause", bR25Root) + event("pause", bR25Root), "r25_refused: pause while paused"},
			{"terminal_paused", prefix + event("pause", bR25Root) + event("pass", bR25Root), "r25_refused: terminal while paused"},
			{"unknown_after", good + event("unknown", ""), "r25_refused: event after package completion"},
			{"testless_after", good + event("run", ""), "r25_refused: event after package completion"},
			{"build_after", good + `{"Action":"build-output","ImportPath":"fixture","Output":"x"}` + "\n", "r25_refused: event after package completion"},
			{"unknown_before", prefix + event("unknown", ""), "r25_refused: unknown package event"},
			{"testless_run", event("start", "") + event("run", ""), "r25_refused: testless lifecycle event"},
			{"missing_package_start", event("run", bR25Root), "r25_refused: test before package start"},
			{"early_package_terminal", event("start", "") + event("pass", ""), "r25_refused: incomplete event stream"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				_, err := bR25Events([]byte(tc.raw))
				if err == nil || err.Error() != tc.want {
					t.Fatalf("expected %q, got %v", tc.want, err)
				}
				t.Log("WATCHED", err)
			})
		}
	})
	t.Run("valid_parallel", func(t *testing.T) {
		raw := prefix + event("pause", bR25Root) + event("cont", bR25Root) + event("pass", bR25Root) + event("pass", "")
		if _, err := bR25Events([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("green_poison", func(t *testing.T) {
		for _, tc := range []struct {
			marker  bool
			entries int
		}{{true, 0}, {false, 1}} {
			if err := bR25CheckGreenPoison(tc.marker, tc.entries); err == nil {
				t.Fatal("r25 green guardian entry/marker admitted")
			} else {
				t.Log("WATCHED", err)
			}
		}
		if err := bR25CheckGreenPoison(false, 0); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("semantic_red", func(t *testing.T) {
		good := bR25OwnerOutcome{Output: "phase2_B_poison_reached", ProcessFailure: errors.New("exit status 93"), Receipt: bR25Receipt{ValidationAccepted: true, RootResult: "fail", PoisonMarker: true, GuardianEntries: 1}}
		if err := bR25AcceptOutcome("r25_poison", good, nil); err != nil {
			t.Fatal(err)
		}
		bad := good
		bad.Receipt.ValidationAccepted = false
		if err := bR25AcceptOutcome("r25_poison", bad, nil); err == nil {
			t.Fatal("unvalidated semantic red accepted")
		} else {
			t.Log("WATCHED", err)
		}
		for _, name := range []string{"stream", "drain"} {
			failure := errors.New("r25_refused: " + name + " infrastructure")
			out := good
			if err := bR25AcceptOutcome("r25_poison", out, failure); !errors.Is(err, failure) {
				t.Fatalf("poison masked %s failure: %v", name, err)
			} else {
				t.Log("WATCHED", err)
			}
		}
	})
	t.Run("additions", func(t *testing.T) {
		for _, name := range []string{"file", "symlink", "alias", "alias_same"} {
			t.Run(name, func(t *testing.T) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(root, "internal/cli/processtest")
				if err = os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				keys := []string{filepath.Join(dir, "p2_b_owner_test.go"), filepath.Join(dir, "p2_b_guard_test.go")}
				want := "r25_refused: existing fixture file"
				switch name {
				case "file":
					deltaControlWrite(t, keys[0], []byte("original"))
				case "symlink":
					if err = os.Symlink("missing", keys[0]); err != nil {
						t.Fatal(err)
					}
					want = "r25_refused: fixture symlink collision"
				case "alias", "alias_same":
					alias := filepath.Join(root, "alias")
					if err = os.Symlink(dir, alias); err != nil {
						t.Fatal(err)
					}
					keys[1] = filepath.Join(alias, "p2_b_guard_test.go")
					if name == "alias_same" {
						keys[1] = filepath.Join(alias, "p2_b_owner_test.go")
					}
					want = "r25_refused: fixture alias collision"
				}
				if err := bR25CheckFixtureAdditions(root, keys); err == nil || err.Error() != want {
					t.Fatalf("expected %q, got %v", want, err)
				} else {
					t.Log("WATCHED", err)
				}
			})
		}
	})
	t.Run("pool_marker_site", func(t *testing.T) {
		if strings.Contains(bMergedOwnerProbe, `os.Stat(filepath.Join(dir,"poison-hit"))`) {
			t.Fatal("r25_refused: dispatcher checks executable directory, not pool marker")
		}
	})
}
