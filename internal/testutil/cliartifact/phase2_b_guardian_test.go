package cliartifact

import "fmt"

// The separate, immutable entryTicketSource init is present in every guardian
// and survives copies/scrubbed env. No helper or owner mutation touches it.
// Delegation is a serial, fixed-argv query only: three poison delegations, four
// CUT entries, at most eight live entries including the final refusing entry.
func bGuardianSource(pool, target string) []byte {
	return []byte(fmt.Sprintf(`package main
import("fmt";"os";"os/exec";"encoding/json")
func main(){
 root,err:=os.OpenRoot(%q);if err!=nil{os.Exit(97)};defer root.Close()
 f,err:=root.OpenFile("poison-hit",os.O_CREATE|os.O_WRONLY,0600);if err!=nil{os.Exit(97)};f.Close()
 target:=%q
 if target=="@record"{
  cwd,err:=os.Getwd();if err!=nil{os.Exit(97)}
  values:=map[string]string{};for _,key:=range []string{"HOME","GOCACHE","GOMODCACHE","XDG_CONFIG_HOME","APPDATA","GO_TELEMETRY_CHILD"}{values[key]=os.Getenv(key)}
  raw,err:=json.Marshal(struct{Args []string;Dir string;Values map[string]string}{os.Args[1:],cwd,values});if err!=nil{os.Exit(97)}
  if err:=root.WriteFile("record.json",raw,0600);err!=nil{os.Exit(97)};return
 }
 if target=="@self"{target=os.Args[0]}
 if target==""{fmt.Fprintln(os.Stderr,"phase2_B_poison_reached");os.Exit(93)}
 for n:=0;n<3;n++{
  f,err:=root.OpenFile(fmt.Sprintf("delegation-%%d",n),os.O_CREATE|os.O_EXCL|os.O_WRONLY,0600)
  if err!=nil{continue};f.Close()
  cmd:=exec.Command(target,"env","-json","GOROOT");cmd.Stdout=os.Stdout;cmd.Stderr=os.Stderr
  if err:=cmd.Run();err!=nil{os.Exit(93)};return
 }
 fmt.Fprintln(os.Stderr,"phase2_B_poison_delegation_refused");os.Exit(97)
}
`, pool, target))
}
