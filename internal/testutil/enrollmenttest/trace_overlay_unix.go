//go:build unix

package enrollmenttest

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func FailureTraceOverlay(t *testing.T, changes map[string][]byte) {
	t.Helper()
	failureTraceOverlay(t, changes, nil)
}

func failureTraceOverlay(t *testing.T, changes map[string][]byte, recipe *ordinaryComposition) {
	t.Helper()
	path := "internal/daemon/adhoclease/store.go"
	boundary := "func withWriterConnection(ctx context.Context, conn *sql.Conn, commit bool, fn func(*sql.Conn) error) (err error) {"
	source := recorderSource(t, changes, recipe, path)
	if recipe != nil {
		guard := recipe.guard(path, NaturalRecord)
		recipe.useImport(path, "runtime", "runtime")
		recipe.put(path, "natural_cause_writer", boundary, boundary+"\nif "+guard+" { defer func(){enrollmentOriginTrace(err)}() }")
		if recipe.err != nil {
			return
		}
		source = []byte(recipe.files[path].source)
	} else {
		if bytes.Count(source, []byte(boundary)) != 1 {
			t.Fatal("missing source writer trace boundary")
		}
		source = bytes.Replace(source, []byte(boundary), []byte(boundary+"\ndefer func(){enrollmentOriginTrace(err)}()"), 1)
		source = bytes.Replace(source, []byte("import ("), []byte("import (\n\"runtime\""), 1)
	}
	source = append(source, []byte(`
func enrollmentOriginTrace(err error) {
 path:=os.Getenv("GO_WEFT_ENROLL_CAUSE_TRACE");if path==""||err==nil{return};var code interface{Code()int};if !errors.As(err,&code){return}
 var pcs [64]uintptr;n:=runtime.Callers(2,pcs[:]);frames:=runtime.CallersFrames(pcs[:n]);var site string
 for{frame,more:=frames.Next();site+=fmt.Sprintf("%s:%d <- ",frame.Function,frame.Line);if !more{break}}
 f,e:=os.OpenFile(path,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{panic(e)}
 if _,e=fmt.Fprintf(f,"leaf-site: code=%d site=%s\n",code.Code(),site);e!=nil{panic(e)};if e=f.Close();e!=nil{panic(e)}
}
`)...)
	changes[path] = source

	path = "internal/cli/adhoc_enroll.go"
	raw := recorderSource(t, changes, recipe, path)
	needle := []byte("return &issuerContextCommandError{public: safeEnrollmentError(err), cause: err}")
	if recipe != nil {
		guard := recipe.guard(path, NaturalRecord)
		syscall := recipe.useImport(path, "syscall", "enrollmentTraceSyscall")
		osName := recipe.useImport(path, "os", "enrollmentTraceOS")
		if recipe.err != nil {
			return
		}
		for _, site := range []struct{ name, previous string }{
			{"layout", "layout, err := inputs.Layout()\n\tif err != nil {"},
			{"journal_scope", "if err = validateIssuerJournalScope(journal); err != nil {"},
			{"placement", "err = adhoclease.ValidateIssuerPlacement(adhoclease.Config{Path: journal, Layout: layout, IssuerDirectory: parent})\n\t}\n\tif err != nil {"},
			{"enroll_authority", "value, err := admissionstore.New(journal).EnrollAdhocAuthority(ctx, layout, inputs, rotate)\n\tif err != nil {"},
		} {
			anchor := site.previous + "\n\t\t" + string(needle)
			replacement := site.previous + "\n\t\tif " + guard + " { enrollmentFailureTrace(err) }\n\t\t" + string(needle)
			recipe.put(path, "natural_cause_"+site.name, anchor, replacement)
		}
		if recipe.err != nil {
			return
		}
		raw = []byte(recipe.files[path].source)
		defer func() {
			changes[path] = bytes.ReplaceAll(changes[path], []byte("enrollmentTraceSyscall.Errno"), []byte(syscall+".Errno"))
			changes[path] = bytes.ReplaceAll(changes[path], []byte("enrollmentTraceOS."), []byte(osName+"."))
		}()
	} else {
		if bytes.Count(raw, needle) == 0 {
			t.Fatal("missing enrollment cause boundary")
		}
		raw = bytes.ReplaceAll(raw, needle, append([]byte("enrollmentFailureTrace(err)\n"), needle...))
		raw = bytes.Replace(raw, []byte("package cli"), []byte("package cli\nimport enrollmentTraceSyscall \"syscall\"\nimport enrollmentTraceOS \"os\""), 1)
	}
	raw = append(raw, []byte(`
func enrollmentFailureTrace(err error){
 path:=enrollmentTraceOS.Getenv("GO_WEFT_ENROLL_CAUSE_TRACE");if path==""{return};f,e:=enrollmentTraceOS.OpenFile(path,enrollmentTraceOS.O_CREATE|enrollmentTraceOS.O_APPEND|enrollmentTraceOS.O_WRONLY,0600);if e!=nil{panic(e)};defer f.Close()
 type causeNode struct {Type,State,Kind,Site string;Code int;Errno uint64;Joined,Truncated bool;Children []causeNode}
 nodes:=0;var typed func(error)causeNode
 typed=func(e error)causeNode{
  nodes++;if e==nil||nodes>256{return causeNode{Truncated:true}}
  n:=causeNode{Type:fmt.Sprintf("%T",e)}
  if s,ok:=e.(interface{EnrollmentState()string});ok{n.State=s.EnrollmentState()}
  if k,ok:=e.(interface{ErrorKind()string});ok{n.Kind=k.ErrorKind()}
  if c,ok:=e.(interface{Code()int});ok{n.Code=c.Code()};if site,ok:=e.(interface{EnrollmentSite()string});ok{n.Site=site.EnrollmentSite()}
  if errno,ok:=e.(enrollmentTraceSyscall.Errno);ok{n.Errno=uint64(errno)}
  switch x:=e.(type){case interface{Unwrap()[]error}:n.Joined=true;for _,c:=range x.Unwrap(){n.Children=append(n.Children,typed(c))};case interface{Unwrap()error}:n.Children=append(n.Children,typed(x.Unwrap()))}
  return n
 }
 raw,e:=json.Marshal(typed(err));if e!=nil{panic(e)};fmt.Fprintf(f,"typed-cause: %s\n",raw)
 fmt.Fprintf(f,"deadline-exceeded: %t\n",errors.Is(err,context.DeadlineExceeded))
 n:=0;var walk func(error);walk=func(e error){if e==nil||n>=256{return};n++;fmt.Fprintf(f,"%T: %v\n",e,e);if s,ok:=e.(interface{EnrollmentState()string});ok{fmt.Fprintln(f,"state:",s.EnrollmentState())};if c,ok:=e.(interface{Code()int});ok{fmt.Fprintln(f,"sqlite:",c.Code())};switch x:=e.(type){case interface{Unwrap()[]error}:for _,c:=range x.Unwrap(){walk(c)};case interface{Unwrap()error}:walk(x.Unwrap())}}
 walk(err)
}
`)...)
	changes[path] = raw
}

