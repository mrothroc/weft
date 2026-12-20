//go:build unix

package enrollmenttest

import (
	"bytes"
	"strings"
	"testing"
)

func walHandoffSources(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	inject := func(path, needle, code string) {
		t.Helper()
		raw := read(path)
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing unique handoff boundary %s: %q", path, needle)
		}
		changes[path] = bytes.Replace(raw, []byte(needle), []byte(code), 1)
	}
	signal := func(role string, stage byte, wait bool) string {
		s := "if os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"handoff\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"" + role + "\" {sqliteuri.EnrollmentBarrierWrite('" + string(stage) + "');sqliteuri.EnrollmentBarrierGC();"
		if wait {
			s += "sqliteuri.EnrollmentBarrierRead(1);"
		}
		return s + "}\n"
	}
	path := "internal/daemon/dispatch/admissionstore/db.go"
	needle := "if err := ctx.Err(); err != nil {"
	inject(path, needle, signal("creator", 'K', true)+needle)
	needle = "if err := fn(conn); err != nil {"
	inject(path, needle, signal("loser", 'J', true)+needle)
	path = "internal/daemon/dispatch/admissionstore/adhoc_bootstrap.go"
	inject(path, "\"os\"", "\"os\"\n\"wefthq.dev/weft/internal/daemon/sqliteuri\"")
	needle = "return visit(err) && candidates == 1"
	inject(path, needle, `candidate := visit(err) && candidates == 1
if candidate && !enrollmentHandoffSelected && os.Getenv("GO_WEFT_BOOT_MODE")=="handoff" && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" {
 enrollmentHandoffSelected=true
 sqliteuri.EnrollmentBarrierWrite('E');sqliteuri.EnrollmentBarrierGC();sqliteuri.EnrollmentBarrierRead(1)
}
return candidate`)
	changes[path] = append(changes[path], []byte("\nvar enrollmentHandoffSelected bool\n")...)
	path = "internal/daemon/adhoclease/source_preparation.go"
	needle = "_, raw, err := source.prepareIssuerEnrollment(ctx, cfg.Path)"
	inject(path, needle, signal("creator", 'P', true)+needle)
	path = "internal/daemon/adhoclease/enrollmentlock/lock_unix.go"
	needle = "// Wait in the kernel; callers withdraw through their contexts."
	inject(path, needle, strings.ReplaceAll(signal("loser", 'L', false), "sqliteuri.", "enrollmentOwnerPipes.")+needle)

	preSignal := func(mode, role string, stage byte, wait bool) string {
		code := "if os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"" + mode + "\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"" + role + "\" {sqliteuri.EnrollmentBarrierWrite('" + string(stage) + "');sqliteuri.EnrollmentBarrierGC();"
		if wait {
			code += "sqliteuri.EnrollmentBarrierRead(1);"
		}
		return code + "}\n"
	}
	path = "internal/daemon/dispatch/admissionstore/adhoc_owner.go"
	inject(path, "\"os\"", "\"os\"\n\"wefthq.dev/weft/internal/daemon/sqliteuri\"")
	needle = "if err = root.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {"
	inject(path, needle, preSignal("before_directory", "creator", 'N', true)+needle)
	needle = "info, err := root.Lstat(name)"
	inject(path, needle, preSignal("after_directory", "creator", 'M', true)+needle)
	path = "internal/daemon/dispatch/admissionstore/adhoc_enroll.go"
	inject(path, "\"os\"", "\"os\"\n\"strings\"")
	needle = "file, e := os.OpenFile(s.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)"
	inject(path, needle, "if strings.HasPrefix(os.Getenv(\"GO_WEFT_BOOT_MODE\"),\"before_\") || strings.HasPrefix(os.Getenv(\"GO_WEFT_BOOT_MODE\"),\"after_\") {if os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" {sqliteuri.EnrollmentBarrierWrite('D');sqliteuri.EnrollmentBarrierGC();sqliteuri.EnrollmentBarrierRead(1)}}\n"+needle)
	path = "internal/daemon/adhoclease/enrollmentlock/lock_unix.go"
	needle = "info, err := f.file.Stat()\n\tif err != nil {\n\t\treturn err\n\t}\n\tif !private(info) {\n\t\treturn ErrIntegrity\n\t}\n\tif errors.Is(anchorErr"
	inject(path, needle, strings.ReplaceAll(preSignal("after_file", "creator", 'F', true), "sqliteuri.", "enrollmentOwnerPipes.")+needle)
	needle = "if err = f.check(); err != nil {"
	inject(path, needle, strings.ReplaceAll(preSignal("after_anchor", "creator", 'A', true), "sqliteuri.", "enrollmentOwnerPipes.")+needle)
	needle = "// Wait in the kernel; callers withdraw through their contexts."
	code := ""
	for _, mode := range []string{"before_directory", "after_directory", "after_file", "after_anchor"} {
		code += preSignal(mode, "creator", 'L', false)
	}
	inject(path, needle, strings.ReplaceAll(code, "sqliteuri.", "enrollmentOwnerPipes.")+needle)
}

