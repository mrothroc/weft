//go:build unix

package enrollmenttest

import "fmt"

const authorityPath = "internal/daemon/adhoclease/"
const admissionPath = "internal/daemon/dispatch/admissionstore/"

func (c *ordinaryComposition) ordinaryFaults() {
	continuity := authorityPath + "continuity.go"
	crash := c.guard(continuity, ContinuityCrash)
	rotation := c.guard(continuity, RotationHold)
	anchor := "func (w *Continuity) boundary(stage string) error {"
	c.put(continuity, string(ContinuityCrash), anchor, anchor+fmt.Sprintf(`
 if %s && os.Getenv("GO_WEFT_ENROLL_FAULT") == stage {
  enrollmentFaultCount++
  if os.Getenv("GO_WEFT_ENROLL_FAULT_SECOND") != "1" || enrollmentFaultCount == 2 {
   if path:=os.Getenv("GO_WEFT_ENROLL_OCCURRENCE_TRACE");path!="" {
    if err:=os.WriteFile(path,[]byte(fmt.Sprintf("%%s:%%d",stage,enrollmentFaultCount)),0600);err!=nil {panic(err)}
   }
   os.Exit(77)
  }
 }
 if %s && stage == "finalized" {
  enrollmentRotationFinalized++
  if enrollmentRotationFinalized == 1 {
   path := os.Getenv("GO_WEFT_ROTATION_BARRIER")
   if err := os.WriteFile(path+".ready", []byte("drain committed"),0600); err != nil { panic(err) }
   for {
    if _, err := os.Stat(path+".release"); err == nil { break }
    <-time.After(5*time.Millisecond)
   }
  }
 }
`, crash, rotation))
	c.useImport(continuity, "time", "time")
	c.useImport(continuity, "fmt", "fmt")
	c.append(continuity, string(ContinuityCrash), "var enrollmentFaultCount, enrollmentRotationFinalized int")

	issuer := authorityPath + "issuer.go"
	guard := c.guard(issuer, KeyCrash)
	c.put(issuer, "key_sync", "err = f.Sync()", fmt.Sprintf(`err = f.Sync()
 if %s && os.Getenv("GO_WEFT_ENROLL_KEY_FAULT") == "key_sync" { os.Exit(77) }`, guard))
	c.put(issuer, "directory_sync", "return issuerKeyID(epoch, key)", fmt.Sprintf(`if %s && os.Getenv("GO_WEFT_ENROLL_KEY_FAULT") == "directory_sync" { os.Exit(77) }
 return issuerKeyID(epoch, key)`, guard))

	for _, site := range []struct {
		file, anchor string
		stage        InitializationStage
		after        bool
	}{
		{admissionPath + "adhoc_enroll.go", "identity, e := file.Stat()", JournalCreated, false},
		{admissionPath + "store.go", "err = adhoclease.InitializeAttachmentProvenance(ctx, conn, path, authority)", IdentityUncommitted, true},
		{admissionPath + "adhoc_enroll.go", "current, e = os.Lstat(s.path)", IdentityCommitted, false},
		{authorityPath + "enroll.go", continuityAcquisitionAnchor, DirectoryAllocated, false},
	} {
		osName := c.useImport(site.file, "os", "os")
		crash := fmt.Sprintf("if %s && %s.Getenv(\"GO_WEFT_ENROLL_INIT_FAULT\") == %q { %s.Exit(77) }", c.guard(site.file, InitializeCrash), osName, site.stage, osName)
		replacement := crash + "\n" + site.anchor
		if site.after {
			replacement = site.anchor + "\n" + crash
		}
		c.put(site.file, string(site.stage), site.anchor, replacement)
	}

	native := authorityPath + "continuity_unix.go"
	hold := c.guard(native, LazyOwnerHold)
	trace := c.guard(native, RotationTrace)
	anchor = "info, err := f.Stat()"
	c.put(native, "lazy_owner_hold_and_rotation_acquired", anchor, fmt.Sprintf(`if %s {
  p := os.Getenv("GO_WEFT_ENROLL_BARRIER")
  if e := os.WriteFile(p+".ready", []byte("held"),0600); e != nil { panic(e) }
  for {
   if _, e := os.Stat(p+".release"); e == nil { break }
   select { case <-ctx.Done(): panic(ctx.Err()); case <-time.After(5*time.Millisecond): }
  }
 } else if %s {
  p := os.Getenv("GO_WEFT_ROTATION_LOCK_TRACE")
  if e := os.WriteFile(p+".acquired", []byte("acquired"),0600); e != nil { panic(e) }
 }
 %s`, hold, trace, anchor))
	ownerLock := authorityPath + "enrollmentlock/lock_unix.go"
	anchor = "// Wait in the kernel; callers withdraw through their contexts."
	c.put(ownerLock, string(LazyOwnerWait), anchor, fmt.Sprintf(`if %s {
  if e := os.WriteFile(os.Getenv("GO_WEFT_ENROLL_WAITING"), []byte("waiting"),0600); e != nil { panic(e) }
 }
 %s`, c.guard(ownerLock, LazyOwnerWait), anchor))

	enroll := authorityPath + "enroll.go"
	anchor = "s, err := openStore(ctx, cfg, true)"
	c.put(enroll, string(JournalSwap), anchor, fmt.Sprintf(`if %s {
  raw,e := os.ReadFile(cfg.Path)
  if e != nil { panic(e) }
  if e = os.WriteFile(cfg.Path+".replacement",raw,0600); e != nil { panic(e) }
  if e = os.Rename(cfg.Path+".replacement",cfg.Path); e != nil { panic(e) }
 }
 %s`, c.guard(enroll, JournalSwap), anchor))

	gate := authorityPath + "gate_unix.go"
	anchor = "func owned(info os.FileInfo) bool {"
	c.put(gate, string(ForeignWitness), anchor, anchor+fmt.Sprintf("\nif %s && info.Name() == \"witness.json\" { return false }\n", c.guard(gate, ForeignWitness)))

	anchor = "if err != unix.EWOULDBLOCK && err != unix.EAGAIN {"
	c.put(native, "rotation_waiting", anchor, fmt.Sprintf(`if %s {
  p := os.Getenv("GO_WEFT_ROTATION_LOCK_TRACE")
  if e := os.WriteFile(p+".waiting", []byte("waiting"),0600); e != nil { panic(e) }
 }
 %s`, trace, anchor))

	for _, guard := range []struct{ fault, anchor string }{
		{"provision", "func Provision(path string) (err error) {"},
		{"acquire", "func Acquire(ctx context.Context, path string) (*Lease, error) {"},
		{"sync", "func (l *Lease) Sync() (err error) {"},
	} {
		c.put(ownerLock, "healthy_owner_"+guard.fault, guard.anchor, guard.anchor+fmt.Sprintf(`
 if %s { panic("healthy root reached owner infrastructure: %s") }
 `, c.guard(ownerLock, HealthyOwner), guard.fault))
	}
	c.readOnlyFaults()

	// Re-exec with the raw inherited environment before invoking the selected command.
	child := "internal/cli/adhoc_enroll_process_test.go"
	execName := c.useImport(child, "os/exec", "exec")
	anchor = "args := os.Args"
	c.put(child, "foreign_witness_nested_reexec", anchor, fmt.Sprintf(`if %s {
  if output := os.Getenv("GO_WEFT_ENROLL_NESTED_OUTPUT"); output != "" && len(os.Args)>=3 && os.Args[len(os.Args)-2]=="enroll-scope-replay" {
   self, err := os.Executable()
   if err != nil { t.Fatal(err) }
   root := os.Args[len(os.Args)-1]
   if root == "" { t.Fatal("missing nested enrollment root") }
   cmd := %s.CommandContext(t.Context(), self, "-test.run=^TestAdhocEnrollProcess$", "--", "enroll-cli", "adhoc", "enroll", "--root", root, "--json")
   cmd.Env = os.Environ()
   raw, err := cmd.CombinedOutput()
   if err != nil { t.Fatalf("nested enrollment retained a fault: %%v %%s",err,raw) }
   if err := os.WriteFile(output,raw,0600); err != nil { t.Fatal(err) }
   os.Args = os.Args[:len(os.Args)-2]
  }
 }
 %s`, c.guard(child, ForeignWitness), execName, anchor))
	c.ordinaryProofControls()
}

