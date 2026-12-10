package sdlccontract

import (
	"errors"
	"io/fs"
	"sort"
	"strings"
	"testing"
)

// expectedNames is the canonical set this module is required to publish.
// Add to it ONLY when adding a new lifecycle to workflows/, and update
// callers in the same change.
var expectedNames = []string{
	"design-lifecycle",
	"escalation-lifecycle",
	"release-lifecycle",
	"software-engineering",
}

func TestNames_ReturnsCanonicalSet(t *testing.T) {
	got := Names()
	if len(got) != len(expectedNames) {
		t.Fatalf("Names() returned %d entries, want %d: got=%v", len(got), len(expectedNames), got)
	}
	want := make([]string, len(expectedNames))
	copy(want, expectedNames)
	sort.Strings(want)
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("Names()[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}

func TestNames_ReturnsCopy(t *testing.T) {
	a := Names()
	a[0] = "MUTATED"
	b := Names()
	if b[0] == "MUTATED" {
		t.Fatalf("Names() returned shared backing array: subsequent call observed mutation")
	}
}

func TestRead_ReturnsNonEmptyForEachCanonicalName(t *testing.T) {
	for _, name := range expectedNames {
		t.Run(name, func(t *testing.T) {
			data, err := Read(name)
			if err != nil {
				t.Fatalf("Read(%q) returned error: %v", name, err)
			}
			if len(data) == 0 {
				t.Fatalf("Read(%q) returned empty bytes", name)
			}
			// Sanity: every lifecycle YAML declares a process block with a
			// name field. Don't fully parse here (keeps deps minimal) — just
			// substring-match the line that gen-lifecycle and the runtime
			// parser both rely on.
			if !strings.Contains(string(data), "process:") {
				t.Fatalf("Read(%q) bytes do not contain a process block", name)
			}
			if !strings.Contains(string(data), "name:") {
				t.Fatalf("Read(%q) bytes do not contain a name field", name)
			}
			if !strings.Contains(string(data), "states:") {
				t.Fatalf("Read(%q) bytes do not contain a states block", name)
			}
		})
	}
}

func TestRead_UnknownNameReturnsErrUnknownLifecycle(t *testing.T) {
	cases := []string{
		"",
		"nonexistent",
		"software_engineering", // underscore vs hyphen — common mistake
		"../etc/passwd",
		"workflows/software-engineering",
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Read(name)
			if err == nil {
				t.Fatalf("Read(%q) returned nil error, want ErrUnknownLifecycle", name)
			}
			if !errors.Is(err, ErrUnknownLifecycle) {
				t.Fatalf("Read(%q) returned %v, want errors.Is ErrUnknownLifecycle", name, err)
			}
		})
	}
}

func TestMustRead_PanicsOnUnknown(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("MustRead(\"nonexistent\") did not panic")
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("MustRead panic value is %T, want string: %v", r, r)
		}
		if !strings.Contains(msg, "sdlccontract.MustRead") {
			t.Fatalf("MustRead panic message %q lacks expected prefix", msg)
		}
	}()
	_ = MustRead("nonexistent")
}

func TestMustRead_ReturnsBytesOnKnown(t *testing.T) {
	data := MustRead("software-engineering")
	if len(data) == 0 {
		t.Fatalf("MustRead(software-engineering) returned empty bytes")
	}
}

func TestFS_EnumeratesExactlyTheCanonicalSet(t *testing.T) {
	root := FS()
	var found []string
	err := fs.WalkDir(root, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".yaml") {
			t.Fatalf("FS contains non-YAML file %q — contract is YAML-only", path)
		}
		// Path is "workflows/<name>.yaml"; strip prefix and suffix.
		base := strings.TrimSuffix(strings.TrimPrefix(path, "workflows/"), ".yaml")
		found = append(found, base)
		return nil
	})
	if err != nil {
		t.Fatalf("fs.WalkDir failed: %v", err)
	}
	sort.Strings(found)
	want := make([]string, len(expectedNames))
	copy(want, expectedNames)
	sort.Strings(want)
	if len(found) != len(want) {
		t.Fatalf("FS enumerates %d files, want %d: found=%v want=%v", len(found), len(want), found, want)
	}
	for i := range found {
		if found[i] != want[i] {
			t.Fatalf("FS file[%d] = %q, want %q", i, found[i], want[i])
		}
	}
}

func TestFS_ReadFileMatchesRead(t *testing.T) {
	for _, name := range expectedNames {
		t.Run(name, func(t *testing.T) {
			viaRead, err := Read(name)
			if err != nil {
				t.Fatalf("Read(%q) error: %v", name, err)
			}
			viaFS, err := fs.ReadFile(FS(), "workflows/"+name+".yaml")
			if err != nil {
				t.Fatalf("fs.ReadFile via FS() error: %v", err)
			}
			if string(viaRead) != string(viaFS) {
				t.Fatalf("Read and FS().ReadFile disagree for %q (lengths %d vs %d)", name, len(viaRead), len(viaFS))
			}
		})
	}
}
