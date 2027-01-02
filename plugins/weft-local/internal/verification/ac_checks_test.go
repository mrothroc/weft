package verification

import (
	"slices"
	"testing"
)

func TestAcceptanceChecks(t *testing.T) {
	ac := "2. Criteria that name go test packages and test names\n6. go test -count=1 ./plugins/weft-local/runtimegates/... ./plugins/weft-local/internal/gatecatalog/... exit 0; make verify-generated exits 0; make stage-bundled-package leaves no diff."
	p := ParseAcceptanceChecks(ac)
	if p.Invalid != "" || len(p.Go) != 1 || len(p.Go[0].Packages) != 2 || !slices.Equal(p.Unsupported, []string{"make verify-generated", "make stage-bundled-package"}) || len(ExtractACFilePaths(p.Text)) != 0 {
		t.Fatalf("%+v", p)
	}
	for _, s := range []string{"Update src/git/config.go and foo.sh.", "Document TestAnswer_test.go", "Confirm the existing behavior.", "No checks", "Named test: criteria that name go test packages"} {
		p := ParseAcceptanceChecks(s)
		if p.Invalid != "" || len(p.Go)+len(p.Names)+len(p.Unsupported) > 0 || !slices.Equal(ExtractACFilePaths(p.Text), ExtractACFilePaths(s)) {
			t.Errorf("%q changed: %+v", s, p)
		}
	}
	for _, s := range []string{"go test -exec evil .", "go test ../foo", "go test -args abc", "go test -count 100 .", "go test ./foo | cat", "go test ./foo && true", "go test -run TestX/Child ./...", "go test /tmp/pkg", "go test -run TestX.* ./pkg", "go test -run TestX -run TestY .", "go test ./foo/../bar", "go test -tags=all ./...", "GOFLAGS=-x go test ."} {
		if p := ParseAcceptanceChecks(s); p.Invalid == "" {
			t.Errorf("accepted %q: %+v", s, p)
		}
	}
}
