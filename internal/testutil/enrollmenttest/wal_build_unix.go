//go:build unix

package enrollmenttest

import (
	"bytes"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func composeWAL(t *testing.T, dir string, changes map[string][]byte) (string, error) {
	t.Helper()
	inputs := enrollmentCompilerInputs()
	sqliteCopy := copyWALModule(t, dir, inputs)
	repo := cliartifact.RepositoryPath(".")
	base, err := normalizeOrdinaryBase(repo, OverlayBase(t, inputs))
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		if raw := changes[path]; raw != nil {
			return raw
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(repo, path)
		}
		if replacement := base[path]; replacement != "" {
			path = replacement
		}
		raw, err := ReadFixtureFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	walBootstrapSources(t, changes, read)
	scopeWALFamily(t, changes, WALBootstrap)
	walRecoverySources(t, changes, read)
	scopeWALFamily(t, changes, WALRecovery)
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		driver := filepath.Join(sqliteCopy, "lib", "sqlite_"+runtime.GOOS+"_"+runtime.GOARCH+".go")
		raw := walRecoveryDriver(walBootstrapDriver(t, driver, read(driver)))
		raw = bytes.Replace(raw, []byte("package sqlite3"), []byte("package sqlite3\nimport enrollmentNativeOS \"os\"\nimport enrollmentScopeStrconv \"strconv\""), 1)
		changes[driver] = append(raw, []byte(strings.ReplaceAll(scenarioScopeSource(), "os.", "enrollmentNativeOS."))...)
	}
	walHandoffSources(t, changes, read)
	scopeWALFamily(t, changes, WALHandoff, WALPreDatabase)
	walPublicationSources(t, changes, read)
	scopeWALFamily(t, changes, WALPublication)
	walFDSources(t, changes, read)
	FailureTraceOverlay(t, changes)
	SQLiteTraceOverlay(t, changes, sqliteCopy)
	BarrierOwnerOverlay(t, changes)

	scopeWALFamily(t, changes)
	walProofControls(t, changes, read)
	conn := filepath.Join(sqliteCopy, "conn.go")
	changes[conn] = scopeSQLiteObservers(changes[conn])
	tx := filepath.Join(sqliteCopy, "tx.go")
	changes[tx] = bytes.Replace(changes[tx], []byte("if opts.ReadOnly {"), []byte("if enrollmentCountTransactions && opts.ReadOnly {"), 1)
	proof, err := mutateEnrollmentReplacement(cliartifact.EnrollmentWAL, changes)
	if err != nil {
		return "", err
	}
	for name, raw := range changes {
		if _, err := parser.ParseFile(token.NewFileSet(), name, raw, parser.AllErrors); err != nil {
			t.Fatalf("WAL replacement syntax for %s: %v", name, err)
		}
	}
	path, err := compileWAL(t, dir, sqliteCopy, changes, base, inputs.Environ())
	if err != nil {
		return "", err
	}
	return path, proof.report(t, path)
}

