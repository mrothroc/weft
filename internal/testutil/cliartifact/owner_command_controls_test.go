package cliartifact

// The temporary root calls the candidate's actual private helpers, not copies.
const r15ProcessProbe = `package processtest
import("os";"path/filepath";"testing";"wefthq.dev/weft/internal/testutil/cliartifact";"wefthq.dev/weft/internal/testutil/gotestenv")
func TestR15ActualGoHelpers(t *testing.T){
 dir:=t.TempDir(); poison:=filepath.Join(dir,"go"); marker:=filepath.Join(dir,"poison")
 if err:=os.WriteFile(poison,[]byte("#!/bin/sh\nprintf poison > '"+marker+"'\nexit 93\n"),0700);err!=nil{t.Fatal(err)}
 t.Setenv("PATH",dir+string(os.PathListSeparator)+os.Getenv("PATH"));t.Setenv("GO_WEFT_CLI_REAL_GO","")
 switch os.Getenv("GO_WEFT_R15_SCENARIO") {
 case "serial":isolateExecutionCredentialBuild(t)
 case "explicit":inputs:=captureFixtureInputs();isolateExecutionCredentialBuildExplicit(t,&inputs)
 case "publication":TestAuthExecSignalEvidencePublication(t)
 case "builder":inputs:=captureFixtureInputs();buildExecutionCredentialBinaryExplicit(t,inputs,cliartifact.RepositoryPath("."),"./plugins/weft-local/testdata/execution-credential")
 case "telemetry":home:=t.TempDir();t.Setenv("HOME",home);env:=gotestenv.NoTelemetry(t,os.Environ(),home,cliartifact.OwnedGoFactory(t));cmd:=cliartifact.OwnedGoCommand(t,nil,"env","GOTELEMETRY");cmd.Env=env;out,err:=cmd.Output();if err!=nil||string(out)!="off\n"{t.Fatalf("owned telemetry mode: %q %v",out,err)}
 default:t.Fatal("unlisted actual-helper scenario")
 }
 if _,err:=os.Stat(marker);!os.IsNotExist(err){t.Fatal("poison Go executed")}
}
`
