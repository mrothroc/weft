//go:build unix

package enrollmenttest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func NaturalRecorder(t *testing.T, changes map[string][]byte, Root string, supplied ...Inputs) (func(int) []string, func()) {
	inputs := inputsOrCapture(supplied)
	t.Helper()
	if inputs.Getenv("GO_WEFT_ENROLL_NATURAL_RECORDER") != "1" {
		return func(int) []string { return nil }, func() {}
	}
	output := inputs.Getenv("GO_WEFT_ENROLL_NATURAL_OUTPUT")
	if !filepath.IsAbs(output) {
		t.Fatal("recorder requires absolute GO_WEFT_ENROLL_NATURAL_OUTPUT")
	}
	//nolint:gosec // G703: the opt-in recorder intentionally writes to the operator-selected absolute output directory.
	if err := os.MkdirAll(output, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(output, "natural-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("natural recorder evidence: %s", dir)
	NaturalOverlay(t, changes)
	return func(i int) []string {
		return []string{
			"GO_WEFT_NATURAL_EVENT_FILE=" + filepath.Join(dir, fmt.Sprintf("peer-%d.jsonl", i)),
			"GO_WEFT_NATURAL_ROLE=" + fmt.Sprintf("peer-%d", i),
			"GO_WEFT_NATURAL_SOURCE=" + filepath.Join(Root, ".weft", "daemon.db"),
		}
	}, func() { mergeEnrollmentNaturalEvents(t, dir) }
}

type enrollmentNaturalEvent struct {
	Mono                                     int64
	UTC                                      string
	PID                                      int
	Role                                     string
	Seq                                      uint64
	Span                                     uint64
	Edge, Event, Site, Source, Result, Error string
	Codes                                    []int
	Errnos                                   []uint64
	Kinds                                    []string
	Identities                               map[string]string
}

func mergeEnrollmentNaturalEvents(t *testing.T, dir string) {
	t.Helper()
	var all []enrollmentNaturalEvent
	var failures []string
	for i := 0; i < 2; i++ {
		name := filepath.Join(dir, fmt.Sprintf("peer-%d.jsonl", i))
		//nolint:gosec // G703: fixed child event names are read beneath the recorder's operator-selected output directory.
		file, err := os.Open(name)
		if err != nil {
			t.Error(err)
			continue
		}
		scan := bufio.NewScanner(file)
		scan.Buffer(make([]byte, 4096), 1024*1024)
		var seq uint64
		var mono int64
		pid := 0
		starts, ends := 0, 0
		spans := map[uint64]enrollmentNaturalEvent{}
		writers := map[string]enrollmentNaturalEvent{}
		for scan.Scan() {
			var e enrollmentNaturalEvent
			if err := json.Unmarshal(scan.Bytes(), &e); err != nil {
				failures = append(failures, name+": "+err.Error())
				continue
			}
			all = append(all, e)
			_, clockErr := time.Parse(time.RFC3339Nano, e.UTC)
			if e.Seq != seq+1 || e.Mono <= 0 || e.Mono < mono || clockErr != nil || e.PID <= 0 || e.Source == "" || e.Site == "" || e.Role != fmt.Sprintf("peer-%d", i) || (pid != 0 && e.PID != pid) {
				failures = append(failures, fmt.Sprintf("invalid clock/sequence/identity: %s seq=%d", name, e.Seq))
			}
			seq, mono, pid = e.Seq, e.Mono, e.PID
			if e.Edge == "after" && strings.HasPrefix(e.Event, "sql ") && e.Error == "" {
				fields := strings.SplitN(e.Event, " statement=", 2)
				if len(fields) != 2 {
					failures = append(failures, "missing SQL statement class")
				} else {
					connection := strings.SplitN(fields[0], " conn=", 2)
					if len(connection) != 2 {
						failures = append(failures, "missing SQL connection")
					} else {
						key := connection[1]
						switch fields[1] {
						case "BEGIN IMMEDIATE", "BEGIN EXCLUSIVE":
							if _, ok := writers[key]; ok {
								failures = append(failures, "overlapping W on one connection")
							}
							writers[key] = e
						case "COMMIT", "ROLLBACK":
							delete(writers, key)
						}
					}
				}
			}
			if e.Event == "process" {
				if e.Edge == "before" {
					starts++
					if seq != 1 {
						failures = append(failures, "late process start")
					}
				} else {
					ends++
				}
			}
			switch e.Edge {
			case "before":
				if _, ok := spans[e.Span]; ok {
					failures = append(failures, "duplicate span")
				}
				spans[e.Span] = e
			case "after":
				before, ok := spans[e.Span]
				if !ok || before.Event != e.Event || before.Site != e.Site {
					failures = append(failures, "unmatched span exit")
				}
				delete(spans, e.Span)
			default:
				failures = append(failures, "unknown event edge")
			}
		}
		if err := scan.Err(); err != nil {
			failures = append(failures, err.Error())
		}
		if err := file.Close(); err != nil {
			failures = append(failures, err.Error())
		}
		if len(writers) != 0 {
			failures = append(failures, fmt.Sprintf("unclosed successful writer intervals: %v", writers))
		}
		if seq == 0 || starts != 1 || ends != 1 || len(spans) != 0 {
			failures = append(failures, fmt.Sprintf("incomplete %s: events=%d starts=%d ends=%d open=%v", name, seq, starts, ends, spans))
		}
		if len(all) > 0 && all[len(all)-1].Event != "process" {
			failures = append(failures, "events after process end")
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Mono != all[j].Mono {
			return all[i].Mono < all[j].Mono
		}
		if all[i].PID != all[j].PID {
			return all[i].PID < all[j].PID
		}
		return all[i].Seq < all[j].Seq
	})
	//nolint:gosec // G703: the fixed timeline name is created exclusively beneath the recorder output directory.
	file, err := os.OpenFile(filepath.Join(dir, "timeline.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(file)
	for _, e := range all {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 {
		t.Fatalf("recorder evidence incomplete (raw files retained in %s): %s", dir, strings.Join(failures, "; "))
	}
}

func enrollmentNaturalSQLPhase(path string) string {
	if strings.Contains(path, "admissionstore") {
		return "initializer"
	}
	if strings.Contains(path, "sqliteguard") {
		return "WAL"
	}
	return "source"
}

func NaturalOverlay(t *testing.T, changes map[string][]byte) {
	t.Helper()
	naturalOverlay(t, changes, nil)
}

func naturalOverlay(t *testing.T, changes map[string][]byte, recipe *ordinaryComposition) {
	t.Helper()
	targets := map[string][]string{
		"internal/daemon/dispatch/admissionstore/adhoc_owner.go":     {"bootstrapAdhocAuthority", "prepareAdhocOwnerNamespace"},
		"internal/daemon/dispatch/admissionstore/adhoc_enroll.go":    {"bootstrapAdhocAuthorityHeld", "validateAdhocJournal"},
		"internal/daemon/dispatch/admissionstore/adhoc_config.go":    {"adhocConfigMode"},
		"internal/daemon/dispatch/admissionstore/adhoc_bootstrap.go": {"adhocBootstrapCandidate", "adhocJournalEmpty", "checkAdhocIdentity", "initializeAdhocAttached", "adhocEnrollmentError"},
		"internal/daemon/dispatch/admissionstore/store.go":           {"initialize"},
		"internal/daemon/dispatch/admissionstore/db.go":              {"open", "immediateOn", "ensureWAL"},
		"internal/daemon/adhoclease/source_preparation.go":           {"WithEnrollmentPreparation", "sourceFilesystemEffect", "withEnrollmentFilesystem", "sourceWitnessRecovery", "readEnrollmentResume"},
		"internal/daemon/adhoclease/origin_enrollment.go":            {"prepareIssuerEnrollment", "commitIssuerEnrollment"},
		"internal/daemon/adhoclease/store.go":                        {"withWriterConnection", "write"},
		"internal/daemon/adhoclease/enroll.go":                       {"WithEnrollmentReaderStatus", "ReadExistingEnrollment", "enrollmentEligibleQuery", "EnrollIssuer", "enrollIssuerPrepared", "enrollIssuerScoped"},
		"internal/daemon/adhoclease/enrollment_owner.go":             {"acquireEnrollmentOwner", "close", "WithEnrollmentOwnership", "CheckEnrollmentOwnership", "SyncEnrollmentOwnership"},
		"internal/daemon/adhoclease/enrollmentlock/lock_unix.go":     {"openRoot", "close", "check", "Provision", "CheckExisting", "openExisting", "CheckOwner", "Close", "BindJournal", "Sync", "acquire", "wait", "retire"},
		"internal/daemon/adhoclease/continuity_unix.go":              {"lockContinuityMode"},
		"internal/pathutil/root_file.go":                             {"openOrCreateRootFile"},
		"internal/sqliteguard/snapshot.go":                           {"WithSourceWAL", "withSourceModeEffect", "withSourceModeAttempt"},
	}
	for path, names := range targets {
		raw := recorderSource(t, changes, recipe, path)
		if recipe != nil && recipe.err != nil {
			return
		}
		fs := token.NewFileSet()
		file, err := parser.ParseFile(fs, path, raw, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		qualifier := "naturalTrace"
		if recipe != nil {
			for _, imported := range file.Imports {
				if imported.Path.Value != strconv.Quote(enrollmentScopeImport) {
					continue
				}
				qualifier = "sqliteuri"
				if imported.Name != nil {
					qualifier = imported.Name.Name
				}
				break
			}
		}
		if qualifier == "naturalTrace" {
			spec := &ast.ImportSpec{Name: ast.NewIdent(qualifier), Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(enrollmentScopeImport)}}
			file.Decls = append([]ast.Decl{&ast.GenDecl{Tok: token.IMPORT, Specs: []ast.Spec{spec}}}, file.Decls...)
		}
		for _, name := range names {
			var matches []*ast.FuncDecl
			for _, d := range file.Decls {
				if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == name && f.Body != nil {
					matches = append(matches, f)
				}
			}
			if len(matches) != 1 {
				if recipe != nil {
					original := recipe.files[path]
					recipe.err = recorderAnchorMismatch(original, name, fs, matches)
					return
				}
				t.Fatalf("expected unique recorder needle %s:%s, got %d", path, name, len(matches))
			}
			fn := matches[0]
			site := fmt.Sprintf("%s:%d:%s", path, fs.Position(fn.Pos()).Line, name)
			var unselected bytes.Buffer
			if recipe != nil {
				if err := format.Node(&unselected, fs, fn.Body); err != nil {
					t.Fatal(err)
				}
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var rendered bytes.Buffer
				_ = format.Node(&rendered, fs, call)
				original := rendered.String()
				replacement := ""
				callSite := strconv.Quote(fmt.Sprintf("%s:%d:%s", path, fs.Position(call.Pos()).Line, name))
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					var recv bytes.Buffer
					_ = format.Node(&recv, fs, sel.X)
					r := recv.String()
					var args []string
					for _, a := range call.Args {
						var b bytes.Buffer
						_ = format.Node(&b, fs, a)
						args = append(args, b.String())
					}
					if call.Ellipsis.IsValid() {
						args[len(args)-1] += "..."
					}
					switch {
					case sel.Sel.Name == "ExecContext":
						replacement = "naturalTrace.NaturalExec(" + callSite + ", " + strconv.Quote(enrollmentNaturalSQLPhase(path)) + ", " + r + ", " + strings.Join(args, ", ") + ")"
					case sel.Sel.Name == "Scan":
						replacement = "naturalTrace.NaturalError(" + callSite + ", \"probe/query.Scan\", func() error { return " + original + " })"
					case r == "unix" && sel.Sel.Name == "Flock":
						replacement = "naturalTrace.NaturalFlock(" + callSite + ", " + strings.Join(args, ", ") + ")"
					case r == "os" && sel.Sel.Name == "OpenFile":
						replacement = "naturalTrace.NaturalOpen(" + callSite + ", " + strings.Join(args, ", ") + ")"
					case sel.Sel.Name == "Mkdir" || r == "os" && sel.Sel.Name == "MkdirAll", sel.Sel.Name == "Link", sel.Sel.Name == "Close" && r != "o.lease" && r != "l", sel.Sel.Name == "Sync", sel.Sel.Name == "CheckMaintenanceWriter":
						replacement = "naturalTrace.NaturalError(" + callSite + ", " + strconv.Quote(r+"."+sel.Sel.Name) + ", func() error { return " + original + " })"
					}
				} else if id, ok := call.Fun.(*ast.Ident); ok {
					if id.Name == "fn" || id.Name == "check" {
						replacement = "naturalTrace.NaturalError(" + callSite + ", " + strconv.Quote("callback/"+id.Name) + ", func() error { return " + original + " })"
					}
					if path == "internal/pathutil/root_file.go" && id.Name == "open" {
						replacement = "naturalTrace.NaturalFile(" + callSite + ", operation, func() (*os.File,error) { return " + original + " })"
					}
				}
				if replacement != "" {
					e, err := parser.ParseExpr(strings.ReplaceAll(replacement, "naturalTrace.", qualifier+"."))
					if err != nil {
						t.Fatal(err)
					}
					*call = *e.(*ast.CallExpr)
					return false
				}
				return true
			})
			var body bytes.Buffer
			_ = format.Node(&body, fs, fn.Body)
			var signature bytes.Buffer
			var resultNames []string
			errResult := "nil"
			result := `"returned"`
			if fn.Type.Results != nil {
				var resultFields []string
				for _, field := range fn.Type.Results.List {
					var typ bytes.Buffer
					if err := format.Node(&typ, fs, field.Type); err != nil {
						t.Fatal(err)
					}
					var names []string
					for _, name := range field.Names {
						names = append(names, name.Name)
					}
					text := typ.String()
					if len(names) > 0 {
						text = strings.Join(names, ",") + " " + text
					}
					resultFields = append(resultFields, text)
				}
				signature.WriteString("(" + strings.Join(resultFields, ",") + ")")
				index := 0
				for _, field := range fn.Type.Results.List {
					count := len(field.Names)
					if count == 0 {
						count = 1
					}
					var typ bytes.Buffer
					_ = format.Node(&typ, fs, field.Type)
					for j := 0; j < count; j++ {
						r := fmt.Sprintf("naturalResult%d", index)
						index++
						resultNames = append(resultNames, r)
						if typ.String() == "error" {
							errResult = r
						}
						if typ.String() == "bool" {
							result = "naturalTrace.NaturalBool(" + r + ")"
						}
					}
				}
			}
			prefix := ""
			if name == "prepareIssuerEnrollment" {
				prefix = `ctx = naturalTrace.NaturalContext(ctx, "receipt");`
			}
			code := "{ " + prefix + " naturalDone := naturalTrace.NaturalBegin(" + strconv.Quote(site) + ", " + strconv.Quote(name) + "); "
			if len(resultNames) > 0 {
				code += strings.Join(resultNames, ",") + " := "
			}
			code += "func() " + signature.String() + " " + body.String() + "(); naturalDone(" + errResult + ", " + result + "); "
			if len(resultNames) > 0 {
				code += "return " + strings.Join(resultNames, ",")
			}
			code += " }"
			code = strings.ReplaceAll(code, "naturalTrace.", qualifier+".")
			if recipe != nil {
				code = "{ if " + qualifier + ".EnrollmentScenarioIs(" + strconv.Quote(string(NaturalRecord)) + ") " + code + "; " + unselected.String()[1:]
				source := recipe.files[path]
				source.edits = append(source.edits, anchorEdit{
					File: path, Fault: string(NaturalRecord), Anchor: name,
					Line:   source.origins[fs.Position(fn.Pos()).Line-1],
					Before: unselected.String(), After: code,
				})
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), "wrapper.go", "package p; func wrapper() "+code, 0)
			if err != nil {
				t.Fatalf("%s: %v", site, err)
			}
			fn.Body = parsed.Decls[0].(*ast.FuncDecl).Body
		}
		var output bytes.Buffer
		if err := format.Node(&output, fs, file); err != nil {
			t.Fatal(err)
		}
		changes[path] = output.Bytes()
	}
	if recipe != nil {
		addOrdinaryRecorderLifecycle(recipe, changes)
		return
	}
	// Lifecycle markers bracket the command stack, including typed error exits.
	for path, needle := range map[string]string{"internal/cli/adhoc_enroll_process_test.go": "\t\tExecute()", "internal/cli/command_exit.go": "\tos.Exit(code)"} {
		raw, err := os.ReadFile(cliartifact.RepositoryPath(path))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(raw, []byte(needle)) != 1 {
			t.Fatalf("missing unique lifecycle needle %s", path)
		}
		insert := "naturalTrace.NaturalEnd(code)\n" + needle
		if strings.HasSuffix(path, "_test.go") {
			insert = "naturalTrace.NaturalStart()\n" + needle + "\nnaturalTrace.NaturalEnd(0)"
		}
		raw = bytes.Replace(raw, []byte(needle), []byte(insert), 1)
		pkg := "package cli"
		if bytes.Count(raw, []byte(pkg)) != 1 {
			t.Fatal("ambiguous package")
		}
		raw = bytes.Replace(raw, []byte(pkg), []byte(pkg+"\nimport naturalTrace \"wefthq.dev/weft/internal/daemon/sqliteuri\""), 1)
		changes[path] = raw
	}
	path := "internal/daemon/sqliteuri/uri.go"
	raw, err := os.ReadFile(cliartifact.RepositoryPath(path))
	if err != nil {
		t.Fatal(err)
	}
	imports := `import (
 "context"
 "database/sql"
 "encoding/json"
 "fmt"
 "os"
 "sync"
 "syscall"
 "time"
 "golang.org/x/sys/unix"
)`
	if bytes.Count(raw, []byte("package sqliteuri")) != 1 {
		t.Fatal("missing sqliteuri package")
	}
	raw = bytes.Replace(raw, []byte("package sqliteuri"), []byte("package sqliteuri\n"+imports), 1)
	changes[path] = append(raw, []byte(enrollmentNaturalRecorderSource)...)
}

const enrollmentNaturalRecorderSource = `
var naturalState struct {
 sync.Mutex
 file *os.File
 seq, next uint64
 end func(error,string)
}
type naturalContextKey struct{}
func NaturalContext(ctx context.Context, phase string) context.Context {return context.WithValue(ctx,naturalContextKey{},phase)}
func NaturalBool(b bool) string {return fmt.Sprint(b)}
func naturalIdentity(path string) string {
 info,err:=os.Lstat(path);if os.IsNotExist(err){return "absent"};if err!=nil{panic(err)}
 stat,ok:=info.Sys().(*syscall.Stat_t);if !ok{panic("recorder file identity unavailable")}
 return fmt.Sprintf("dev=%d ino=%d mode=%s",stat.Dev,stat.Ino,info.Mode())
}
func naturalRecord(span uint64,edge,event,site,result string,err error) {
 var clock unix.Timespec
 if e:=unix.ClockGettime(unix.CLOCK_MONOTONIC,&clock);e!=nil{panic(e)}
 mono:=clock.Nano();if mono<=0{panic("recorder monotonic clock unavailable")}
 source:=os.Getenv("GO_WEFT_NATURAL_SOURCE")
 physical,e:=filepath.EvalSymlinks(filepath.Dir(filepath.Dir(source)));if e!=nil{panic(e)}
 if physical!=filepath.Dir(filepath.Dir(source)){panic("recorder source is not physical")}
 identities:=map[string]string{}
 for key,path:=range map[string]string{"parent":filepath.Dir(source),"owner":source+"-enrollment.lock","anchor":source+"-enrollment.lock.anchor","db":source} {identities[key]=naturalIdentity(path)}
 var codes []int;var errnos []uint64;var kinds []string
 var visit func(error);visit=func(e error){if e==nil{return};if c,ok:=e.(interface{Code()int});ok{codes=append(codes,c.Code())};if k,ok:=e.(interface{ErrorKind()string});ok{kinds=append(kinds,k.ErrorKind())};if n,ok:=e.(syscall.Errno);ok{errnos=append(errnos,uint64(n))};switch x:=e.(type){case interface{Unwrap()[]error}:for _,c:=range x.Unwrap(){visit(c)};case interface{Unwrap()error}:visit(x.Unwrap())}}
 visit(err);message:="";if err!=nil {message=err.Error()}
 naturalState.seq++
 record:=struct {Mono int64;UTC string;PID int;Role string;Seq,Span uint64;Edge,Event,Site,Source,Result,Error string;Codes []int;Errnos []uint64;Kinds []string;Identities map[string]string}{mono,time.Now().UTC().Format(time.RFC3339Nano),os.Getpid(),os.Getenv("GO_WEFT_NATURAL_ROLE"),naturalState.seq,span,edge,event,site,source,result,message,codes,errnos,kinds,identities}
 if e:=json.NewEncoder(naturalState.file).Encode(record);e!=nil{panic(e)}
}
func NaturalBegin(site,event string) func(error,string) {
 if os.Getenv("GO_WEFT_NATURAL_EVENT_FILE")=="" {return func(error,string){}}
 NaturalStart()
 naturalState.Lock()
 naturalState.next++;span:=naturalState.next
 naturalRecord(span,"before",event,site,"",nil);naturalState.Unlock()
 return func(e error,result string){naturalState.Lock();defer naturalState.Unlock();naturalRecord(span,"after",event,site,result,e)}
}
func NaturalStart(){
 if os.Getenv("GO_WEFT_NATURAL_EVENT_FILE")=="" {return}
 naturalState.Lock();defer naturalState.Unlock()
 if naturalState.file!=nil{return}
 f,e:=os.OpenFile(os.Getenv("GO_WEFT_NATURAL_EVENT_FILE"),os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND,0600);if e!=nil{panic(e)};naturalState.file=f
 naturalState.next++;span:=naturalState.next
 naturalRecord(span,"before","process","internal/cli/adhoc_enroll_process_test.go:Execute","",nil)
 naturalState.end=func(e error,result string){naturalState.Lock();defer naturalState.Unlock();naturalRecord(span,"after","process","internal/cli/adhoc_enroll_process_test.go:Execute",result,e)}
}
func NaturalEnd(code int){if naturalState.end!=nil {naturalState.end(nil,fmt.Sprintf("exit=%d",code));naturalState.end=nil;if e:=naturalState.file.Close();e!=nil{panic(e)}}}
func NaturalError(site,event string,fn func()error)error {done:=NaturalBegin(site,event);e:=fn();done(e,"returned");return e}
func NaturalFile(site,event string,fn func()(*os.File,error))(*os.File,error){done:=NaturalBegin(site,event);f,e:=fn();result:="nil";if f!=nil{info,err:=f.Stat();if err!=nil{panic(err)};stat,ok:=info.Sys().(*syscall.Stat_t);if !ok{panic("file identity unavailable")};result=fmt.Sprintf("fd=%d dev=%d ino=%d",f.Fd(),stat.Dev,stat.Ino)};done(e,result);return f,e}
func NaturalOpen(site,path string,flags int,perm os.FileMode)(*os.File,error){return NaturalFile(site,fmt.Sprintf("open flags=%d",flags),func()(*os.File,error){return os.OpenFile(path,flags,perm)})}
func NaturalFlock(site string,fd,operation int)error{
 var stat unix.Stat_t;if e:=unix.Fstat(fd,&stat);e!=nil{panic(e)}
 return NaturalError(site,fmt.Sprintf("flock fd=%d op=%d dev=%d ino=%d",fd,operation,stat.Dev,stat.Ino),func()error{return unix.Flock(fd,operation)})
}
func NaturalExec(site,phase string,q interface{ExecContext(context.Context,string,...any)(sql.Result,error)},ctx context.Context,statement string,args ...any)(sql.Result,error){
 if label,ok:=ctx.Value(naturalContextKey{}).(string);ok{phase=label}
 class:="other";upper:=strings.ToUpper(strings.TrimSpace(statement))
 for _,prefix:=range []string{"BEGIN IMMEDIATE","BEGIN EXCLUSIVE","BEGIN","COMMIT","ROLLBACK","PRAGMA JOURNAL_MODE","PRAGMA BUSY_TIMEOUT"} {if strings.HasPrefix(upper,prefix){class=prefix;break}}
 if strings.HasPrefix(upper,"INSERT INTO _DISPATCH_ADMISSION_META")&&strings.Contains(statement,"'adhoc_enrollment'"){class="INSERT receipt"}
 event:=fmt.Sprintf("sql phase=%s conn=%p statement=%s",phase,q,class)
 done:=NaturalBegin(site,event);result,e:=q.ExecContext(ctx,statement,args...)
 outcome:="returned";if e==nil{outcome="ok"};done(e,outcome);return result,e
}
`
