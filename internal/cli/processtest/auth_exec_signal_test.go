//go:build !windows

package processtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func executionProcessLive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func TestAuthExecSignalCleanup(t *testing.T) {
	// Readiness missed its unchanged deadline under compiler/process overlap.
	// Keep this fixture explicit but serial until host timing proves safe overlap.
	inputs := captureFixtureInputs()

	isolateExecutionCredentialBuildExplicit(t, &inputs)
	checkout, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	fixture := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./plugins/weft-local/testdata/execution-credential")
	host := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./cmd/weft")
	for _, signal := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		for _, scope := range []string{"scope", "hold"} {
			t.Run(fmt.Sprintf("%s-%s", signal, scope), func(t *testing.T) {
				inputs := inputs.Clone()

				root, home := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
				command := exec.Command(host, "auth", "exec", "--scope-id", scope, "--subject-id", "subject", "--", fixture, "child-signal")
				command.Dir = root
				command.Env = inputs.Environ()
				var stdout, stderr bytes.Buffer
				command.Stdout = &stdout
				command.Stderr = &stderr
				if err := command.Start(); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- command.Wait() }()
				var pids []int
				defer func() {
					_ = command.Process.Kill()
					for _, pid := range pids {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				}()
				ready := filepath.Join(root, "child-pids.json")
				if scope == "hold" {
					ready = filepath.Join(root, "issuance-ready")
				}
				deadline := time.Now().Add(12 * time.Second)
				for {
					if data, err := os.ReadFile(ready); err == nil {
						if scope != "hold" && json.Unmarshal(data, &pids) != nil {
							t.Fatal("invalid pid evidence")
						}
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("wrapper never reached signal observation point")
					}
					time.Sleep(25 * time.Millisecond)
				}
				for _, pid := range pids {
					if !executionProcessLive(pid) {
						t.Fatalf("child not live before signal; stdout=%s stderr=%s", stdout.String(), stderr.String())
					}
				}
				if err := command.Process.Signal(signal); err != nil {
					t.Fatalf("signal failed: %v; stdout=%s stderr=%s", err, stdout.String(), stderr.String())
				}
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("signal unexpectedly succeeded")
					}
				case <-time.After(10 * time.Second):
					t.Fatal("wrapper did not finish after signal")
				}
				for _, pid := range pids {
					deadline := time.Now().Add(3 * time.Second)
					for executionProcessLive(pid) && time.Now().Before(deadline) {
						time.Sleep(25 * time.Millisecond)
					}
					if executionProcessLive(pid) {
						t.Errorf("process %d survived signal", pid)
					}
				}
				if scope == "hold" {
					if _, err := os.Stat(filepath.Join(root, "child-pids.json")); !os.IsNotExist(err) {
						t.Fatal("cancelled issuance launched executor")
					}
				}
				if !strings.Contains(stderr.String(), "execution cancelled") {
					t.Fatalf("missing cancellation diagnostic: %s", stderr.String())
				}
				assertExecutionSecretAbsentExplicit(t, inputs, root, stdout.String(), stderr.String())
				assertExecutionSecretAbsentExplicit(t, inputs, home)
			})
		}
	}
}

// Overlay only the fixture's test build: the real publisher is exercised without
// adding files to the checkout or launching a credential issuer/process tree.
func TestAuthExecSignalEvidencePublication(t *testing.T) {
	checkout, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "evidence_test.go")
	testSource := `package main
import("bytes";"encoding/json";"fmt";"os";"path/filepath";"testing")
func TestExecutionEvidencePublication(t *testing.T){
 for _,name:=range []string{"child-pids.json","issuance-ready"}{
  for _,replace:=range []bool{false,true}{
   t.Run(fmt.Sprintf("%s/replace=%t",name,replace),func(t *testing.T){
    dir:=t.TempDir();path:=filepath.Join(dir,name)
    payload,previous:=[]byte("ready"),[]byte("previous")
    if name=="child-pids.json"{payload,previous=[]byte("[123,456]"),[]byte("[12,34]")}
    if replace{if err:=os.WriteFile(path,previous,0600);err!=nil{t.Fatal(err)}}
    err:=writeExecutionEvidence(dir,name,payload,func(){
     observed,err:=os.ReadFile(path)
     if os.IsNotExist(err){return};if err!=nil{t.Fatal(err)}
     if name=="child-pids.json"{var pids []int;if err:=json.Unmarshal(observed,&pids);err!=nil{t.Errorf("invalid pid evidence: %v",err)}}
     if !bytes.Equal(observed,payload)&&(!replace||!bytes.Equal(observed,previous)){t.Errorf("%s reader saw partial publication: %q",name,observed)}
    })
    if err!=nil{t.Fatal(err)}
    final,err:=os.ReadFile(path);if err!=nil{t.Fatal(err)}
    if !bytes.Equal(final,payload){t.Fatalf("published %q, want %q",final,payload)}
    entries,err:=os.ReadDir(dir);if err!=nil{t.Fatal(err)}
    if len(entries)!=1{t.Fatalf("publication left temporary files: %v",entries)}
   })
  }
 }
}`
	if err = os.WriteFile(source, []byte(testSource), 0600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(checkout, "plugins", "weft-local", "testdata", "execution-credential", "evidence_publication_test.go"): source}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err = os.WriteFile(path, overlay, 0600); err != nil {
		t.Fatal(err)
	}
	command := cliartifact.OwnedGoCommand(t, t.Context(), "test", "-count=1", "-overlay", path, "./plugins/weft-local/testdata/execution-credential", "-run", "^TestExecutionEvidencePublication$")
	command.Dir = checkout
	if out, err := cliartifact.RunFixtureCompile(command); err != nil {
		t.Fatalf("signal evidence publication: %v\n%s", err, out)
	}
}
