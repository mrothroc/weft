"""Linux-only test subprocess for the documented pre-registration adoption limit.

The supervisor lives before the checker census, owns and reaps the orphan, and
stays alive through final verification. Every artifact is under synthetic HOME.
"""
import ctypes
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import time


def wait_until(predicate, description, timeout=15):
    deadline = time.monotonic() + timeout
    while not predicate():
        if time.monotonic() >= deadline:
            raise RuntimeError("fixture deadline: " + description)
        time.sleep(0.005)


def command(subreaper_pid, control):
    command_pid = os.getpid()
    intermediate = os.fork()
    if intermediate == 0:
        if os.fork() != 0:
            os._exit(0)
        # Only the grandchild escapes the checker's owned process group.
        try:
            os.setsid()
            descriptor = os.open(os.devnull, os.O_RDWR)
            for stream in (0, 1, 2):
                os.dup2(descriptor, stream)
            if descriptor > 2:
                os.close(descriptor)
            Path(str(control) + ".orphan-pid").write_text(str(os.getpid()))
            wait_until(lambda: os.getppid() == subreaper_pid, "adoption by S")
            Path(str(control) + ".adopted").write_text(json.dumps({
                "pid": os.getpid(), "parent_pid": os.getppid(), "command_pid": command_pid}))
            # The existing Go fixture registers immediately, strictly AFTER adoption.
            binary = os.environ["ISOLATION_FIXTURE_BIN"]
            os.execve(binary, [binary, "-test.run=^TestOwnerFixture$"], dict(os.environ))
        except BaseException:
            os._exit(1)
    joined = {}

    def intermediate_exited():
        waited, status = os.waitpid(intermediate, os.WNOHANG)
        if waited == intermediate:
            joined["status"] = status
            return True
        return False

    wait_until(intermediate_exited, "join intermediate")
    if joined["status"] != 0:
        raise RuntimeError("intermediate fork failed")
    wait_until(Path(str(control) + ".ready").exists, "registered adopted owner")
    Path(str(control) + ".write").touch()
    wait_until(Path(str(control) + ".done").exists, "workspace write")


def reap_owner(control):
    Path(str(control) + ".stop").touch()
    pid_file = Path(str(control) + ".orphan-pid")
    if not pid_file.exists():
        return
    pid = int(pid_file.read_text())

    def reaped():
        try:
            waited, _ = os.waitpid(pid, os.WNOHANG)
            return waited == pid
        except ChildProcessError:
            # Not adopted yet: never signal an unproved child.
            return False

    for action in (None, signal.SIGTERM, signal.SIGKILL):
        if action is not None:
            # waitpid returning zero proves this is our still-unreaped child and
            # pins its PID against reuse. setsid made that child's group its own.
            waited, _ = os.waitpid(pid, os.WNOHANG)
            if waited == pid:
                return
            if pid <= 1 or os.getpgid(pid) != pid or pid == os.getpgrp():
                raise RuntimeError("orphan group is not owned")
            os.killpg(pid, action)
        try:
            wait_until(reaped, "reap adopted owner", timeout=5)
            return
        except RuntimeError:
            if action == signal.SIGKILL:
                raise


def subreaper(checker, control):
    libc = ctypes.CDLL(None, use_errno=True)
    libc.prctl.argtypes = [ctypes.c_int] + [ctypes.c_ulong] * 4
    libc.prctl.restype = ctypes.c_int
    if libc.prctl(36, 1, 0, 0, 0) != 0:  # PR_SET_CHILD_SUBREAPER
        raise OSError(ctypes.get_errno(), "PR_SET_CHILD_SUBREAPER")
    Path(str(control) + ".subreaper-ready").touch()
    checker_process = None

    def terminate(_signum, _frame):
        raise SystemExit("supervisor terminated")

    signal.signal(signal.SIGTERM, terminate)
    try:
        checker_process = subprocess.Popen(
            [*checker, sys.executable, "-B", str(Path(__file__).resolve()),
             "command", str(os.getpid())],
            start_new_session=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        stdout, stderr = checker_process.communicate(timeout=90)
        result = {"subreaper_pid": os.getpid(), "checker_rc": checker_process.returncode,
                  "stdout": stdout, "stderr": stderr}
    finally:
        if checker_process is not None and checker_process.poll() is None:
            if checker_process.pid <= 1 or os.getpgid(checker_process.pid) != checker_process.pid or checker_process.pid == os.getpgrp():
                raise RuntimeError("checker group is not owned")
            os.killpg(checker_process.pid, signal.SIGKILL)
            checker_process.communicate(timeout=10)
        reap_owner(control)
    print(json.dumps(result))


if __name__ == "__main__":
    if sys.platform != "linux":
        raise RuntimeError("this test fixture requires Linux subreapers")
    control_path = Path(os.environ["ISOLATION_CONTROL"])
    if sys.argv[1] == "subreaper":
        subreaper(sys.argv[2:], control_path)
    elif sys.argv[1] == "command":
        command(int(sys.argv[2]), control_path)
    else:
        raise RuntimeError("unknown test fixture role")