// Capture the SQL leaf's stack at construction, before database/sql unwinds it.
func SQLiteTraceOverlay(t *testing.T, changes map[string][]byte, dir string) {
	t.Helper()
	for _, name := range []string{"error.go", "conn.go", "tx.go"} {
		path := filepath.Join(dir, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case "error.go":
			raw = bytes.Replace(raw, []byte("type Error struct {"), []byte("type Error struct {\n enrollmentSite string"), 1)
			raw = append(raw, []byte("\nfunc(e *Error) EnrollmentSite() string{return e.enrollmentSite}\n")...)
		case "conn.go":
			raw = bytes.Replace(raw, []byte("import ("), []byte("import (\n\"runtime\"\n\"os\"\nunix \"golang.org/x/sys/unix\""), 1)
			// Stamp only the constructor the BUSY control reaches: SQLite reports
			// SQLITE_BUSY with errmsg equal to errstr. The with-message constructor
			// has no control, so it carries no site.
			leaf := []byte("str, rc, s), code: int(rc)}")
			if bytes.Count(raw, leaf) != 1 {
				t.Fatalf("SQLite error leaf constructor not unique in %s", path)
			}
			raw = bytes.Replace(raw, leaf, []byte("str, rc, s), code: int(rc), enrollmentSite: enrollmentErrorSite()}"), 1)
			// Track live driver connections by filename for the private overlay's
			// handle-closure proof; only the query key is the daemon.db path. The
			// connection's OWN main-db descriptor is captured at open so the fd guard
			// can exempt exactly the authority store's connections.
			raw = bytes.Replace(raw, []byte("type conn struct {\n\tdb  uintptr"), []byte("type conn struct {\n\tenrollmentName string\n\tenrollmentFDCaptured bool\n\tenrollmentFD int32\n\tenrollmentDev uint64\n\tenrollmentIno uint64\n\tdb  uintptr"), 1)
			raw = bytes.Replace(raw, []byte("\tc.db = db\n"), []byte("\tc.db = db\n\tc.enrollmentName = dsn\n\tenrollmentConnOpened(dsn)\n\tenrollmentConnCapture(c)\n"), 1)
			raw = bytes.Replace(raw, []byte("func (c *conn) PrepareContext(ctx context.Context, query string) (ds driver.Stmt, err error) {"), []byte("func (c *conn) PrepareContext(ctx context.Context, query string) (ds driver.Stmt, err error) {\n\tenrollmentConnCapture(c)"), 1)
			raw = bytes.Replace(raw, []byte("\tc.Lock() // Defend against race with .interrupt invoked by context handling.\n\n\tdefer c.Unlock()\n"), []byte("\tc.Lock() // Defend against race with .interrupt invoked by context handling.\n\n\tdefer c.Unlock()\n\tdefer func() {\n\t\tif c.enrollmentName != \"\" {\n\t\t\tenrollmentConnClosed(c)\n\t\t\tc.enrollmentName = \"\"\n\t\t}\n\t}()\n"), 1)
			raw = append(raw, []byte(`
var enrollmentConnMu sync.Mutex
var enrollmentConnCounts = map[string]int{}
func enrollmentConnKey(name string) string {
 name = strings.TrimPrefix(name, "file:")
 name = strings.TrimPrefix(name, "//")
 if i := strings.IndexByte(name, '?'); i >= 0 { name = name[:i] }
 return name
}
func enrollmentConnOpened(name string) {
 key := enrollmentConnKey(name)
 enrollmentConnMu.Lock()
 enrollmentConnCounts[key]++
 enrollmentConnMu.Unlock()
}
func enrollmentConnClosed(c *conn) {
 if c.enrollmentName=="" {return}
 key:=enrollmentConnKey(c.enrollmentName)
 enrollmentConnMu.Lock()
 if enrollmentConnCounts[key] > 0 { enrollmentConnCounts[key]-- }
 if c.enrollmentFDCaptured {
  t:=enrollmentSourceFDTuple{c.enrollmentDev,c.enrollmentIno,c.enrollmentFD}
  if e,ok:=enrollmentSourceFDs[t];ok {
   // SQLite's unix VFS may defer the OS close while another connection still
   // holds a lock on the inode: modernc sqlite@v1.45.0
   // lib/sqlite_darwin_arm64.go unixClose :25941-25948 -> setPendingFd :25727.
   // The Go connection WAS closed; move the exact tuple to closed-pending.
   ino:=[2]uint64{t.dev,t.ino}
   if e.state=="live-authority" {if enrollmentLiveAuthority[ino]>0{enrollmentLiveAuthority[ino]--}}
   if e.state=="live-other" {if enrollmentLiveOther[ino]>0{enrollmentLiveOther[ino]--}}
   e.state="closed-pending";e.site=e.site+"|closed";enrollmentSourceFDs[t]=e
  }
 }
 enrollmentConnMu.Unlock()
}
type enrollmentSourceFDTuple struct{ dev,ino uint64;fd int32 }
type enrollmentSourceFDEntry struct{ state,site string }
var enrollmentSourceFDs=map[enrollmentSourceFDTuple]enrollmentSourceFDEntry{}
var enrollmentLiveAuthority=map[[2]uint64]int{}
var enrollmentLiveOther=map[[2]uint64]int{}
var enrollmentAuthorityTotal int
var enrollmentAuthoritySeen int
var enrollmentAuthorityHook func(string)
var enrollmentAuthorityHookFired bool
func SetEnrollmentAuthorityHook(fn func(string)) { enrollmentAuthorityHook=fn }
func enrollmentConnAuthoritySite() (bool,string) {
 var pcs [64]uintptr;n:=runtime.Callers(2,pcs[:]);frames:=runtime.CallersFrames(pcs[:n])
 authority:=false
 var sites []string
 collecting:=false
 for {
  f,more:=frames.Next();fn:=f.Function
  if !collecting {
   if strings.HasPrefix(fn,"wefthq.dev/")&&!strings.Contains(fn,"database/sql"){collecting=true}else{if !more{break};continue}
  }
  if len(sites)<3 {sites=append(sites,fmt.Sprintf("%s:%d",fn,f.Line))}
  if strings.Contains(fn,"adhoclease.openStore")||strings.Contains(fn,"adhoclease.(*Store).write")||strings.Contains(fn,"adhoclease.openEffectAttachmentPrepared"){authority=true}
  if !more {break}
 }
 return authority,strings.Join(sites," <- ")
}
func enrollmentCaptureTrace(fd int32,ino uint64,state,site string) {
 trace:=os.Getenv("GO_WEFT_GUARD_CAPTURE_TRACE");if trace=="" {return}
 f,e:=os.OpenFile(trace,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{panic(e)}
 if _,e=fmt.Fprintf(f,"capture fd=%d ino=%d state=%s site=%s\n",fd,ino,state,site);e!=nil{panic(e)}
 if e=f.Close();e!=nil{panic(e)}
}
// enrollmentConnCapture attributes this connection's own main-db descriptor to
// the authority store only when its open stack is an authority-store path.
func enrollmentConnCapture(c *conn) {
 if c.enrollmentFDCaptured||c.db==0||c.enrollmentName=="" {return}
 path:=enrollmentConnKey(c.enrollmentName)
 var source unix.Stat_t
 if err:=unix.Stat(path,&source);err!=nil {return}
 p,err:=libc.CString("main");if err!=nil {return};defer libc.Xfree(c.tls,p)
 var filePtr uintptr
 if sqlite3.Xsqlite3_file_control(c.tls,c.db,p,sqlite3.SQLITE_FCNTL_FILE_POINTER,uintptr(unsafe.Pointer(&filePtr)))!=sqlite3.SQLITE_OK||filePtr==0 {return}
 fd:=(*sqlite3.TunixFile)(unsafe.Pointer(filePtr)).Fh
 if fd<0 {return}
 c.enrollmentFDCaptured=true;c.enrollmentFD=fd;c.enrollmentDev=uint64(source.Dev);c.enrollmentIno=uint64(source.Ino)
 authority,site:=enrollmentConnAuthoritySite()
 t:=enrollmentSourceFDTuple{c.enrollmentDev,c.enrollmentIno,c.enrollmentFD}
 ino:=[2]uint64{t.dev,t.ino}
 state:="live-other";if authority {state="live-authority"}
 enrollmentConnMu.Lock()
 if e,ok:=enrollmentSourceFDs[t];ok {
  if e.state=="live-authority" {if enrollmentLiveAuthority[ino]>0{enrollmentLiveAuthority[ino]--}}
  if e.state=="live-other" {if enrollmentLiveOther[ino]>0{enrollmentLiveOther[ino]--}}
 }
 enrollmentSourceFDs[t]=enrollmentSourceFDEntry{state:state,site:site}
 if authority {enrollmentLiveAuthority[ino]++;enrollmentAuthorityTotal++;enrollmentAuthoritySeen++} else {enrollmentLiveOther[ino]++}
 fire:=authority && !enrollmentAuthorityHookFired
 if fire {enrollmentAuthorityHookFired=true}
 hook:=enrollmentAuthorityHook
 enrollmentConnMu.Unlock()
 enrollmentCaptureTrace(fd,uint64(source.Ino),state,site)
 if fire && hook!=nil {hook(path)}
}
func EnrollmentSourceFDState(dev,ino uint64,fd int32) (string,string,bool) {
 enrollmentConnMu.Lock();defer enrollmentConnMu.Unlock()
 e,ok:=enrollmentSourceFDs[enrollmentSourceFDTuple{dev,ino,fd}]
 return e.state,e.site,ok
}
func EnrollmentLiveOtherCount(dev,ino uint64) int {
 enrollmentConnMu.Lock();defer enrollmentConnMu.Unlock()
 return enrollmentLiveOther[[2]uint64{dev,ino}]
}
func EnrollmentAuthoritativeSourceCount() int {
 enrollmentConnMu.Lock();defer enrollmentConnMu.Unlock()
 return enrollmentAuthorityTotal
}
func EnrollmentAuthoritativeSourceSeen() int {
 enrollmentConnMu.Lock();defer enrollmentConnMu.Unlock()
 return enrollmentAuthoritySeen
}

// EnrollmentOpenConnections reports live driver connections opened against path.
func EnrollmentOpenConnections(path string) int {
 enrollmentConnMu.Lock()
 defer enrollmentConnMu.Unlock()
 return enrollmentConnCounts[enrollmentConnKey(path)]
}
`)...)
			raw = append(raw, []byte(`
var enrollmentReadTxMu sync.Mutex
var enrollmentReadTxOpen int
func enrollmentReadTxOpened() {
 enrollmentReadTxMu.Lock()
 enrollmentReadTxOpen++
 enrollmentReadTxMu.Unlock()
}
func enrollmentReadTxClosed() {
 enrollmentReadTxMu.Lock()
 if enrollmentReadTxOpen > 0 { enrollmentReadTxOpen-- }
 enrollmentReadTxMu.Unlock()
}

// EnrollmentOpenReadTransactions reports open read-only driver transactions.
func EnrollmentOpenReadTransactions() int {
 enrollmentReadTxMu.Lock()
 defer enrollmentReadTxMu.Unlock()
 return enrollmentReadTxOpen
}
`)...)
			raw = append(raw, []byte(`
func enrollmentErrorSite() string {
 var pcs [64]uintptr;n:=runtime.Callers(2,pcs[:]);frames:=runtime.CallersFrames(pcs[:n]);var out []string
 for {f,more:=frames.Next();out=append(out,fmt.Sprintf("%s:%d",f.Function,f.Line));if !more{break}}
 return strings.Join(out," <- ")
}
`)...)
		default:
			// Count read-only driver transactions so the ownership test can prove
			// no read transaction is open when a writer starts.
			raw = bytes.Replace(raw, []byte("type tx struct {\n\tc *conn\n}"), []byte("type tx struct {\n\tc *conn\n\tenrollmentRead bool\n}"), 1)
			raw = bytes.Replace(raw, []byte("\tif err := r.exec(ctx, sql); err != nil {\n\t\treturn nil, err\n\t}\n\n\treturn r, nil\n}"), []byte("\tif err := r.exec(ctx, sql); err != nil {\n\t\treturn nil, err\n\t}\n\tif opts.ReadOnly {\n\t\tr.enrollmentRead = true\n\t\tenrollmentReadTxOpened()\n\t}\n\n\treturn r, nil\n}"), 1)
			raw = bytes.Replace(raw, []byte("// Commit implements driver.Tx.\nfunc (t *tx) Commit() (err error) {\n\treturn t.exec(context.Background(), \"commit\")\n}"), []byte("// Commit implements driver.Tx.\nfunc (t *tx) Commit() (err error) {\n\tif t.enrollmentRead {\n\t\tt.enrollmentRead = false\n\t\tenrollmentReadTxClosed()\n\t}\n\treturn t.exec(context.Background(), \"commit\")\n}"), 1)
			raw = bytes.Replace(raw, []byte("func (t *tx) Rollback() (err error) {\n\treturn t.exec(context.Background(), \"rollback\")\n}"), []byte("func (t *tx) Rollback() (err error) {\n\tif t.enrollmentRead {\n\t\tt.enrollmentRead = false\n\t\tenrollmentReadTxClosed()\n\t}\n\treturn t.exec(context.Background(), \"rollback\")\n}"), 1)
		}
		changes[path] = raw
	}
}

