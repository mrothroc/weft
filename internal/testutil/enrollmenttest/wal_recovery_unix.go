//go:build unix

package enrollmenttest

import (
	"bytes"
	"testing"
)

const continuityAcquisitionAnchor = "_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityEstablish, directory: cfg.IssuerDirectory, existing: !created,"

func walRecoverySources(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	helper := `
func enrollmentRaceSignal(stage byte, wait bool) {
 role:=os.Getenv("GO_WEFT_ENROLL_RACE_ROLE")
 if role=="pending"||role=="classified" {role="reader"}
 if (role!="creator"||stage!='D')&&(role!="reader"||stage=='D'){return}
 sqliteuri.EnrollmentBarrierWrite(stage)
 sqliteuri.EnrollmentBarrierGC()
 if wait {sqliteuri.EnrollmentBarrierRead(1)}
}
`
	instrument := func(raw []byte, needle, code string) []byte {
		t.Helper()
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing race boundary %q", needle)
		}
		raw = bytes.Replace(raw, []byte(needle), []byte(code+"\n"+needle), 1)
		return append(raw, []byte(helper)...)
	}

	ownerPath := "internal/daemon/adhoclease/enroll.go"
	ownerRaw := read(ownerPath)
	pendingNeedle := []byte("return false, errors.Join(original, err)")
	if bytes.Count(ownerRaw, pendingNeedle) != 1 {
		t.Fatal("missing pending-refusal boundary")
	}
	ownerRaw = bytes.Replace(ownerRaw, pendingNeedle, []byte("enrollmentRaceSignal('P',false)\nreturn false, errors.Join(original, err)"), 1)
	ownerRaw = instrument(ownerRaw, continuityAcquisitionAnchor, `enrollmentRaceSignal('D',true)`)
	bootstrapPath := "internal/daemon/dispatch/admissionstore/adhoc_enroll.go"
	bootstrapRaw := instrument(read(bootstrapPath), "// The reader has classified again after any pending owner's native lock.", `enrollmentRaceSignal('C',false)`)
	lockPath := "internal/daemon/adhoclease/enrollmentlock/lock_unix.go"
	lockRaw := read(lockPath)
	waitNeedle := []byte("// Wait in the kernel; callers withdraw through their contexts.")
	if bytes.Count(lockRaw, waitNeedle) != 1 {
		t.Fatal("missing native owner wait boundary")
	}
	lockRaw = bytes.Replace(lockRaw, waitNeedle, append([]byte(`if role:=os.Getenv("GO_WEFT_ENROLL_RACE_ROLE");role=="reader"||role=="pending" {enrollmentOwnerPipes.EnrollmentBarrierWrite('U');enrollmentOwnerPipes.EnrollmentBarrierGC()}
`), waitNeedle...), 1)
	changes[ownerPath], changes[bootstrapPath], changes[lockPath] = ownerRaw, bootstrapRaw, lockRaw
}
func walRecoveryDriver(driverRaw []byte) []byte {
	driverRaw = append(driverRaw, []byte(`
var enrollmentDriverRecovered bool
func enrollmentWALRecoveryBarrier(tls *libc.TLS) {
 if enrollmentScenario=="wal_bootstrap" {enrollmentBootstrapDriver(tls,'R');return}
 if enrollmentScenario!="wal_recovery" {return}
 key,e:=libc.CString("GO_WEFT_ENROLL_RACE_ROLE");if e!=nil{panic(e)}
 role:=libc.GoString(libc.Xgetenv(tls,key));libc.Xfree(tls,key)
 if role!="reader"||enrollmentDriverRecovered{return}
 enrollmentDriverRecovered=true
 b:=tls.Alloc(1);defer tls.Free(1)
 *(*byte)(unsafe.Pointer(b))='R'
 if libc.Xwrite(tls,3,b,1)!=1{panic("recovery readiness write")}
 if libc.Xread(tls,4,b,1)!=1{panic("recovery release read")}
}
`)...)
	return driverRaw
}
