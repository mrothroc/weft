//go:build unix

package enrolltest

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func enrollmentEligibilityOverlay(t *testing.T, changes map[string][]byte) {
	t.Helper()
	enrollmentFailureTraceOverlay(t, changes)
	enrollmentBootstrapSiteOverlay(t, changes)
	edit := func(path, needle, replacement string) {
		t.Helper()
		raw := changes[path]
		if raw == nil {
			var err error
			raw, err = os.ReadFile(cliartifact.RepositoryPath(path))
			if err != nil {
				t.Fatal(err)
			}
		}
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("expected unique %q in %s", needle, path)
		}
		changes[path] = bytes.Replace(raw, []byte(needle), []byte(replacement), 1)
	}
	const admission = "internal/daemon/dispatch/admissionstore/"
	const lease = "internal/daemon/adhoclease/"
	const reader = lease + "enroll.go"
	const lock = lease + "enrollmentlock/lock_unix.go"
	const owner = admission + "adhoc_owner.go"
	const held = admission + "adhoc_enroll.go"
	for _, path := range []string{lock, owner, held, admission + "adhoc_bootstrap.go"} {
		edit(path, "import (", "import (\n\"wefthq.dev/weft/internal/daemon/sqliteuri\"")
	}
	edit(held, "import (", "import (\n\"database/sql\"")
	edit(held, "if s.beforeEnrollmentClose != nil {", `
if os.Getenv("GO_WEFT_BOOT_ROLE")=="creator" {
 s.beforeEnrollmentClose=func(db *sql.DB){
 if err!=nil || out.IssuerID=="" { panic("incomplete creator") }
 sqliteuri.EnrollmentBarrierWrite('C')
 sqliteuri.EnrollmentBarrierRead(1)
 var mode string
 if e:=db.QueryRow("PRAGMA journal_mode").Scan(&mode);e!=nil||mode!="wal"{panic("expected WAL")}
 if _,e:=db.Exec("PRAGMA busy_timeout=0; PRAGMA locking_mode=EXCLUSIVE; BEGIN EXCLUSIVE");e!=nil{panic(e)}
 sqliteuri.EnrollmentBarrierWrite('X')
 sqliteuri.EnrollmentBarrierRead(1)
 if _,e:=db.Exec("ROLLBACK");e!=nil{panic(e)}
 }
}
if s.beforeEnrollmentClose != nil {`)
	const park = "// Keep the zero-wait reader attached"
	edit(owner, park, `if os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" {
 sqliteuri.EnrollmentBarrierWrite('P')
 sqliteuri.EnrollmentBarrierRead(1)
}
`+park)
	const first = "eligible, err := enrollmentEligible(ctx, cfg, reader)"
	edit(reader, first, first+`
if os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" && !eligibilitySampled {
 eligibilitySampled=true
 coded,ok:=err.(interface{Code()int})
 if !ok || coded.Code()!=5 {panic("expected direct eligibility busy")}
 sqliteuri.EnrollmentBarrierWrite('B')
}
`)
	changes[reader] = append(changes[reader], "\nvar eligibilitySampled bool\n"...)
	const wait = "// Wait in the kernel; callers withdraw through their contexts."
	edit(lock, wait, `if os.Getenv("GO_WEFT_BOOT_ROLE")=="loser"{sqliteuri.EnrollmentBarrierWrite('L')}
`+wait)
	const fresh = "fresh, classificationErr := s.adhocConfigMode(scoped, layout, inputs, true, true)"
	edit(owner, fresh, fresh+`
if os.Getenv("GO_WEFT_BOOT_ROLE")=="loser"{sqliteuri.EnrollmentBarrierWrite('F')}
`)

	edit(reader, "import (", "import (\n\"fmt\"")
	changes[reader] = append(changes[reader], `
type eligibilityFault int
func (e eligibilityFault) Error() string {return "eligibility fault"}
func (e eligibilityFault) Code() int {return int(e)}
var eligibilityReads int
var eligibilityFirstDB *sql.DB
func eligibilityClose(db *sql.DB)error{
 err:=db.Close()
 if db!=eligibilityFirstDB{return err}
 switch os.Getenv("GO_WEFT_P3_FAULT"){
 case "close","close_only": return errors.Join(err,errors.New("close fault"))
 }
 return err
}
`...)
	edit(reader, "closeErr := db.Close()", "closeErr := eligibilityClose(db)")
	edit(reader, first, first+`
if fault:=os.Getenv("GO_WEFT_P3_FAULT");fault!="" {
 eligibilityReads++
 if eligibilityReads==1 {
 eligibilityFirstDB=db
 switch fault {
 case "callback","close_only":
 case "recheck":err=enrollmentRecoveryState("ENROLLING")
 case "wrapped":err=fmt.Errorf("wrapped: %w",eligibilityFault(5))
 case "sibling":err=errors.Join(eligibilityFault(5),errors.New("hard fault"))
 case "replacement":
 if e:=os.Rename(cfg.Path+".new",cfg.Path);e!=nil{panic(e)}
 err=eligibilityFault(5)
 case "recovery_busy":err=eligibilityFault(261)
 default:err=eligibilityFault(5)
 }
 }else if eligibilityReads==2 && fault=="pending"{err=enrollmentRecoveryState("ENROLLING")
 }else if eligibilityReads==2 && (fault=="callback"||fault=="second"){err=eligibilityFault(5)}
}
`)
	const again = "eligible, err = enrollmentEligible(owner.context, cfg, reader)"
	edit(reader, again, again+`
if os.Getenv("GO_WEFT_P3_FAULT")=="recheck"{err=eligibilityFault(5)}
`)
	for i, point := range []struct{ path, anchor string }{
		{lock, "func Provision(path string) (err error) {"},
		{lock, "func (l *Lease) Sync() (err error) {"},
		{admission + "adhoc_bootstrap.go", "func (s *Store) initializeAdhocAttached(ctx context.Context, identity os.FileInfo) (*sql.DB, error) {"},
		{lease + "source_preparation.go", "func WithEnrollmentPreparation(ctx context.Context, cfg Config, parent func() error, accept func(context.Context) error) (err error) {"},
		{lease + "store.go", "func openStore(ctx context.Context, cfg Config, administrative bool) (*Store, error) {"},
	} {
		edit(point.path, point.anchor, point.anchor+`
if os.Getenv("GO_WEFT_BOOT_ROLE")=="creator"{sqliteuri.EnrollmentBarrierWrite('`+string("VSIAO"[i])+`')}

if os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" || os.Getenv("GO_WEFT_P3_FAULT")!="" && os.Getenv("GO_WEFT_P3_FAULT")!="close_only" {panic("unexpected enrollment effect")}
`)
	}
	const acquire = "func Acquire(ctx context.Context, path string) (*Lease, error) {"
	edit(lock, acquire, acquire+`
if os.Getenv("GO_WEFT_P3_FAULT")!="" || os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" {
 eligibilityAcquires++
 if eligibilityAcquires>1{panic("repeated owner acquisition")}
 switch os.Getenv("GO_WEFT_P3_FAULT"){case "callback","rotate","wrapped","sibling","close","close_only","missing":panic("unexpected owner acquisition")}
}
`)
	changes[lock] = append(changes[lock], "\nvar eligibilityAcquires int\n"...)
	enrollmenttest.BarrierOwnerOverlay(t, changes)
}

