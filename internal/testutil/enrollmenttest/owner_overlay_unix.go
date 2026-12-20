//go:build unix

package enrollmenttest

import (
	"bytes"
	"testing"
)

func walOwnerWindowSources(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	replace := func(raw []byte, needle, code string) []byte {
		t.Helper()
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing unique owner window boundary %q", needle)
		}
		return bytes.Replace(raw, []byte(needle), []byte(code), 1)
	}
	path := "internal/daemon/adhoclease/source_preparation.go"
	raw := read(path)
	needle := "_, raw, err := source.prepareIssuerEnrollment(ctx, cfg.Path)"
	raw = replace(raw, needle, "if os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"owner_receipt\" {ctx = context.WithValue(ctx, enrollmentOwnerWindowKey{}, true)}\n"+needle)
	raw = replace(raw, "preparing = false", "preparing = false\nif os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"owner_pending\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"creator\" {enrollmentOwnerWindowSignal('P',true)}")
	raw = append(raw, []byte(`
type enrollmentOwnerWindowKey struct{}
var enrollmentOwnerWindowPaused bool
func enrollmentOwnerWindowSignal(stage byte, wait bool) {
 sqliteuri.EnrollmentBarrierWrite(stage)
 sqliteuri.EnrollmentBarrierGC()
 if wait {sqliteuri.EnrollmentBarrierRead(1)}
}
`)...)
	changes[path] = raw
	path = "internal/daemon/adhoclease/store.go"
	raw = read(path)
	needle = "if _, err = conn.ExecContext(ctx, \"BEGIN IMMEDIATE\"); err != nil {\n\t\treturn err\n\t}"
	raw = replace(raw, needle, `if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
 if ctx.Value(enrollmentOwnerWindowKey{})==true && os.Getenv("GO_WEFT_BOOT_MODE")=="owner_receipt" && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" {enrollmentOwnerWindowSignal('X',false)}
 return err
 }
 if ctx.Value(enrollmentOwnerWindowKey{})==true && os.Getenv("GO_WEFT_BOOT_MODE")=="owner_receipt" && os.Getenv("GO_WEFT_BOOT_ROLE")=="creator" && !enrollmentOwnerWindowPaused {enrollmentOwnerWindowPaused=true;enrollmentOwnerWindowSignal('W',true)}`)
	changes[path] = raw
	path = "internal/daemon/adhoclease/enroll.go"
	raw = read(path)
	needle = "return false, errors.Join(original, err)"
	raw = replace(raw, needle, `if os.Getenv("GO_WEFT_BOOT_MODE")=="owner_pending" && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" {enrollmentOwnerWindowSignal('R',false)}
 return false, errors.Join(original, err)`)
	changes[path] = raw

	// The implementation's native contention boundary supplies the fixed-side
	// event; the base has no owner lock and reaches X or R instead.
	path = "internal/daemon/adhoclease/enrollmentlock/lock_unix.go"
	raw = read(path)
	raw = bytes.Replace(raw, []byte("package enrollmentlock"), []byte("package enrollmentlock\nimport enrollmentOwnerStrings \"strings\"\nimport enrollmentOwnerPipes \"wefthq.dev/weft/internal/daemon/sqliteuri\""), 1)
	needle = "// Wait in the kernel; callers withdraw through their contexts."
	raw = replace(raw, needle, `if (os.Getenv("GO_WEFT_BOOT_MODE")=="owner_receipt" || os.Getenv("GO_WEFT_BOOT_MODE")=="owner_pending" || os.Getenv("GO_WEFT_BOOT_MODE")=="preparation" || enrollmentOwnerStrings.HasPrefix(os.Getenv("GO_WEFT_BOOT_MODE"),"namespace_")) && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" {enrollmentOwnerPipes.EnrollmentBarrierWrite('L');enrollmentOwnerPipes.EnrollmentBarrierGC()}
 `+needle)
	changes[path] = raw

}

// NamespaceWindowOverlay observes the absent-to-genesis race without changing
// production classification. The witness is a real read whose result is never
// assigned to the bootstrap's decision variables.
func walNamespaceWindowSources(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	replace := func(path, needle, replacement string) {
		t.Helper()
		raw := read(path)
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing unique namespace boundary %s: %q", path, needle)
		}
		changes[path] = bytes.Replace(raw, []byte(needle), []byte(replacement), 1)
	}
	path := "internal/daemon/dispatch/admissionstore/adhoc_owner.go"
	needle := "incomplete, e := s.prepareAdhocOwnerNamespace(ctx, layout, inputs)"
	replace(path, needle, `if enrollmentNamespaceLoser() && os.Getenv("GO_WEFT_BOOT_MODE")!="namespace_pair_race" {
 if !absent || qualified {panic("namespace race did not select absent, unqualified startup")}
 enrollmentBootstrapSignal('N',true)
 if os.Getenv("GO_WEFT_BOOT_MODE")!="namespace_direct" {
  _,witnessErr:=s.adhocConfigMode(ctx,layout,inputs,true,true)
  var probe *adhocBootstrapProbeError
  if !errors.As(witnessErr,&probe) {panic("namespace witness missed probe error")}
  coded,ok:=probe.cause.(interface{Code() int});if !ok || coded.Code()!=5 {panic("namespace witness missed real SQLITE_BUSY")}
 }
}
`+needle)
	needle = "if _, e := os.Lstat(s.path); e == nil {"
	replace(path, needle, `if enrollmentNamespaceLoser() && os.Getenv("GO_WEFT_BOOT_MODE")=="namespace_pair_race" {enrollmentBootstrapSignal('N',true)}
`+needle)
	needle = "current, e := os.Lstat(s.path)"
	replace(path, needle, `if enrollmentNamespaceLoser() {enrollmentNamespaceOwned=true}
`+needle)
	needle = "fresh, classificationErr := s.adhocConfigMode(scoped, layout, inputs, true, true)"
	replace(path, needle, needle+`
if enrollmentNamespaceLoser() {if qualified || classificationErr!=nil {panic("namespace post-O probe failed or gained initializer permission")};enrollmentBootstrapSignal('Q',false)}`)
	changes[path] = append(changes[path], []byte(`
var enrollmentNamespaceOwned bool
func enrollmentNamespaceLoser() bool {
 mode:=os.Getenv("GO_WEFT_BOOT_MODE")
 return os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" && (mode=="namespace_busy" || mode=="namespace_deadline" || mode=="namespace_direct" || mode=="namespace_pair_race")
}
`)...)
	path = "internal/daemon/dispatch/admissionstore/adhoc_config.go"
	needle = "var db *sql.DB"
	replace(path, needle, `if enrollmentNamespaceLoser() && os.Getenv("GO_WEFT_BOOT_MODE")=="namespace_direct" && !enrollmentNamespaceOwned {panic("pair-present namespace queried SQLite before O")}
`+needle)
}
