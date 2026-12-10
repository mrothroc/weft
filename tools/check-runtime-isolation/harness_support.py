"""Test-only phase watchdogs and owned subprocess capture."""
import contextlib
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import traceback


def add_note(error, note):
    """Attach diagnostic text to an exception so it is printed with the failure.

    BaseException.add_note exists only from Python 3.11, and gate hosts run the
    macOS system Python (3.9). There the note is recorded in __notes__, as 3.11
    does, and a single-message exception carries it on its message so the
    printed failure includes it.
    """
    if hasattr(error, "add_note"):
        error.add_note(note)
        return
    error.__notes__ = [*getattr(error, "__notes__", []), note]
    if len(error.args) == 1 and isinstance(error.args[0], str):
        error.args = (f"{error.args[0]}\n{note}",)


def format_failure(error):
    """The failure as unittest prints it, including notes, on Python 3.9 and later."""
    return "".join(traceback.format_exception(type(error), error, error.__traceback__))


class CaseDeadlineExceeded(Exception):
    # Popen.wait may swallow OSError as an unavailable platform facility.
    pass


class ScratchDirectory:
    """A per-case scratch tree whose deletion is kept out of the case's deadline.

    cleanup() renames the tree into a trash directory beside it, which is one
    metadata update however large the tree is, and hands the trash to defer. The
    owner deletes deferred trash outside any per-case deadline: under host IO load,
    deleting a repository-copy HOME can take longer than the case it served.
    """

    def __init__(self, prefix, defer):
        self.name = tempfile.mkdtemp(prefix=prefix)
        self._defer = defer

    def cleanup(self):
        path = Path(self.name)
        if not path.exists():
            return
        trash = Path(tempfile.mkdtemp(prefix=".weft-harness-trash-", dir=path.parent))
        os.rename(path, trash / path.name)
        self._defer(trash)


def remove_deferred_trees(trees):
    """Delete deferred trash; return the failures instead of hiding them."""
    failures = []
    for trash in trees:
        try:
            shutil.rmtree(trash)
        except OSError as error:
            failures.append(error)
    return failures


def diagnostic_child(ready):
    """A hung child publishes readiness only after both diagnostic streams."""
    return [sys.executable, "-u", "-c",
            "import signal; from pathlib import Path; print('checker stdout'); "
            "import sys; print('probe JSON diagnostics', file=sys.stderr); "
            f"Path({str(ready)!r}).touch(); signal.pause()"]


@contextlib.contextmanager
def phase(name, seconds=90, on_timeout=None):
    """Suspend the parent's remaining budget; only this phase owns the clock.

    None delegates the watchdog to a bounded subprocess wait (including reap).
    Completion, never output, restores the saved remaining parent budget.
    """
    remaining = signal.getitimer(signal.ITIMER_REAL)
    signal.setitimer(signal.ITIMER_REAL, 0)
    def expired(signum, frame):
        if on_timeout:
            on_timeout()
        raise CaseDeadlineExceeded(name + " exceeded per-case deadline\n" +
                                   "".join(traceback.format_stack(frame)))
    previous = signal.signal(signal.SIGALRM, expired)
    try:
        if seconds is not None:
            signal.setitimer(signal.ITIMER_REAL, seconds)
        yield
    finally:
        signal.setitimer(signal.ITIMER_REAL, 0)
        signal.signal(signal.SIGALRM, previous)
        signal.setitimer(signal.ITIMER_REAL, *remaining)


def signal_started_group(process, signum):
    # An unreaped direct child pins its PID against reuse.
    if process.poll() is not None:
        return
    try:
        if process.pid <= 1 or os.getpgid(process.pid) != process.pid or process.pid == os.getpgrp():
            raise AssertionError("fixture process group is not owned")
        os.killpg(process.pid, signum)
    except ProcessLookupError:
        pass


def captured(arguments, environment, timeout=70, grace=5, cancel_signal=signal.SIGINT,
             diagnostics=None, ready=None, execution_seconds=None, on_timeout=None, cwd=None):
    # Files avoid unbounded pipe drain from inherited grandchild descriptors.
    with phase("capture orchestration", on_timeout=on_timeout), \
            tempfile.TemporaryFile(mode="w+") as stdout, tempfile.TemporaryFile(mode="w+") as stderr:
        process = subprocess.Popen(arguments, env=environment, cwd=cwd, start_new_session=True,
                                   stdout=stdout, stderr=stderr, text=True)
        failure = None
        try:
            with phase("child execution and reap", None):
                try:
                    if ready is not None:
                        with phase("child readiness", 15, on_timeout):
                            while not Path(ready).exists():
                                if process.poll() is not None:
                                    raise AssertionError("fixture exited before readiness")
                                time.sleep(0.005)
                    with phase("ready child", execution_seconds if ready is not None else None, on_timeout):
                        process.wait(timeout=timeout)
                finally:
                    if process.poll() is None:
                        signal_started_group(process, cancel_signal)
                        try:
                            process.wait(timeout=grace)
                        except subprocess.TimeoutExpired:
                            signal_started_group(process, signal.SIGKILL)
                            process.wait(timeout=5)
        except BaseException as error:
            failure = error
            raise
        finally:
            stdout.seek(0)
            stderr.seek(0)
            out, err = stdout.read(), stderr.read()
            if diagnostics is not None:
                diagnostics.append(f"COMMAND {arguments!r} rc={process.returncode}\nSTDOUT:\n{out}\nSTDERR:\n{err}")
            elif failure is not None:
                add_note(failure, f"COMMAND {arguments!r}\nSTDOUT:\n{out}\nSTDERR:\n{err}")
        return subprocess.CompletedProcess(arguments, process.returncode, out, err)
