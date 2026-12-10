package runtimepath

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaptureRuntimeInputs(t *testing.T) {
	for _, key := range []string{Env, AuthorityEnv, "HOME", "TMPDIR"} {
		for _, state := range []string{"unset", "empty", "relative", "invalid", "absolute"} {
			t.Run(key+"/"+state, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("USERPROFILE", home)
				t.Setenv(Env, "")
				t.Setenv(AuthorityEnv, "")
				value := ""
				switch state {
				case "relative":
					value = "relative"
				case "invalid":
					value = filepath.Join(home, "not-a-directory")
					if err := os.WriteFile(value, []byte("fixture"), 0600); err != nil {
						t.Fatal(err)
					}
				case "absolute":
					value = t.TempDir()
				}
				t.Setenv(key, value)
				if state == "unset" {
					if err := os.Unsetenv(key); err != nil {
						t.Fatal(err)
					}
				}
				wantHome, wantErr := os.UserHomeDir()
				wantTemp := os.TempDir()
				got := Capture()
				if got.RuntimeDir != os.Getenv(Env) || got.AuthorityDir != os.Getenv(AuthorityEnv) || got.Home != wantHome || got.TempDir != wantTemp || (got.HomeErr == nil) != (wantErr == nil) {
					t.Fatalf("capture changed environment semantics for %s/%s", key, state)
				}
				t.Setenv(key, "changed-after-capture")
				if got.Home != wantHome || got.TempDir != wantTemp {
					t.Fatal("captured inputs changed")
				}
				if key == Env {
					layout, err := got.Layout()
					want, werr := Resolve(value, wantHome)
					if (err == nil) != (werr == nil) || (err == nil && layout != want) {
						t.Fatalf("runtime resolution changed: got=%+v/%v want=%+v/%v", layout, err, want, werr)
					}
				}
			})
		}
	}
}

func TestExplicitAuthorityInputsStayIndependent(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	selected := filepath.Join(base, "authority")
	inputs := Inputs{RuntimeDir: filepath.Join(base, "runtime"), AuthorityDir: selected, Home: home, TempDir: base}
	t.Setenv(AuthorityEnv, "invalid-relative")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	candidate, err := inputs.CandidateAuthorityRoot()
	if err != nil || candidate != selected {
		t.Fatalf("candidate used ambient state: %s %v", candidate, err)
	}
	if _, err := os.Stat(selected); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("candidate created authority: %v", err)
	}
	if _, err := inputs.ExistingAuthorityRoot(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing resolver created/fell back: %v", err)
	}
	actual, err := inputs.AuthorityRoot()
	if err != nil || actual != selected {
		t.Fatalf("authority used ambient state: %s %v", actual, err)
	}
	layout, err := inputs.Layout()
	if err != nil || layout.Root == actual {
		t.Fatalf("authority followed runtime: %+v %v", layout, err)
	}
}

func TestRuntimeInputsHomeErrorIsLazy(t *testing.T) {
	marker := errors.New("home unavailable")
	inputs := Inputs{RuntimeDir: filepath.Join(t.TempDir(), "runtime"), HomeErr: marker}
	if _, err := inputs.Layout(); err != nil {
		t.Fatal("runtime override consulted HOME:", err)
	}
	inputs.RuntimeDir = ""
	if _, err := inputs.Layout(); !errors.Is(err, marker) || !strings.Contains(err.Error(), "resolve worker runtime HOME") {
		t.Fatalf("HOME error lost: %v", err)
	}
}

// Retain the original transport test name while proving the explicit carrier:
// present values are copied, and a missing value never consults ambient env.
func TestRuntimeInputsContext(t *testing.T) {
	input := Inputs{Home: "explicit", Environment: []string{"HOME=explicit"}}
	supplied := (ProcessInputs{Paths: input}).Clone()
	home, ok := supplied.LookupEnv("HOME")
	got := supplied.Paths
	if !ok || got.Home != input.Home || home != input.Home {
		t.Fatal("input not carried")
	}
	input.Environment[0] = "HOME=changed"
	if value, _ := supplied.LookupEnv("HOME"); value != "explicit" {
		t.Fatal("explicit input aliases its caller")
	}
	t.Setenv("HOME", "ambient")
	if _, ok := (ProcessInputs{}).LookupEnv("HOME"); ok {
		t.Fatal("missing input became an ambient fallback")
	}
}

func TestCapturedAuthorityInputModes(t *testing.T) {
	for _, state := range []string{"unset", "empty", "relative", "invalid", "absolute"} {
		t.Run(state, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(base, "home")
			if err := os.Mkdir(home, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("TMPDIR", base)
			t.Setenv("TMP", base)
			t.Setenv("TEMP", base)
			selected := ""
			switch state {
			case "relative":
				selected = "relative"
			case "invalid":
				selected = filepath.Join(base, "file")
				if err := os.WriteFile(selected, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "absolute":
				selected = filepath.Join(base, "issuer")
			}
			t.Setenv(AuthorityEnv, selected)
			if state == "unset" {
				if err := os.Unsetenv(AuthorityEnv); err != nil {
					t.Fatal(err)
				}
			}
			input := Capture()
			t.Setenv(AuthorityEnv, "changed-relative-authority")
			t.Setenv("HOME", "changed-home")
			t.Setenv("TMPDIR", "changed-temp")
			candidate, err := input.CandidateAuthorityRoot()
			if state == "relative" || state == "invalid" {
				if err == nil {
					t.Fatal("invalid captured authority was accepted")
				}
				if _, err := input.AuthorityRoot(); err == nil {
					t.Fatal("writer accepted invalid authority")
				}
				return
			}
			want := selected
			if want == "" {
				want = filepath.Join(home, ".weft", "adhoc-authorities")
			}
			if err != nil || candidate != want {
				t.Fatalf("captured authority changed: got=%s err=%v want=%s", candidate, err, want)
			}
			if _, err := os.Lstat(want); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("candidate created authority: %v", err)
			}
			if _, err := input.ExistingAuthorityRoot(); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("existing mode changed: %v", err)
			}
			created, err := input.AuthorityRoot()
			if err != nil || created != want {
				t.Fatalf("writer ignored captured input: %s %v", created, err)
			}
		})
	}
}
