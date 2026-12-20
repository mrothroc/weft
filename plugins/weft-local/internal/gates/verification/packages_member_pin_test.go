package verification

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const memberPinWorkFile = "go 1.24.0\n\nuse (\n\t.\n\t./member\n)\n"

func memberPinGoMod(memberVersion, otherVersion string) string {
	return "module example.invalid/root\n\ngo 1.24.0\n\nrequire (\n" +
		"\texample.invalid/member " + memberVersion + "\n" +
		"\texample.invalid/other " + otherVersion + "\n)\n"
}

func memberPinGoSum(memberVersion, otherVersion string) string {
	return "example.invalid/member " + memberVersion + " h1:memberhash=\n" +
		"example.invalid/member " + memberVersion + "/go.mod h1:membermodhash=\n" +
		"example.invalid/other " + otherVersion + " h1:otherhash=\n" +
		"example.invalid/other " + otherVersion + "/go.mod h1:othermodhash=\n"
}

// memberPinFixture builds a workspace whose root go.mod pins a member module
// by version. baseHasWork controls whether go.work is in the base commit.
func memberPinFixture(t *testing.T, baseHasWork bool) (string, string) {
	t.Helper()
	root := t.TempDir()
	if baseHasWork {
		writeFile(t, filepath.Join(root, "go.work"), memberPinWorkFile)
	}
	writeFile(t, filepath.Join(root, "member", "go.mod"), "module example.invalid/member\n\ngo 1.24.0\n")
	writeFile(t, filepath.Join(root, "member", "code.go"), "package member\n")
	writeFile(t, filepath.Join(root, "go.mod"), memberPinGoMod("v0.1.0", "v1.0.0"))
	writeFile(t, filepath.Join(root, "go.sum"), memberPinGoSum("v0.1.0", "v1.0.0"))
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\n")
	writeFile(t, filepath.Join(root, "untouched", "code.go"), "package untouched\n")
	selectionGit(t, root, "init", "-q")
	return root, selectionCommit(t, root)
}

func TestChangedPackagesIgnoresWorkspaceMemberPinBump(t *testing.T) {
	bumpMember := func(t *testing.T, root string) {
		t.Helper()
		writeFile(t, filepath.Join(root, "go.mod"), memberPinGoMod("v0.2.0", "v1.0.0"))
		writeFile(t, filepath.Join(root, "go.sum"), memberPinGoSum("v0.2.0", "v1.0.0"))
	}
	touchChanged := func(t *testing.T, root string) {
		t.Helper()
		writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\n\nfunc Changed() {}\n")
	}
	assertSelection := func(t *testing.T, root, base string, want []string) {
		t.Helper()
		got, err := changedGoPackages(t.Context(), root, base)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("selection=%q, want %q", got, want)
		}
	}

	t.Run("member_pin_bump_with_changed_package", func(t *testing.T) {
		root, base := memberPinFixture(t, true)
		touchChanged(t, root)
		bumpMember(t, root)
		assertSelection(t, root, base, []string{"./changed"})
	})

	t.Run("member_pin_bump_alone", func(t *testing.T) {
		root, base := memberPinFixture(t, true)
		bumpMember(t, root)
		got, err := changedGoPackages(t.Context(), root, base)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("selection=%q, want no packages", got)
		}
	})

	t.Run("non_member_version_changed", func(t *testing.T) {
		root, base := memberPinFixture(t, true)
		touchChanged(t, root)
		writeFile(t, filepath.Join(root, "go.mod"), memberPinGoMod("v0.2.0", "v1.1.0"))
		writeFile(t, filepath.Join(root, "go.sum"), memberPinGoSum("v0.2.0", "v1.1.0"))
		assertSelection(t, root, base, []string{"./..."})
	})

	t.Run("non_member_require_added", func(t *testing.T) {
		root, base := memberPinFixture(t, true)
		writeFile(t, filepath.Join(root, "go.mod"),
			"module example.invalid/root\n\ngo 1.24.0\n\nrequire (\n"+
				"\texample.invalid/member v0.1.0\n"+
				"\texample.invalid/other v1.0.0\n"+
				"\texample.invalid/another v1.0.0\n)\n")
		assertSelection(t, root, base, []string{"./..."})
	})

	t.Run("non_member_go_sum_line_changed", func(t *testing.T) {
		root, base := memberPinFixture(t, true)
		writeFile(t, filepath.Join(root, "go.sum"), memberPinGoSum("v0.1.0", "v1.1.0"))
		assertSelection(t, root, base, []string{"./..."})
	})

	t.Run("go_directive_changed", func(t *testing.T) {
		root, base := memberPinFixture(t, true)
		writeFile(t, filepath.Join(root, "go.mod"),
			"module example.invalid/root\n\ngo 1.25.0\n\nrequire (\n"+
				"\texample.invalid/member v0.1.0\n"+
				"\texample.invalid/other v1.0.0\n)\n")
		assertSelection(t, root, base, []string{"./..."})
	})

	t.Run("work_file_removed", func(t *testing.T) {
		root, base := memberPinFixture(t, true)
		bumpMember(t, root)
		if err := os.Remove(filepath.Join(root, "go.work")); err != nil {
			t.Fatal(err)
		}
		assertSelection(t, root, base, []string{"./..."})
	})

	t.Run("work_file_absent_from_base", func(t *testing.T) {
		root, base := memberPinFixture(t, false)
		writeFile(t, filepath.Join(root, "go.work"), memberPinWorkFile)
		bumpMember(t, root)
		assertSelection(t, root, base, []string{"./..."})
	})

	t.Run("member_outside_checkout", func(t *testing.T) {
		parent := t.TempDir()
		root := filepath.Join(parent, "repo")
		writeFile(t, filepath.Join(parent, "member", "go.mod"), "module example.invalid/member\n\ngo 1.24.0\n")
		writeFile(t, filepath.Join(root, "go.work"), "go 1.24.0\n\nuse (\n\t.\n\t../member\n)\n")
		writeFile(t, filepath.Join(root, "go.mod"), memberPinGoMod("v0.1.0", "v1.0.0"))
		writeFile(t, filepath.Join(root, "go.sum"), memberPinGoSum("v0.1.0", "v1.0.0"))
		selectionGit(t, root, "init", "-q")
		base := selectionCommit(t, root)
		bumpMember(t, root)
		assertSelection(t, root, base, []string{"./..."})
	})
}