// The private overlay shares this owner through an existing common dependency.
// Borrowers never wrap or close inherited descriptors themselves.
func BarrierOwnerOverlay(t *testing.T, changes map[string][]byte) {
	t.Helper()
	const path = "internal/daemon/sqliteuri/uri.go"
	if _, exists := changes[path]; exists {
		t.Fatal("duplicate barrier owner overlay")
	}
	raw, err := os.ReadFile(cliartifact.RepositoryPath(path))
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte("import ("), []byte("import (\n enrollmentBarrierOS \"os\"\n enrollmentBarrierRuntime \"runtime\""), 1)
	raw = append(raw, []byte(`
// One retained owner per inherited descriptor, shared by all overlay packages.
var enrollmentBarrierFiles = func() [2]*enrollmentBarrierOS.File {
 var files [2]*enrollmentBarrierOS.File
 if enrollmentBarrierOS.Getenv("GO_WEFT_BOOT_MODE")!="" || enrollmentBarrierOS.Getenv("GO_WEFT_ENROLL_RACE_ROLE")!="" {
  files[0]=enrollmentBarrierOS.NewFile(3,"enrollment-ready")
  files[1]=enrollmentBarrierOS.NewFile(4,"enrollment-release")
 }
 return files
}()
func EnrollmentBarrierWrite(stage byte) {
 if enrollmentBarrierFiles[0]==nil{panic("barrier write without inherited pipe")}
 if n,err:=enrollmentBarrierFiles[0].Write([]byte{stage});err!=nil{panic(err)}else if n!=1{panic("short barrier write")}
}
func EnrollmentBarrierRead(expected byte) {
 if enrollmentBarrierFiles[1]==nil{panic("barrier read without inherited pipe")}
 var token [1]byte
 if n,err:=enrollmentBarrierFiles[1].Read(token[:]);err!=nil{panic(err)}else if n!=1||token[0]!=expected{panic("unexpected barrier release token")}
}
func EnrollmentBarrierGC(){enrollmentBarrierRuntime.GC()}
`)...)
	changes[path] = raw
	for name, source := range changes {
		count := bytes.Count(source, []byte(".NewFile("))
		if name == path {
			if count != 2 {
				t.Fatalf("inherited barrier owner constructors=%d want=2", count)
			}
		} else if count != 0 {
			t.Fatalf("inherited barrier wrapper outside sole owner: %s", name)
		}
	}
}