// These entry points are compiled only into the generated ordinary driver.
func (c *ordinaryComposition) ordinaryProofControls() {
	const child = "internal/cli/adhoc_enroll_process_test.go"
	locks := c.useImport(child, authorityPathImport+"/enrollmentlock", "proofLocks")
	auth := c.useImport(child, authorityPathImport, "proofAuthority")
	admission := c.useImport(child, "wefthq.dev/weft/internal/daemon/dispatch/admissionstore", "proofAdmission")
	c.put(child, "ordinary_proof_entry", "func TestAdhocEnrollProcess(t *testing.T) {",
		fmt.Sprintf(`func TestAdhocEnrollProcess(t *testing.T) {
 if a:=os.Args;len(a)>=3 && a[len(a)-3]=="enrollment-proof-control" {
  action,path:=a[len(a)-2],a[len(a)-1]
  var err error
  switch action {
  case "provision","acquire","sync": err=%s.EnrollmentProofOwner(t.Context(),action,path)
  case "authority_writer": err=%s.EnrollmentProofWriter(t.Context())
  case "admission_writer": err=%s.EnrollmentProofWriter(t.Context())
  case "dsn": err=%s.EnrollmentProofDSN(path)
  case "authority_sql": err=%s.EnrollmentProofDSN(path)
  case "read_sites":
   inputs:=runtimepath.Capture()
   layout,e:=inputs.Layout();if e!=nil {t.Fatal(e)}
   store:=%s.New(path)
   if _,_,e=store.RecordedAuthorityRoot(t.Context());e!=nil {t.Fatal(e)}
   cfg,e:=store.ExistingAdhocConfig(t.Context(),layout,inputs);if e!=nil {t.Fatal(e)}
   if _,e=%s.EnrollmentEligible(t.Context(),cfg);e!=nil {t.Fatal(e)}
   issuer,e:=%s.OpenExistingIssuer(t.Context(),cfg);if e!=nil {t.Fatal(e)}
   if e=issuer.Close();e!=nil {t.Fatal(e)}
  default: t.Fatalf("unknown enrollment proof control %%q",action)
  }
  if err!=nil {t.Log(err)}
  return
 }
`, locks, auth, admission, admission, auth, admission, auth, auth))
	lock := authorityPath + "enrollmentlock/lock_unix.go"
	scope := c.useImport(lock, enrollmentScopeImport, "enrollmentScope")
	c.append(lock, "healthy_owner_control", fmt.Sprintf(`
func EnrollmentProofOwner(ctx context.Context, action,path string) error {
 if action=="provision" {return Provision(path)}
 restore:=%s.EnrollmentProofSuspendScenario()
 err:=Provision(path)
 var lease *Lease
 if action=="sync" && err==nil {lease,err=Acquire(ctx,path)}
 restore()
 if err!=nil {return err}
 if action=="acquire" {lease,err=Acquire(ctx,path);if err==nil {lease.Close()};return err}
 defer lease.Close()
 return lease.Sync()
}
`, scope))
	c.append(authorityPath+"store.go", "authority_writer_control", `
func EnrollmentProofWriter(ctx context.Context) error {
 store,err:=openStore(ctx,Config{},true)
 if err==nil {return store.db.Close()}
 return err
}
`)
	c.append(admissionPath+"db.go", "admission_writer_control", `
func EnrollmentProofWriter(ctx context.Context) error {
 db,err:=New("").open(ctx,true)
 if err==nil {return db.Close()}
 return err
}
`)
	c.append(admissionPath+"adhoc_config.go", "dsn_control", `
func EnrollmentProofDSN(dsn string) error {
 db,err:=enrollmentObservedOpen("proof","sqlite",dsn)
 if err==nil {return db.Close()}
 return err
}
`)
	c.append(authorityPath+"issuer_context.go", "authority_sql_control", `
func EnrollmentProofDSN(dsn string) error {
 db,err:=enrollmentObservedOpen("proof","sqlite",dsn)
 if err==nil {return db.Close()}
 return err
}
`)
	c.append("internal/daemon/sqliteuri/uri.go", "owner_control_scope", `
func EnrollmentProofSuspendScenario() func() {
 saved:=enrollmentScenario
 enrollmentScenario=""
 return func(){enrollmentScenario=saved}
}
`)
}

const authorityPathImport = "wefthq.dev/weft/internal/daemon/adhoclease"
