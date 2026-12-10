//go:build unix

package enrollmenttest

import (
	"bytes"
	"testing"
)

func walFDSources(t *testing.T, changes map[string][]byte, read func(string) []byte) {
	t.Helper()
	path := "internal/daemon/adhoclease/enrollment_owner.go"
	raw := read(path)
	needle := []byte("if !o.borrowed {")
	if bytes.Count(raw, needle) != 1 {
		t.Fatal("missing outer ownership close boundary")
	}
	raw = bytes.Replace(raw, needle, []byte("if !o.borrowed {enrollmentNoSourceFD(o.path)"), 1)
	if bytes.Count(raw, []byte("package adhoclease")) != 1 {
		t.Fatal("missing unique ownership package boundary")
	}
	raw = bytes.Replace(raw, []byte("package adhoclease"), []byte(`package adhoclease
import enrollmentFDOS "os"
import enrollmentFDSQL "database/sql"
import enrollmentFDFmt "fmt"
import enrollmentFDStrconv "strconv"
import enrollmentFDStrings "strings"
import enrollmentFDUnix "golang.org/x/sys/unix"
import enrollmentFDDriver "modernc.org/sqlite"
import enrollmentFDBarrier "wefthq.dev/weft/internal/daemon/sqliteuri"
`), 1)
	raw = append(raw, []byte(`
var enrollmentGuardConcurrentHold *enrollmentFDSQL.DB
func enrollmentGuardProbeRawOpen(path string) {
 raw,e:=enrollmentFDSQL.Open("sqlite", enrollmentFDBarrier.File(path,"mode=ro&_pragma=query_only(1)"))
 if e!=nil {panic(e)}
 var n int
 if e=raw.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&n);e!=nil {panic(e)}
 enrollmentGuardConcurrentHold=raw
}
func init() {
 if enrollmentFDOS.Getenv("GO_WEFT_GUARD_CONCURRENT")!="1" {return}
 enrollmentFDDriver.SetEnrollmentAuthorityHook(func(path string) {
  // Open on a NEW goroutine so the raw connection's own CallersFrames do not
  // include the authority open stack; a nested open would be tagged
  // live-authority by opener-site attribution.
  done:=make(chan struct{})
  go func(){enrollmentGuardProbeRawOpen(path);close(done)}()
  <-done
  enrollmentFDBarrier.EnrollmentBarrierWrite('A')
  enrollmentFDBarrier.EnrollmentBarrierRead(1)
 })
}
func enrollmentNoSourceFD(path string) {
 if !enrollmentFDBarrier.EnrollmentScenarioIs("wal_bootstrap") && !enrollmentFDBarrier.EnrollmentScenarioIs("wal_handoff") && !enrollmentFDBarrier.EnrollmentScenarioIs("wal_pre_database") {return}
 var source enrollmentFDUnix.Stat_t
 if err:=enrollmentFDUnix.Stat(path,&source);err!=nil {if enrollmentFDOS.IsNotExist(err){return};panic(err)}
 entries,err:=enrollmentFDOS.ReadDir("/dev/fd");if err!=nil{panic(err)}
 var lines []string
 for _,entry:=range entries {
  fd,err:=enrollmentFDStrconv.Atoi(entry.Name());if err!=nil{panic(err)}
  var current enrollmentFDUnix.Stat_t
  if err=enrollmentFDUnix.Fstat(fd,&current);err==enrollmentFDUnix.EBADF{continue}else if err!=nil{panic(err)}
  if current.Dev==source.Dev&&current.Ino==source.Ino {
   state,site,ok:=enrollmentFDDriver.EnrollmentSourceFDState(uint64(current.Dev),uint64(current.Ino),int32(fd))
   if !ok {panic(enrollmentFDFmt.Sprintf("source descriptor still open before outer owner release fd=%d ino=%d state=unknown site=unknown",fd,source.Ino))}
   if state=="live-other" {panic(enrollmentFDFmt.Sprintf("source descriptor still open before outer owner release fd=%d ino=%d state=live-other site=%s",fd,source.Ino,site))}
   lines=append(lines,enrollmentFDFmt.Sprintf("fd=%d state=%s",fd,state))
  }
 }
 if n:=enrollmentFDDriver.EnrollmentLiveOtherCount(uint64(source.Dev),uint64(source.Ino));n!=0 {
  panic(enrollmentFDFmt.Sprintf("live non-authority daemon.db driver connections=%d ino=%d",n,source.Ino))
 }
 if trace:=enrollmentFDOS.Getenv("GO_WEFT_ENROLL_COUNTER_TRACE");trace!="" {
  f,e:=enrollmentFDOS.OpenFile(trace,enrollmentFDOS.O_CREATE|enrollmentFDOS.O_APPEND|enrollmentFDOS.O_WRONLY,0600);if e!=nil{panic(e)}
  if _,e=enrollmentFDFmt.Fprintf(f,"guard ino=%d authority=%d seen=%d fds=%s\n",source.Ino,enrollmentFDDriver.EnrollmentAuthoritativeSourceCount(),enrollmentFDDriver.EnrollmentAuthoritativeSourceSeen(),enrollmentFDStrings.Join(lines,";"));e!=nil{panic(e)}
  if e=f.Close();e!=nil{panic(e)}
 }
}
`)...)
	changes[path] = raw
}