func walProofControls(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	const file = "internal/cli/adhoc_enroll_process_test.go"
	const anchor = "func TestAdhocEnrollProcess(t *testing.T) {"
	raw := read(file)
	if bytes.Count(raw, []byte(anchor)) != 1 {
		t.Fatalf("WAL proof child missing unique entry in %s", file)
	}
	raw = bytes.Replace(raw, []byte("package cli"), []byte("package cli\nimport proofLocks \"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock\""), 1)
	changes[file] = bytes.Replace(raw, []byte(anchor), []byte(anchor+`
 if a:=os.Args;len(a)>=4 && a[len(a)-3]=="enrollment-wal-proof" {
  var err error
  switch a[len(a)-2] {
  case "initialize":
   err=admissionstore.EnrollmentProofInitialize(t.Context(),a[len(a)-1])
  case "namespace":
   inputs:=runtimepath.Capture()
   layout,e:=inputs.Layout();if e!=nil {t.Fatal(e)}
   _,err=admissionstore.New(a[len(a)-1]).ExistingAdhocConfig(t.Context(),layout,inputs)
  case "vdbe":
   db,e:=sql.Open("sqlite",":memory:")
   if e!=nil {t.Fatal(e)}
   _,err=db.ExecContext(t.Context(),"CREATE TABLE enrollment_proof (test INTEGER)")
   if e=db.Close();e!=nil {t.Fatal(e)}
  case "schema_recovery":
   inputs:=runtimepath.Capture()
   layout,e:=inputs.Layout();if e!=nil {t.Fatal(e)}
   _,err=admissionstore.New(a[len(a)-1]).ExistingAdhocConfig(t.Context(),layout,inputs)
   var coded interface { Code() int }
   if !errors.As(err,&coded) || coded.Code()!=261 {t.Fatalf("expected real SQLITE_BUSY_RECOVERY: %v",err)}
   return
  case "receipt_writer":
   err=adhoclease.EnrollmentProofReceiptWriter(t.Context(),a[len(a)-1])
   var coded interface { Code() int }
   if !errors.As(err,&coded) || coded.Code()!=5 {t.Fatalf("expected real SQLITE_BUSY: %v",err)}
   return
  case "pending":
   err=adhoclease.WithEnrollmentReader(t.Context(),adhoclease.Config{Path:a[len(a)-1]},func(bool) error {
    t.Fatal("pending publication reached the reader callback")
    return nil
   })
   var state interface { EnrollmentState() string }
   if !errors.As(err,&state) || state.EnrollmentState()!="ENROLLING" || !errors.Is(err,os.ErrNotExist) {
    t.Fatalf("expected typed ENROLLING and missing owner anchor: %v",err)
   }
   return
  case "continuity":
   err=adhoclease.EnrollmentProofContinuity(t.Context(),a[len(a)-1])
   var refusal interface { ErrorKind() string }
   if !errors.As(err,&refusal) || refusal.ErrorKind()!="adhoc_reference_journal_rollback" {
    t.Fatalf("expected half-published continuity refusal: %v",err)
   }
   return
  case "handoff_wait":
   lease,e:=proofLocks.Acquire(t.Context(),a[len(a)-1])
   if e!=nil {t.Fatal(e)}
   lease.Close()
   return
  default:
   t.Fatal("unknown WAL proof control")
  }
  if err!=nil {t.Log(err)}
  return
 }
`), 1)
	store := admissionPath + "store.go"
	changes[store] = append(read(store), []byte(`
func EnrollmentProofInitialize(ctx context.Context,path string) (err error) {
 db,err:=sql.Open("sqlite",":memory:")
 if err!=nil {return err}
 defer func(){err=errors.Join(err,db.Close())}()
 conn,err:=db.Conn(ctx)
 if err!=nil {return err}
 defer func(){err=errors.Join(err,conn.Close())}()
 return initialize(ctx,conn,path)
}
`)...)
	store = authorityPath + "store.go"
	changes[store] = append(read(store), []byte(`
func EnrollmentProofReceiptWriter(ctx context.Context,path string) (err error) {
 db,err:=sql.Open("sqlite",sqliteuri.File(path,"mode=rw&_pragma=busy_timeout(0)"))
 if err!=nil {return err}
 defer func(){err=errors.Join(err,db.Close())}()
 conn,err:=db.Conn(ctx)
 if err!=nil {return err}
 defer func(){err=errors.Join(err,conn.Close())}()
 ctx=context.WithValue(ctx,enrollmentOwnerWindowKey{},true)
 return withWriterConnection(ctx,conn,false,func(*sql.Conn) error {
  return errors.New("receipt proof unexpectedly acquired the writer")
 })
}
`)...)
	continuity := authorityPath + "continuity_unix.go"
	changes[continuity] = append(read(continuity), []byte(`
func EnrollmentProofContinuity(ctx context.Context,dir string) error {
 release,err:=lockContinuityMode(ctx,dir,false)
 if err==nil {release()}
 return err
}
`)...)
}

func copyWALModule(t *testing.T, dir string, inputs Inputs) string {
	t.Helper()
	module := cliartifact.InOriginalCLIDir(cliartifact.OwnedGoCommand(t, t.Context(), "list", "-m", "-f", "{{.Dir}}", "modernc.org/sqlite"))
	module.Env = inputs.Environ()
	output, err := module.Output()
	if err != nil {
		t.Fatal(err)
	}
	// cmd/go refuses overlays beneath GOMODCACHE.
	privateParent := filepath.Join(dir, "wal-private")
	if err := os.Mkdir(privateParent, 0700); err != nil {
		t.Fatal(err)
	}
	privateInfo, privateErr := os.Stat(privateParent) // #nosec G703 -- Created in the artifact runner's private workspace immediately above.
	if privateErr != nil {
		t.Fatal(privateErr)
	}
	if !privateInfo.IsDir() || privateInfo.Mode().Perm() != 0700 {
		t.Fatal("wal-private parent mode is not 0700")
	}
	sqliteCopy := filepath.Join(privateParent, "sqlite")
	if err := os.CopyFS(sqliteCopy, os.DirFS(strings.TrimSpace(string(output)))); err != nil {
		t.Fatal(err)
	}
	return sqliteCopy
}

