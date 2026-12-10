//go:build unix

package enrollmenttest

import (
	"fmt"
	"strings"
)

func (c *ordinaryComposition) readOnlyFaults() {
	for _, site := range []struct{ file, anchor string }{
		{authorityPath + "store.go", "func openStore(ctx context.Context, cfg Config, administrative bool) (*Store, error) {"},
		{admissionPath + "db.go", "func (s *Store) open(ctx context.Context, create bool) (*sql.DB, error) {"},
	} {
		c.put(site.file, "read_only_writer", site.anchor, site.anchor+fmt.Sprintf("\nif %s { panic(\"healthy enrollment constructed writable authority plumbing\") }\n", c.guard(site.file, ReadOnly)))
	}
	for _, site := range []struct{ file, site, anchor string }{
		{admissionPath + "adhoc_config.go", "recorded_authority_root", `db, err := sql.Open("sqlite", sqliteuri.File(s.path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))`},
		{admissionPath + "adhoc_config.go", "adhoc_config_mode", `db, err = sql.Open("sqlite", sqliteuri.File(s.path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))`},
		{authorityPath + "enroll.go", "enrollment_reader", `db, err = sql.Open("sqlite", sqliteuri.File(cfg.Path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))`},
		{authorityPath + "issuer_context.go", "open_existing_issuer", `db, err := sql.Open("sqlite", sqliteuri.File(physical, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))`},
	} {
		c.put(site.file, site.site, site.anchor, replaceOpen(site.anchor, site.site))
	}
	for _, pkg := range []struct{ file, driver string }{
		{admissionPath + "adhoc_config.go", "enrollmentObservedAdmission"},
		{authorityPath + "issuer_context.go", "enrollmentObservedAuthority"},
	} {
		helper := fmt.Sprintf(readOnlyOverlaySource, c.guard(pkg.file, ReadOnly), pkg.driver,
			c.useImport(pkg.file, "database/sql/driver", "enrollmentDriver"),
			c.useImport(pkg.file, "modernc.org/sqlite", "enrollmentSQLite"),
			c.useImport(pkg.file, "strings", "enrollmentDSNStrings"))
		c.append(pkg.file, "read_only_observed_driver", helper)
	}
}

func replaceOpen(anchor, site string) string {
	return strings.Replace(anchor, "sql.Open(", fmt.Sprintf("enrollmentObservedOpen(%q, ", site), 1)
}

const readOnlyOverlaySource = `
func init() {
 if %[1]s { sql.Register("%[2]s", &enrollmentObservedDriver{Driver:&%[4]s.Driver{}}) }
}
type enrollmentObservedDriver struct { %[3]s.Driver }
// Forward SQLite's optional connection interfaces except the injected ExecContext.
type enrollmentObservedConnection interface {
 %[3]s.Conn
 %[3]s.ConnBeginTx
 %[3]s.ConnPrepareContext
 %[3]s.QueryerContext
 %[3]s.Pinger
 %[3]s.SessionResetter
 %[3]s.Validator
}
type enrollmentObservedGuard struct { enrollmentObservedConnection }
func (d *enrollmentObservedDriver) Open(dsn string)(%[3]s.Conn,error){
 c,e:=d.Driver.Open(dsn);if e!=nil{return nil,e};return &enrollmentObservedGuard{c.(enrollmentObservedConnection)},nil
}
func (c *enrollmentObservedGuard) ExecContext(ctx context.Context,q string,args []%[3]s.NamedValue)(%[3]s.Result,error){
 panic("healthy enrollment attempted SQL execution")
}
func enrollmentObservedOpen(site,driver,dsn string)(*sql.DB,error){
 if !(%[1]s) { return sql.Open(driver,dsn) }
 p:=os.Getenv("GO_WEFT_ENROLL_DSN_TRACE");if p=="" {panic("missing DSN recorder")}
 f,e:=os.OpenFile(p,os.O_CREATE|os.O_WRONLY|os.O_APPEND,0600);if e!=nil{panic(e)};if _,e=f.WriteString(site+" "+dsn+"\n");e!=nil{panic(e)};if e=f.Close();e!=nil{panic(e)}
 if !%[5]s.Contains(dsn,"mode=ro") || !%[5]s.Contains(dsn,"query_only(1)") || !%[5]s.Contains(dsn,"busy_timeout(0)"){panic("writable enrollment classification DSN")}
 if driver!="sqlite"{panic("unexpected enrollment SQL driver")}
 db,e:=sql.Open("%[2]s",dsn);if e!=nil{return nil,e}
 ctx:=context.Background()
 switch os.Getenv("GO_WEFT_ENROLL_SQL_EXEC_CONTROL") {
 case "db": _,e=db.ExecContext(ctx,"SELECT 1")
 case "conn": c,err:=db.Conn(ctx);if err!=nil{panic(err)};defer c.Close();_,e=c.ExecContext(ctx,"SELECT 1")
 case "tx": tx,err:=db.BeginTx(ctx,&sql.TxOptions{ReadOnly:true});if err!=nil{panic(err)};defer tx.Rollback();_,e=tx.ExecContext(ctx,"SELECT 1")
 }
 if e!=nil{panic(e)}
 return db,nil
}
`
