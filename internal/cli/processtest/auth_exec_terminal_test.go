//go:build darwin || linux

package processtest

import (
	"context"
	"os/exec"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

const authTerminalProgram = `sleep 30 & worker=$!; printf '%s %s\n' "$$" "$worker" > tty-child-pids; printf ready > tty-ready; IFS= read -r line; test ! -t 0 || exit 17; printf 'input:%s\n' "$line"; kill "$worker"; wait "$worker" 2>/dev/null; exit 0`

// Python is already required by the repository's runtime-isolation harness.
// Its standard library gives this test a real controlling terminal, without
// adding a Go dependency or changing terminal ownership in the implementation.
const authTerminalController = `
import os,pty,termios,fcntl,select,signal,sys,time
root,mode,program=sys.argv[1:4]
args=sys.argv[4:]
master,slave=pty.openpty()
original_flags=fcntl.fcntl(slave,fcntl.F_GETFL)
original_modes=termios.tcgetattr(slave)
pid=os.fork()
if pid==0:
    os.setsid()
    fcntl.ioctl(slave,termios.TIOCSCTTY,0)
    os.dup2(slave,0)
    os.dup2(slave,1)
    os.dup2(slave,2)
    os.close(master)
    if slave>2: os.close(slave)
    os.chdir(root)
    os.execve(program,[program]+args,os.environ)
output=bytearray()
finished=False
children=[]
def collect():
    readable,_,_=select.select([master],[],[],0.02)
    if readable:
        try: output.extend(os.read(master,65536))
        except OSError: pass
def until(predicate,message):
    deadline=time.monotonic()+8
    while not predicate():
        collect()
        if time.monotonic()>deadline: raise RuntimeError(message)
try:
    if mode != 'exit':
        until(lambda:os.path.exists(os.path.join(root,'tty-ready')),'child did not reach terminal read')
        with open(os.path.join(root,'tty-child-pids')) as f: children=[int(x) for x in f.read().split()]
        if (fcntl.fcntl(slave,fcntl.F_GETFL)^original_flags)&os.O_NONBLOCK: raise RuntimeError('wrapper changed borrowed terminal blocking mode while running')
        if mode in ('interrupt','terminate'):
            os.kill(pid,signal.SIGINT if mode=='interrupt' else signal.SIGTERM)
        else: os.write(master,b'child-input\n')
    if os.environ.get('WEFT_TEST_TERMINAL_MODE'):
        until(lambda:os.path.exists(os.path.join(root,'tty-returned')),'wrapper did not return and join terminal pump')
        if termios.tcgetattr(slave)!=original_modes: raise RuntimeError('wrapper changed terminal modes')
        os.write(master,b'wrapper-input\n')
    deadline=time.monotonic()+8
    while True:
        collect()
        observed,status=os.waitpid(pid,os.WNOHANG)
        if observed:
            finished=True
            expected=1 if not os.environ.get('WEFT_TEST_TERMINAL_MODE') and mode in ('interrupt','terminate') else 0
            if not os.WIFEXITED(status) or os.WEXITSTATUS(status)!=expected: raise RuntimeError('wrapper failed')
            break
        if time.monotonic()>deadline: raise RuntimeError('terminal input stopped the child or wrapper')
    collect()
    text=output.decode(errors='replace')
    if mode=='input' and 'input:child-input' not in text: raise RuntimeError('terminal bytes not delivered')
    if os.environ.get('WEFT_TEST_TERMINAL_MODE') and 'wrapper-input-restored' not in text: raise RuntimeError('terminal not restored')
    for child in children:
        deadline=time.monotonic()+3
        while True:
            try: os.kill(child,0)
            except ProcessLookupError: break
            if time.monotonic()>deadline: raise RuntimeError('child process survived completion or cancellation')
            time.sleep(0.02)
    print(text,end='')
except BaseException:
    sys.stderr.write(output.decode(errors='replace'))
    raise
finally:
    if not finished:
        for child in children[:1]:
            try: os.killpg(child,signal.SIGKILL)
            except ProcessLookupError: pass
        try: os.killpg(pid,signal.SIGKILL)
        except (ProcessLookupError,PermissionError):
            try: os.kill(pid,signal.SIGKILL)
            except ProcessLookupError: pass
        os.waitpid(pid,0)
    os.close(master)
    os.close(slave)
`

func TestAuthExecControllingTerminal(t *testing.T) {
	cliartifact.ParallelProcess(t)
	inputs := captureFixtureInputs()

	isolateExecutionCredentialBuildExplicit(t, &inputs)
	checkout, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	fixture := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./plugins/weft-local/testdata/execution-credential")
	host := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./cmd/weft")
	self, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"in-process", "built-host"} {
		for _, mode := range []string{"input", "exit", "interrupt", "terminate"} {
			t.Run(target+"/"+mode, func(t *testing.T) {
				inputs := inputs.Clone()

				root, home := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
				binary, args := self, []string{"-test.run=^TestAuthExecTerminalWrapper$"}
				inputs = fixtureEnvironment(inputs, "WEFT_TEST_TERMINAL_MODE", mode)
				if target == "built-host" {
					_ = func() error { inputs = inputs.WithEnv("WEFT_TEST_TERMINAL_MODE", nil); return nil }()
					program := authTerminalProgram
					if mode == "exit" {
						program = "exit 0"
					}
					binary, args = host, []string{"auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", "/bin/sh", "-c", program}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
				defer cancel()
				argv := append([]string{"-c", authTerminalController, root, mode, binary}, args...)
				command := cliartifact.InOriginalCLIDir(exec.CommandContext(ctx, "python3", argv...))
				command.Env = inputs.Environ()
				out, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("controlling-terminal regression: %v\n%s", err, out)
				}
				assertExecutionSecretAbsentExplicit(t, inputs, root, string(out))
				assertExecutionSecretAbsentExplicit(t, inputs, home)
			})
		}
	}
}
