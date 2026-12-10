//go:build unix

package enrollmenttest

import (
	"bytes"
	"testing"
)

// Every wait is a pipe rendezvous. Overlay code only observes or delays real
// operations; it never substitutes a SQLite error or a successful enrollment.
func walBootstrapSources(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	replace := func(raw []byte, needle, replacement string) []byte {
		t.Helper()
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing unique bootstrap boundary %q", needle)
		}
		return bytes.Replace(raw, []byte(needle), []byte(replacement), 1)
	}
	path := "internal/daemon/dispatch/admissionstore/db.go"
	raw := read(path)
	raw = replace(raw, "if _, err := conn.ExecContext(ctx, \"BEGIN IMMEDIATE\"); err != nil {", "if os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" { enrollmentBootstrapSignal('I', os.Getenv(\"GO_WEFT_BOOT_MODE\")!=\"busy\" && os.Getenv(\"GO_WEFT_BOOT_MODE\")!=\"healthy\") };\nif _, err := conn.ExecContext(ctx, \"BEGIN IMMEDIATE\"); err != nil {")
	raw = replace(raw, "if err := ctx.Err(); err != nil {", "if os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"creator\" && (os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"empty\" || os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"combined\" || os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"atomic\") { enrollmentBootstrapSignal('K',true) };\nif err := ctx.Err(); err != nil {")
	raw = replace(raw, "if err := fn(conn); err != nil {", "if os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" && (os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"combined\" || os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"foreign\") {enrollmentBootstrapSignal('J',true)};\nif err := fn(conn); err != nil {")
	raw = append(raw, []byte(`
// Reclassification repeats real probes; rendezvous only on the initial result.
var enrollmentBootstrapObserved = map[byte]bool{}
func enrollmentBootstrapSignal(stage byte, wait bool) {
 if stage=='E'||stage=='B'||stage=='R' {if enrollmentBootstrapObserved[stage]{return};enrollmentBootstrapObserved[stage]=true}

 if os.Getenv("GO_WEFT_BOOT_MODE")=="" {return}
 sqliteuri.EnrollmentBarrierWrite(stage)
 if wait {sqliteuri.EnrollmentBarrierRead(1)}
}
`)...)
	// The dispatch pause reports this process's live daemon.db driver
	// connections and open read transactions before the 'D' acknowledgement.
	raw = replace(raw, "\"wefthq.dev/weft/internal/daemon/sqliteuri\"", "\"fmt\"\n\t\"wefthq.dev/weft/internal/daemon/sqliteuri\"\n\tsqlite \"modernc.org/sqlite\"\n\t\"wefthq.dev/weft/internal/daemon/adhoclease\"")
	raw = append(raw, []byte(`
func enrollmentDispatchPause(path string) {
 count:=sqlite.EnrollmentOpenConnections(path)
 if count<0 {count=0}; if count>255 {count=255}
 txns:=sqlite.EnrollmentOpenReadTransactions()
 if txns<0 {txns=0}; if txns>255 {txns=255}
 sqliteuri.EnrollmentBarrierWrite(byte(count))
 sqliteuri.EnrollmentBarrierWrite(byte(txns))
 sqliteuri.EnrollmentBarrierWrite('D')
 sqliteuri.EnrollmentBarrierRead(1)
}
// enrollmentCounterSample appends a non-blocking counter sample for the
// ownership test. retained is the count of live retained actual-use readers in
// this process, so a writer start can prove the retained reader was released.
func enrollmentCounterSample(path, stage string) {
 trace:=os.Getenv("GO_WEFT_ENROLL_COUNTER_TRACE")
 if trace=="" {return}
 f,e:=os.OpenFile(trace,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600)
 if e!=nil {panic(e)}
 if _,e=fmt.Fprintf(f,"%s conn=%d tx=%d retained=%d\n",stage,sqlite.EnrollmentOpenConnections(path),sqlite.EnrollmentOpenReadTransactions(),adhoclease.EnrollmentRetainedReaders());e!=nil{panic(e)}
 if e=f.Close();e!=nil{panic(e)}
}
`)...)
	changes[path] = raw
	path = "internal/daemon/dispatch/admissionstore/store.go"
	raw = read(path)
	needleInit := "func initialize(ctx context.Context, conn *sql.Conn, path string) error {"
	raw = replace(raw, needleInit, needleInit+"\nif strings.HasPrefix(os.Getenv(\"GO_WEFT_BOOT_MODE\"),\"healthy\") && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" {panic(\"healthy fallback entered initialize\")}")
	raw = bytes.Replace(raw, []byte("package admissionstore"), []byte("package admissionstore\nimport \"os\""), 1)
	changes[path] = raw
	path = "internal/daemon/dispatch/admissionstore/adhoc_config.go"
	raw = read(path)
	if bytes.Contains(raw, []byte("return cfg, errAdhocBootstrapEmpty")) {
		raw = replace(raw, "return cfg, errAdhocBootstrapEmpty", "if os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" && os.Getenv(\"GO_WEFT_BOOT_MODE\")!=\"foreign\" { enrollmentBootstrapSignal('E',true) };\nreturn cfg, errAdhocBootstrapEmpty")
	} else {
		raw = replace(raw, "if count == 0 {", "if count == 0 {\nif os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" && os.Getenv(\"GO_WEFT_BOOT_MODE\")!=\"foreign\" { enrollmentBootstrapSignal('E',true) }")
	}
	raw = replace(raw, "if count == 0 {", "if count == 0 {\nif os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"atomic\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" {enrollmentBootstrapSignal('P',true)}")
	probeStart := bytes.Index(raw, []byte("if err = db.QueryRowContext(ctx,"))
	if probeStart < 0 {
		t.Fatal("missing schema query")
	}
	branchEnd := bytes.Index(raw[probeStart:], []byte("; err != nil {"))
	if branchEnd < 0 {
		t.Fatal("missing schema query error boundary")
	}
	boundary := string(raw[probeStart : probeStart+branchEnd+len("; err != nil {")])
	raw = replace(raw, boundary, boundary+"\nif os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" { var c interface{Code() int};if errors.As(err,&c){if c.Code()==5{enrollmentBootstrapSignal('B',false)};if c.Code()==261{enrollmentBootstrapSignal('R',false)}} }")

	changes[path] = raw
	path = "internal/daemon/dispatch/admissionstore/adhoc_enroll.go"
	raw = read(path)
	raw = bytes.Replace(raw, []byte("package admissionstore"), []byte("package admissionstore\nimport \"wefthq.dev/weft/internal/daemon/sqliteuri\""), 1)
	raw = replace(raw, "current, e = os.Lstat(s.path)", "if os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"creator\" && os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"combined\" {enrollmentBootstrapSignal('A',true)};\ncurrent, e = os.Lstat(s.path)")
	raw = replace(raw, "// The reader has classified again after any pending owner's native lock.", "if os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" && os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"busy\" {enrollmentBootstrapSignal('F',true)};\n// The reader has classified again after any pending owner's native lock.")
	if bytes.Contains(raw, []byte("if err != nil && !rotate")) {
		raw = replace(raw, "if err != nil && !rotate", "if err != nil && os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"combined\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"loser\" {if _,probeErr:=adhoclease.EnrollmentEligible(ctx,adhoclease.Config{Path:s.path,Layout:layout});probeErr!=nil{return nil,out,probeErr}};\nif err != nil && !rotate")
	}
	raw = replace(raw, "store, e = adhoclease.Open(scoped, cfg); return e", "store, e = adhoclease.Open(scoped, cfg); if os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"dispatch_recovery\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"dispatch\" {enrollmentCounterSample(s.path,\"authority_open\")}; return e")
	changes[path] = raw
	path = "internal/sqliteguard/snapshot.go"
	raw = read(path)
	raw = replace(raw, "return effect(conn)", `effectErr:=effect(conn);if effectErr==nil && os.Getenv("GO_WEFT_BOOT_ROLE")=="creator" && (os.Getenv("GO_WEFT_BOOT_MODE")=="busy" || strings.HasPrefix(os.Getenv("GO_WEFT_BOOT_MODE"),"namespace_")) {sqliteuri.EnrollmentBarrierWrite('W');sqliteuri.EnrollmentBarrierGC();sqliteuri.EnrollmentBarrierRead(1)};return effectErr`)
	// snapshot.go already imports os for artifact ownership.
	if !bytes.Contains(raw, []byte("\"os\"")) {
		raw = bytes.Replace(raw, []byte("package sqliteguard"), []byte("package sqliteguard\nimport \"os\""), 1)
	}
	changes[path] = raw
	path = "internal/daemon/adhoclease/source_preparation.go"
	raw = read(path)
	raw = replace(raw, "_, raw, err := source.prepareIssuerEnrollment(ctx, cfg.Path)", `if mode:=os.Getenv("GO_WEFT_BOOT_MODE");mode=="preparation" || mode=="filesystem" {enrollmentPreparationSignal('T')};`+"\n_, raw, err := source.prepareIssuerEnrollment(ctx, cfg.Path)")
	raw = replace(raw, "r.active.Store(true)", "r.active.Store(true); if os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"dispatch_recovery\" || os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"combined\" { atomic.AddInt32(&enrollmentRetainedReaders, 1) }")
	raw = replace(raw, "r.active.Store(false)", "r.active.Store(false); if os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"dispatch_recovery\" || os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"combined\" { atomic.AddInt32(&enrollmentRetainedReaders, -1) }")

	raw = append(raw, []byte(`
var enrollmentPreparationSeen = map[byte]bool{}
func enrollmentPreparationSignal(stage byte) {
 if enrollmentPreparationSeen[stage] {panic("duplicate preparation barrier")};enrollmentPreparationSeen[stage]=true
 write:=sqliteuri.EnrollmentBarrierWrite
 read:=sqliteuri.EnrollmentBarrierRead
 write(stage)
 if stage=='S' {read('G');sqliteuri.EnrollmentBarrierGC();write('g')}
 read(stage)
}
var enrollmentRetainedReaders int32
func EnrollmentRetainedReaders() int { return int(atomic.LoadInt32(&enrollmentRetainedReaders)) }
`)...)

	changes[path] = raw
	path = "internal/daemon/adhoclease/enroll.go"
	raw = read(path)
	needleFilesystem := "err = withEnrollmentFilesystem(ctx, cfg, func() error {"
	raw = replace(raw, needleFilesystem, `if os.Getenv("GO_WEFT_BOOT_MODE")=="filesystem" {enrollmentPreparationSignal('S')};`+needleFilesystem)
	changes[path] = raw

	walOwnerWindowSources(t, changes, read)
	// Pause after read-only admission so the competing schema commit still tests
	// the initializer's writer-time recheck.
	path = "internal/daemon/dispatch/admissionstore/adhoc_owner.go"
	raw = read(path)
	// Inject a qualified bootstrap probe on a non-administrative dispatch so the
	// actual-use qualified branch runs with the retained reader present.
	raw = replace(raw, "cfg, probeErr = s.adhocConfigMode(ctx, layout, inputs, true, true)", `cfg, probeErr = s.adhocConfigMode(ctx, layout, inputs, true, true)
	if os.Getenv("GO_WEFT_DISPATCH_QUALIFIED")=="1" { probeErr = &adhocBootstrapProbeError{cause: dispatchQualifiedProbe{}} }`)
	raw = replace(raw, "attached, e := s.initializeAdhocAttached(scoped, current)", `if (os.Getenv("GO_WEFT_BOOT_MODE")=="dispatch_recovery" && os.Getenv("GO_WEFT_BOOT_ROLE")=="dispatch") || (os.Getenv("GO_WEFT_BOOT_MODE")=="combined" && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser") {enrollmentCounterSample(s.path,"writer_start")}
if os.Getenv("GO_WEFT_BOOT_MODE")=="foreign" && os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" {enrollmentBootstrapSignal('E',true)}
 attached, e := s.initializeAdhocAttached(scoped, current)`)
	raw = replace(raw, "if e := adhoclease.PrepareExistingIssuerProvenance(ctx, cfg); e != nil {\n\t\t\t\t\treturn nil, out, e\n\t\t\t\t}", "if e := adhoclease.PrepareExistingIssuerProvenance(ctx, cfg); e != nil {\n\t\t\t\t\treturn nil, out, e\n\t\t\t\t}\n\t\t\t\tif os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"dispatch_recovery\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"dispatch\" {enrollmentCounterSample(s.path,\"post_provenance\")}\n\t\t\t\tif os.Getenv(\"GO_WEFT_DISPATCH_FAULT\")==\"after_provenance\" { return nil, out, errors.New(\"adhoc dispatch recovery fault after provenance\") }")
	raw = replace(raw, "defer func() { err = errors.Join(err, releaseRetained()) }()", "defer func() { err = errors.Join(err, releaseRetained()); if os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"dispatch_recovery\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"dispatch\" {enrollmentCounterSample(s.path,\"retained_released\")} }()")
	// The qualified path releases the retained reader before the exclusive
	// initializer; emit a distinct marker so the sequence is observable.
	raw = replace(raw, "if !administrative && releaseRetained != nil {\n\t\t\t\tcallErr = errors.Join(callErr, releaseRetained())\n\t\t\t}", "if !administrative && releaseRetained != nil {\n\t\t\t\tcallErr = errors.Join(callErr, releaseRetained())\n\t\t\t\tif os.Getenv(\"GO_WEFT_BOOT_MODE\")==\"dispatch_recovery\" && os.Getenv(\"GO_WEFT_BOOT_ROLE\")==\"dispatch\" {enrollmentCounterSample(s.path,\"retained_released_qualified\")}\n\t\t\t}")
	// Actual-use eligibility: pause after the wait-enabled provenance probe has
	// closed and before the fresh zero-wait eligibility connection opens. The
	// dispatch role reports its live daemon.db connection count (must be zero)
	// on the pipe immediately before the 'D' acknowledgement. The longer needle
	// selects only the actual-use call in bootstrapAdhocAuthority; the identical
	// text in prepareAdhocOwnerNamespace follows `return false, e` instead.
	raw = replace(raw, "eligible, e := adhoclease.EnrollmentEligible(ctx, cfg)\n\t\t\tif e != nil {\n\t\t\t\tvar pending interface{ EnrollmentState() string }", `if os.Getenv("GO_WEFT_BOOT_MODE")=="dispatch_recovery" && os.Getenv("GO_WEFT_BOOT_ROLE")=="dispatch" {enrollmentDispatchPause(s.path); enrollmentCounterSample(s.path,"eligibility")}
			if os.Getenv("GO_WEFT_DISPATCH_FAULT")=="after_eligibility" { return nil, out, errors.New("adhoc dispatch recovery fault after eligibility") }
			eligible, e := adhoclease.EnrollmentEligible(ctx, cfg)
			if e != nil {
				var pending interface{ EnrollmentState() string }`)
	raw = append(raw, []byte(`
type dispatchQualifiedProbe struct{}
func (dispatchQualifiedProbe) Error() string { return "injected qualified bootstrap contention" }
func (dispatchQualifiedProbe) Code() int { return 5 }
`)...)
	changes[path] = raw
	path = "internal/daemon/adhoclease/enrollmentlock/lock_unix.go"
	raw = changes[path]
	ownerWait := "// Wait in the kernel; callers withdraw through their contexts."
	raw = replace(raw, ownerWait, `if os.Getenv("GO_WEFT_BOOT_ROLE")=="loser" && (os.Getenv("GO_WEFT_BOOT_MODE")=="empty" || os.Getenv("GO_WEFT_BOOT_MODE")=="combined" || os.Getenv("GO_WEFT_BOOT_MODE")=="busy") {enrollmentOwnerPipes.EnrollmentBarrierWrite('L')}
 `+ownerWait)
	changes[path] = raw

	walNamespaceWindowSources(t, changes, read)
}

func walBootstrapDriver(t *testing.T, path string, raw []byte) []byte {
	t.Helper()
	replace := func(raw []byte, needle, replacement string) []byte {
		t.Helper()
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing unique SQLite bootstrap boundary %s: %q", path, needle)
		}
		return bytes.Replace(raw, []byte(needle), []byte(replacement), 1)
	}
	needle := "libc.Xmemset(tls, pWal+72, 0, uint64(48))\n\trc = _sqlite3OsFileSize(tls, (*TWal)(unsafe.Pointer(pWal)).FpWalFd, bp)"
	raw = replace(raw, needle, "enrollmentWALRecoveryBarrier(tls)\n"+needle)
	needle = "func _sqliteDefaultBusyCallback(tls *libc.TLS, ptr uintptr, count int32) (r int32) {"
	raw = replace(raw, needle, needle+"\nenrollmentBootstrapDriver(tls,'H')")
	needle = "func _sqlite3VdbeExec(tls *libc.TLS, p uintptr) (r int32) {"
	raw = replace(raw, needle, needle+"\nenrollmentHealthySQLGuard(tls,p)")
	raw = append(raw, []byte(`
func enrollmentHealthySQLGuard(tls *libc.TLS,p uintptr) {
 if enrollmentScenario!="wal_bootstrap" {return}
 env:=func(s string)string{k,e:=libc.CString(s);if e!=nil{panic(e)};defer libc.Xfree(tls,k);return libc.GoString(libc.Xgetenv(tls,k))}
 mode:=env("GO_WEFT_BOOT_MODE");if (mode!="healthy" && mode!="healthy_recovery")||env("GO_WEFT_BOOT_ROLE")!="loser"{return}
 if Xsqlite3_stmt_readonly(tls,p)!=0{return};q:=libc.GoString(Xsqlite3_sql(tls,p))
 if q!="BEGIN IMMEDIATE"&&q!="COMMIT"&&q!="ROLLBACK"{panic("healthy fallback executed logical write: "+q)}
}
var enrollmentBootstrapDriverSeen = map[byte]bool{}
func enrollmentBootstrapDriver(tls *libc.TLS, stage byte) {
 if enrollmentScenario!="wal_bootstrap" {return}
 env:=func(s string)string{k,e:=libc.CString(s);if e!=nil{panic(e)};defer libc.Xfree(tls,k);return libc.GoString(libc.Xgetenv(tls,k))}
 mode,role:=env("GO_WEFT_BOOT_MODE"),env("GO_WEFT_BOOT_ROLE")
 if stage=='R' && !((mode=="combined" && role=="loser") || ((mode=="healthy_recovery" || mode=="recovery_chain" || mode=="actual_use") && role=="recovery")){return}
 if stage=='H' && !(mode=="actual_use" && (role=="direct-open" || role=="direct-effect")) && !(mode=="dispatch_recovery" && role=="dispatch") && ((mode!="busy" && mode!="healthy") || role!="loser"){return}
 if enrollmentBootstrapDriverSeen[stage]{return};enrollmentBootstrapDriverSeen[stage]=true
 b:=tls.Alloc(1);defer tls.Free(1);*(*byte)(unsafe.Pointer(b))=stage
 if libc.Xwrite(tls,3,b,1)!=1{panic("driver ready")};if libc.Xread(tls,4,b,1)!=1{panic("driver release")}
}
`)...)
	return raw
}
