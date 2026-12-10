package cliartifact

// Dispatch reaches real placed helpers; process inputs are supplied before Start.
const bMergedOwnerProbe = `package processtest
import("encoding/json";"fmt";"io/fs";"os/exec";"sync/atomic";"os";"strings";"testing";"wefthq.dev/weft/internal/testutil/cliartifact";"wefthq.dev/weft/internal/testutil/gotestenv")
var r25Entered atomic.Bool
` + bR25OnceDeclaration + `
func R25ProbePoisonAfterOwnerInstall(t *testing.T){
 if err:=bR25Claim(&r25Entered);err!=nil{t.Fatal(err)}
 saved:=os.Getenv("PATH");old,present:=os.LookupEnv("GO_WEFT_CLI_REAL_GO")
 dir:=os.Getenv("GO_WEFT_P2_POISON_DIR")
 if err:=os.Setenv("PATH",dir+string(os.PathListSeparator)+saved);err!=nil{t.Fatal(err)}
 if err:=os.Unsetenv("GO_WEFT_CLI_REAL_GO");err!=nil{t.Fatal(err)}
 t.Cleanup(func(){_=os.Setenv("PATH",saved);if present{_=os.Setenv("GO_WEFT_CLI_REAL_GO",old)}else{_=os.Unsetenv("GO_WEFT_CLI_REAL_GO")}})
 before,_,_:=strings.Cut(saved,string(os.PathListSeparator));after,_,_:=strings.Cut(os.Getenv("PATH"),string(os.PathListSeparator))
 raw,_:=json.Marshal(map[string]any{"Name":"r25_poison_after_install","Before":before,"After":after,"BindingCleared":os.Getenv("GO_WEFT_CLI_REAL_GO")==""})
 t.Log("R25_ORDERING "+string(raw))
}
func r25OverlayProof(t *testing.T){
 if t.Failed(){return}
 expected:=map[string]string{};if err:=json.Unmarshal([]byte(os.Getenv("GO_WEFT_P2_R25_OVERLAY")),&expected);err!=nil{t.Fatal(err)}
 root,err:=os.OpenRoot(os.Getenv("TMPDIR"));if err!=nil{t.Fatal(err)};defer root.Close()
 count:=0
 err=fs.WalkDir(root.FS(),".",func(path string,entry fs.DirEntry,err error)error{
  if err!=nil{return err};if entry.IsDir()||!strings.HasSuffix(path,".verified.json"){return nil}
  raw,err:=root.ReadFile(path);if err!=nil{return err}
  var receipt struct{RecipeSHA string;Inputs struct{Overlay map[string]string};Recipe struct{Effective *struct{Overlay map[string]string}}}
  if err=json.Unmarshal(raw,&receipt);err!=nil{return err}
  if receipt.RecipeSHA==""||receipt.Recipe.Effective==nil{return fmt.Errorf("r25_refused: missing compile receipt")}
  for key,sha:=range expected{if receipt.Inputs.Overlay[key]!=sha||receipt.Recipe.Effective.Overlay[key]!=sha{return fmt.Errorf("r25_refused: lost inherited overlay %s",key)}}
  t.Logf("R25_OVERLAY_PROOF %s",raw);count++;return nil
 });if err!=nil{t.Fatal(err)};if count==0{t.Fatal("r25_refused: no child overlay receipt")}
}
func TestPhase2BActualOwnerHelpers(t *testing.T){
 scenario:=os.Getenv("GO_WEFT_P2_OWNER_CASE")
 owner:=scenario=="B001"||scenario=="B005"||scenario=="B008"||strings.HasPrefix(scenario,"r25_")
 if owner&&scenario!="r25_necessity"{R25ProbePoisonAfterOwnerInstall(t)}
 if owner&&!strings.HasPrefix(scenario,"r25_"){t.Cleanup(func(){r25OverlayProof(t)})}
 dir:=os.Getenv("GO_WEFT_P2_POISON_DIR");if dir==""{t.Fatal("missing admitted guardian")}
 first,_,_:=strings.Cut(os.Getenv("PATH"),string(os.PathListSeparator))
 if scenario!="r25_necessity"&&(first!=dir||os.Getenv("GO_WEFT_CLI_REAL_GO")!=""){t.Fatal("probe environment was not poisoned before Start")}
 t.Cleanup(func(){if _,err:=os.Stat(os.Getenv("GO_WEFT_P2_POISON_HIT"));err==nil{t.Log("phase2_B_poison_reached")}})
 switch scenario{
 case "r25_necessity","r25_poison":
  out,err:=exec.Command("go","env","GOROOT").CombinedOutput()
  if scenario=="r25_necessity"{
   if err!=nil||strings.TrimSpace(string(out))!=os.Getenv("GO_WEFT_P2_REAL_GOROOT"){t.Fatalf("r25 necessity: %q %v",out,err)}
   raw,_:=json.Marshal(map[string]string{"Name":"r25_necessity_shim","First":first,"GOROOT":strings.TrimSpace(string(out))});t.Log("R25_ORDERING "+string(raw))
  }else{t.Fatalf("r25 poisoned descriptor: %v %s",err,out)}
 case "merged_explicit":
  inputs:=captureFixtureInputs();isolateExecutionCredentialBuildExplicit(t,&inputs)
  if inputs.Getenv("HOME")==""{t.Fatal("owned HOME missing")}
  _=buildExecutionCredentialBinaryExplicit(t,inputs,cliartifact.RepositoryPath("."),"./plugins/weft-local/testdata/execution-credential")
 case "merged_telemetry":
  home:=t.TempDir();env:=gotestenv.NoTelemetry(t,append(os.Environ(),"HOME="+home),home,cliartifact.OwnedGoFactory(t))
  cmd:=cliartifact.OwnedGoCommand(t,t.Context(),"env","GOTELEMETRY");cmd.Env=env
  out,err:=cmd.Output();if err!=nil||string(out)!="off\n"{t.Fatalf("owned telemetry: %q %v",out,err)}
 case "merged_scrubbed":
  cmd:=cliartifact.OwnedGoCommand(t,t.Context(),"env","GOROOT")
  env:=[]string{};for _,v:=range os.Environ(){if !strings.HasPrefix(v,"GO_WEFT_"){env=append(env,v)}}
  cmd.Env=gotestenv.NoTelemetry(t,env,"")
  out,err:=cmd.Output();if err!=nil||strings.TrimSpace(string(out))!=os.Getenv("GO_WEFT_P2_REAL_GOROOT"){t.Fatalf("scrubbed real toolchain: %q %v",out,err)}
` + bFutureOwnerCases + `
 default:t.Fatal("inactive or unlisted helper case")
 }
 if _,err:=os.Stat(os.Getenv("GO_WEFT_P2_POISON_HIT"));!os.IsNotExist(err){t.Fatal("poison toolchain selected")}
}
`

// ACTIVE in step 4 after the real placements passed the byte checker. These
// dispatch cases call the real helpers; no helper declaration is copied/staged.
// Each ID is a separately reverted source site on the real placement. B010 and
// B031 share a builder invocation but need separate mutation runs/sentinels.
const bFutureOwnerCases = `
case "B001":TestAdhocEnrollConcurrentWALRecovery(t)
case "B005":_ = buildEnrollmentOverlay(t)
case "B008":_ = buildEnrollmentWALOverlay(t)
case "B010","B031":
 if os.Getenv("HOME")==""{t.Fatal("missing outer-owned HOME")}
 _=buildExecutionCredentialBinary(t,cliartifact.RepositoryPath("."),"./plugins/weft-local/testdata/execution-credential")
case "B013":_ = buildProcessDrainStdioHelperAt(t,cliartifact.RepositoryPath("."))
`

// The outer dispatcher and parsed inner probe must both activate a future case.
var bOwnerScenarios = []string{"merged_explicit", "merged_telemetry", "merged_scrubbed", "B001", "B005", "B008", "B010", "B013", "B031"}