func TestAdhocEnrollEligibilityBusy(t *testing.T) {
	base := captureFixtureInputs()
	changes := map[string][]byte{}
	enrollmentEligibilityOverlay(t, changes)
	binary := buildB1EnrollmentOverlay(t, base, changes)
	t.Run("handoff", func(t *testing.T) {
		f := newB1EnrollmentFixture(t, base)
		plain := f
		f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		start := func(role enrollmenttest.WALRole) *enrollmenttest.BarrierChild {
			return enrollmenttest.StartBarrier(t, f.shared(), enrollmenttest.WALFault{Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALBusy, Role: role})
		}
		a := start(enrollmenttest.WALCreator)
		// Exercise each effect guard on the creator before excluding it on the observer.
		seen := map[byte]bool{}
		for event := a.Event(t); event != 'C'; event = a.Event(t) {
			if event == 0 {
				t.Fatal("creator exited before close")
			}
			seen[event] = true
		}
		for _, event := range []byte("VSIAO") {
			if !seen[event] {
				t.Fatalf("missing creator effect %q", event)
			}
		}
		b := start(enrollmenttest.WALLoser)
		b.Expect(t, 'P')
		a.Resume(t)
		a.Expect(t, 'X')
		b.Resume(t)
		b.Expect(t, 'B')
		stage := b.Event(t)
		a.Resume(t)
		ae, be := a.Cmd.Wait(), b.Cmd.Wait()
		enrollmenttest.BothResults(t, f.shared(), a, b, ae, be)
		if stage != 'L' {
			t.Fatalf("owner wait=%q", stage)
		}
		b.Expect(t, 'F')
		b.Expect(t, 0)
		winner, err := checkConcurrentEnrollmentOutcome([]enrollmentConcurrentResult{
			{a.Out.Bytes(), a.Diag.Bytes(), a.Cause(), ae},
			{b.Out.Bytes(), b.Diag.Bytes(), b.Cause(), be},
		})
		if err != nil || plain.enroll(t) != winner {
			t.Fatalf("identity not retained: %+v %v", winner, err)
		}
	})

	for _, fault := range []string{"callback", "rotate", "close", "close_only", "wrapped", "sibling", "missing", "recheck", "eligible", "second", "recovery_busy", "pending", "replacement"} {
		t.Run(fault, func(t *testing.T) {
			f := newB1EnrollmentFixture(t, base)
			path := filepath.Join(f.root, ".weft", "daemon.db")
			var original enrollmentResult
			if fault == "eligible" {
				if err := admissionstore.New(path).Initialize(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := enrollmentlock.Provision(path); err != nil {
					t.Fatal(err)
				}
			} else {
				original = f.enroll(t)
			}
			if fault == "missing" {
				for _, suffix := range []string{"", ".anchor"} {
					if err := os.Remove(filepath.Join(filepath.Dir(path), enrollmentlock.Name(path)+suffix)); err != nil {
						t.Fatal(err)
					}
				}
			}
			f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
			f.setenv("GO_WEFT_P3_FAULT", fault)
			trace := filepath.Join(t.TempDir(), "cause")
			f.setenv("GO_WEFT_ENROLL_CAUSE_TRACE", trace)
			paths := []string{filepath.Dir(path), f.inputs.Getenv(runtimepath.AuthorityEnv)}
			if fault == "replacement" {
				raw, e := os.ReadFile(path)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(path+".new", raw, 0600); e != nil { //nolint:gosec // G703: destination is inside this test's private t.TempDir fixture.
					t.Fatal(e)
				}
			}
			before := enrollmentFiles(t, paths...)
			var args []string
			if fault == "rotate" {
				args = []string{"--rotate"}
			}
			out, diag, err := f.invoke(t, args...)
			after := enrollmentFiles(t, paths...)
			if fault == "replacement" {
				if !bytes.Equal(before[path].Bytes, after[path].Bytes) {
					t.Fatal("replacement changed")
				}
				delete(before, path+".new")
				delete(before, path)
				delete(after, path)
			}
			// Native WAL companions can change their parent directory metadata.
			delete(before, paths[0])
			delete(after, paths[0])
			if !reflect.DeepEqual(before, after) {
				t.Fatal("authority changed")
			}
			if fault == "recovery_busy" {
				if enrollmentResultFromOutput(t, f.root, out, diag, err) != original {
					t.Fatal("identity changed")
				}
				return
			}
			if fault == "replacement" || fault == "pending" {
				want := "adhoc_reference_journal_rollback"
				if fault == "pending" {
					want = "adhoc_enrollment_recovery_required"
				}
				enrollmentKind(t, out, diag, err, want)
				return
			}
			enrollmentKind(t, out, diag, err, "adhoc_enrollment_unavailable")
			if code, _ := enrollmentPublicSignal(t, diag); code != "INTERNAL" || err.Error() != "exit status 1" {
				t.Fatal(code, err)
			}
			cause, e := os.ReadFile(trace)
			if e != nil {
				t.Fatal(e)
			}
			sites := enrollmentCauseSites(t, cause)
			switch fault {
			case "callback":
				if !reflect.DeepEqual(sites, []string{"P3", "H3"}) {
					t.Fatal(string(cause))
				}
			case "rotate":
				if !reflect.DeepEqual(sites, []string{"H3"}) {
					t.Fatal(string(cause))
				}
			case "close", "close_only":
				if !bytes.Contains(cause, []byte("close fault")) {
					t.Fatal(string(cause))
				}
			}
			if fault != "close_only" && !bytes.Contains(cause, []byte("sqlite: 5")) {
				t.Fatal(string(cause))
			}
		})
	}
}