func walPublicationSources(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	inject := func(path, needle, replacement string) {
		t.Helper()
		raw := read(path)
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing unique publication boundary %s: %q", path, needle)
		}
		changes[path] = bytes.Replace(raw, []byte(needle), []byte(replacement), 1)
	}
	signal := func(role string, stage byte, wait bool) string {
		code := `if os.Getenv("GO_WEFT_BOOT_MODE")=="continuity_publication" && os.Getenv("GO_WEFT_BOOT_ROLE")=="` + role + `" { sqliteuri.EnrollmentBarrierWrite('` + string(stage) + `');sqliteuri.EnrollmentBarrierGC();`
		if wait {
			code += `sqliteuri.EnrollmentBarrierRead(1);`
		}
		return code + "}\n"
	}
	path := "internal/daemon/adhoclease/continuity_unix.go"
	inject(path, `"os"`, `"os"
 "wefthq.dev/weft/internal/daemon/sqliteuri"`)
	// The shared builder scans constructors lexically. This existing call
	// owns a freshly opened native lock descriptor, never an inherited pipe.
	inject(path, "f := os.NewFile(uintptr(fd), path)", "f := (os.NewFile)(uintptr(fd), path)")
	needle := "\t\tif create {\n\t\t\tif err = os.Link(path, path+\".anchor\"); err != nil && !os.IsExist(err) {"
	inject(path, needle, signal("creator", 'P', true)+needle)
	needle = "func lockContinuityMode(ctx context.Context, directory string, create bool) (func(), error) {"
	inject(path, needle, needle+"\n"+signal("loser", 'C', false))
	path = "internal/daemon/adhoclease/enroll.go"
	needle = "return false, enrollmentRecoveryState(pendingEnrollmentState(ctx, q, cfg.Path, identity))"
	inject(path, needle, `publicationState:=pendingEnrollmentState(ctx,q,cfg.Path,identity)
 if publicationState=="ENROLLING" && os.Getenv("GO_WEFT_BOOT_MODE")=="continuity_publication" && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" && !enrollmentPublicationRead {enrollmentPublicationRead=true;sqliteuri.EnrollmentBarrierWrite('E');sqliteuri.EnrollmentBarrierGC()}
 return false,enrollmentRecoveryState(publicationState)`)
	needle = "func WithEnrollmentReaderStatus(ctx context.Context, cfg Config, fn func(bool) error) (initialBusy bool, err error) {"
	inject(path, needle, needle+` defer func(){
 if os.Getenv("GO_WEFT_BOOT_MODE")=="continuity_publication" && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" && err!=nil {var state interface{EnrollmentState()string};if errors.As(err,&state)&&state.EnrollmentState()=="ENROLLING" {sqliteuri.EnrollmentBarrierWrite('R')}}
 }()`)
	changes[path] = append(changes[path], []byte("\nvar enrollmentPublicationRead bool\n")...)
	path = "internal/daemon/adhoclease/enrollmentlock/lock_unix.go"
	needle = "// Wait in the kernel; callers withdraw through their contexts."
	inject(path, needle, strings.ReplaceAll(signal("loser", 'L', false), "sqliteuri.", "enrollmentOwnerPipes.")+needle)
}