var walEnvRead = regexp.MustCompile(`([[:alpha:]_][[:alnum:]_]*\.Getenv)\("([A-Z_]+)"\)`)

func scopeWALFamily(t *testing.T, changes map[string][]byte, protocols ...WALProtocol) {
	t.Helper()
	var arguments string
	for _, protocol := range protocols {
		arguments += ", " + strconv.Quote(string(protocol))
	}
	for name, raw := range changes {
		if !filepath.IsAbs(name) {
			changes[name] = scopeWALSource(t, name, raw, arguments)
		}
	}
}

func scopeWALSource(t *testing.T, name string, raw []byte, protocols string) []byte {
	t.Helper()
	const owner = "internal/daemon/sqliteuri/uri.go"
	var lookup string
	if name == owner {
		lookup = "EnrollmentWALEnv"
	} else {
		lookup = "walScope.EnrollmentWALEnv"
	}
	source := walEnvRead.ReplaceAllStringFunc(string(raw), func(call string) string {
		parts := walEnvRead.FindStringSubmatch(call)
		if !slices.Contains(walFaultEnv, parts[2]) && parts[2] != "GO_WEFT_ENROLL_CAUSE_TRACE" {
			return call
		}
		return lookup + "(" + parts[1] + ", " + strconv.Quote(parts[2]) + protocols + ")"
	})
	if name == owner {
		source = strings.Replace(source, "package sqliteuri", "package sqliteuri\nimport enrollmentScopeStrconv \"strconv\"", 1)
		scope := strings.ReplaceAll(scenarioScopeSource(), "os.", "enrollmentBarrierOS.")
		return []byte(source + scope + `
// EnrollmentWALEnv reads the fault wire only in the child it was encoded for.
func EnrollmentWALEnv(getenv func(string) string,key string, protocols ...string) string {
 if len(protocols)!=0 {
  for _, protocol:=range protocols {if enrollmentScenario==protocol {return getenv(key)}}
  return ""
 }
 switch enrollmentScenario {
 case "wal_bootstrap", "wal_recovery", "wal_handoff", "wal_pre_database", "wal_publication":
  return getenv(key)
 }
 return ""
}
`)
	}
	if source == string(raw) {
		return raw
	}
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, name, source, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range file.Imports {
		if imp.Path.Value == strconv.Quote(enrollmentScopeImport) {
			alias := "sqliteuri"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			return []byte(strings.ReplaceAll(source, lookup, alias+".EnrollmentWALEnv"))
		}
	}
	offset := fs.Position(file.Name.End()).Offset
	return []byte(source[:offset] + "\nimport walScope " + strconv.Quote(enrollmentScopeImport) + source[offset:])
}

func scopeSQLiteObservers(raw []byte) []byte {
	// The copied SQLite module cannot import Weft internals. Generate the same
	// direct-parent check in this package and share it across the observers.
	raw = bytes.Replace(raw, []byte("import ("), []byte("import (\n enrollmentScopeStrconv \"strconv\""), 1)
	raw = bytes.Replace(raw, []byte("c.enrollmentName = dsn\n\tenrollmentConnOpened(dsn)"), []byte("if enrollmentTrackDescriptors { c.enrollmentName = dsn; enrollmentConnOpened(dsn) }"), 1)
	raw = bytes.Replace(raw, []byte("func enrollmentErrorSite() string {"), []byte("func enrollmentErrorSite() string {\n if !enrollmentTraceErrors { return \"\" }"), 1)
	return append(raw, []byte(scenarioScopeSource()+`
var enrollmentTraceErrors = enrollmentScenario != "" && os.Getenv("GO_WEFT_ENROLL_CAUSE_TRACE") != ""
var enrollmentTrackDescriptors = enrollmentScenario == "wal_bootstrap" || enrollmentScenario == "wal_handoff" || enrollmentScenario == "wal_pre_database"
var enrollmentCountTransactions = enrollmentScenario == "wal_bootstrap" &&
 (os.Getenv("GO_WEFT_BOOT_MODE") == "combined" || os.Getenv("GO_WEFT_BOOT_MODE") == "dispatch_recovery")
`)...)
}
