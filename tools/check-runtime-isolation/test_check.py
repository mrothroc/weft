"""Subprocess controls for the production checker; every HOME is synthetic."""
import importlib.util
import contextlib
import io
import json
import os
import shutil
import signal
import stat
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import threading
import unittest
from harness_support import (
    CaseDeadlineExceeded, ScratchDirectory, captured, diagnostic_child, phase, remove_deferred_trees,
    signal_started_group,
)
from test_checker_launcher import checker_arguments

HERE = Path(__file__).resolve().parent
CHECKER = Path(os.environ.get("ISOLATION_CHECKER", HERE / "check.py"))
TARGET = "workspaces/" + "a" * 64 + "/" + "b" * 32


def wait_file(path):
    deadline = time.monotonic() + 15
    while not Path(path).exists():
        if time.monotonic() > deadline:
            raise AssertionError("fixture handshake timed out: " + str(path))
        time.sleep(0.005)


class DiagnosticResult(unittest.TextTestResult):
    def report_now(self, test, err):
        self.stream.writeln("\nIMMEDIATE FAILURE: " + test.id())
        self.stream.writeln(self._exc_info_to_string(err, test))
        parent = getattr(test, "test_case", test)
        for diagnostic in getattr(parent, "diagnostics", []):
            self.stream.writeln(diagnostic)
        self.stream.flush()
        if getattr(parent, "case_timed_out", False):
            self.stop()

    def addFailure(self, test, err):
        super().addFailure(test, err)
        self.report_now(test, err)

    def addError(self, test, err):
        super().addError(test, err)
        self.report_now(test, err)

    def addSubTest(self, test, subtest, err):
        super().addSubTest(test, subtest, err)
        if err is not None:
            self.report_now(subtest, err)


class BoundedCase(unittest.TestCase):
    case_seconds = 90

    def run(self, result=None):
        self.diagnostics = []
        self.case_timed_out = False
        self.deferred_trees = []
        try:
            return super().run(result)
        finally:
            # Outside every phase: the per-case deadline measures the case, not how
            # long the host takes to delete the trees the case used.
            failures = remove_deferred_trees(self.deferred_trees)
            if failures and result is not None:
                error = failures[0]
                result.addError(self, (type(error), error, error.__traceback__))

    def timed_out(self):
        self.case_timed_out = True

    def phase(self, name, seconds=None):
        return phase(self.id() + ": " + name,
                     self.case_seconds if seconds is None else seconds, self.timed_out)

    def _callSetUp(self):
        with self.phase("setup"):
            return super()._callSetUp()

    def _callTestMethod(self, method):
        with self.phase("orchestration"):
            return super()._callTestMethod(method)

    def _callTearDown(self):
        with self.phase("teardown"):
            return super()._callTearDown()

    def _callCleanup(self, function, /, *args, **kwargs):
        with self.phase("cleanup", 20):
            return super()._callCleanup(function, *args, **kwargs)

    def scratch_directory(self, prefix):
        """A scratch tree removed after the case, outside its deadline; see ScratchDirectory."""
        # run() owns the list; a caller driving setUp and doCleanups by hand deletes it.
        scratch = ScratchDirectory(prefix, self.__dict__.setdefault("deferred_trees", []).append)
        self.addCleanup(scratch.cleanup)
        return scratch

    def captured(self, arguments, environment, timeout=70, grace=5, cancel_signal=signal.SIGINT, ready=None):
        return captured(arguments, environment, timeout, grace, cancel_signal,
                        diagnostics=self.diagnostics, ready=ready,
                        execution_seconds=self.case_seconds, on_timeout=self.timed_out)


class WorkerKeychainTests(BoundedCase):
    def test_receipt_and_raw_command_status(self):
        with tempfile.TemporaryDirectory() as directory:
            result = Path(directory) / "status.json"
            child = r"""
import json, os, stat, sys
from pathlib import Path
p = Path(os.environ['GO_WEFT_TEST_WORKER_GUARD'])
assert stat.S_IMODE(p.stat().st_mode) == 0o600
assert stat.S_IMODE(p.parent.stat().st_mode) == 0o700
assert 'GO_WEFT_TEST_WORKER_GUARD_RESULT' not in os.environ
mode = sys.argv[1]
if mode == 'attempt':
    p.write_text(json.dumps(dict(diagnostic='worker_test_system_keychain_attempt',
                 pid=os.getpid(), operation='Set', service='weft-worker', account_class='probe')) + '\n')
elif mode == 'bad':
    p.write_text('{}\n')
elif mode == 'nested':
    p.write_text('[' * 12000 + ']' * 12000 + '\n')
elif mode == 'replaced':
    replacement = p.with_name('replacement')
    replacement.touch(mode=0o600)
    replacement.replace(p)
sys.exit(int(sys.argv[2]))
"""
            for mode, rc, guard, expected in (
                    ("clean", 0, 0, 0), ("clean", 7, 0, 7),
                    ("attempt", 0, 1, 1), ("attempt", 7, 1, 1), ("bad", 0, 2, 2),
                    ("nested", 0, 2, 2), ("replaced", 0, 2, 2)):
                with self.subTest(mode=mode, command_rc=rc):
                    run = subprocess.run(
                        [sys.executable, "-B", str(CHECKER), "--worker-keychain", "--",
                         sys.executable, "-B", "-c", child, mode, str(rc)],
                        env=dict(os.environ, GO_WEFT_TEST_WORKER_GUARD_RESULT=str(result)),
                        text=True, capture_output=True, timeout=10)
                    self.assertEqual(run.returncode, expected, run.stderr)
                    self.assertEqual(json.loads(result.read_text()),
                                     {"command_rc": rc, "keychain_guard_rc": guard})
                    if mode == "attempt":
                        self.assertIn("worker_test_system_keychain_attempt", run.stderr)
                        self.assertIn("operation=Set", run.stderr)
                        self.assertIn("account_class=probe", run.stderr)

    def test_inherited_make_jobserver_descriptors(self):
        reader, writer = os.pipe()
        try:
            run = subprocess.run(
                [sys.executable, "-B", str(CHECKER), "--worker-keychain", "--",
                 sys.executable, "-B", "-c", "import os,sys; [os.fstat(int(fd)) for fd in sys.argv[1:]]",
                 str(reader), str(writer)], pass_fds=(reader, writer),
                env=dict(os.environ, MAKEFLAGS=f"-j2 --jobserver-auth={reader},{writer}"),
                text=True, capture_output=True, timeout=10)
            self.assertEqual(run.returncode, 0, run.stderr)
        finally:
            os.close(reader)
            os.close(writer)


class IsolationTests(BoundedCase):
    @classmethod
    def setUpClass(cls):
        if CHECKER == HERE / "check.py":
            from cache_tests import CHECKER_SOURCE, fixture_probe, fixture_repository

            # Prepare the probe before starting fixtures with their own deadlines.
            repository, _ = fixture_repository()
            cls.evaluator_arguments = checker_arguments(repository / CHECKER_SOURCE, fixture_probe())

    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory(prefix="runtime-isolation-test-")
        self.addCleanup(self.scratch.cleanup)
        self.home = Path(self.scratch.name).resolve()
        self.runtime = self.home / ".weft" / "runtime"
        self.env = dict(os.environ, HOME=str(self.home), WEFT_RUNTIME_DIR="",
                        PYTHONDONTWRITEBYTECODE="1", WEFT_ISOLATION_DIAGNOSTICS="1")
        self.control = self.home / "control"
        self.owner = None
        self.target = TARGET
        self.kind = "workspace"
        self.deferred = False
        self.addCleanup(self.stop_owner)

    def fixture_env(self, once=False):
        return dict(self.env, ISOLATION_OWNER_FIXTURE="1", ISOLATION_TARGET=self.target, ISOLATION_KIND=self.kind,
                    ISOLATION_DEFER="1" if self.deferred else "",
                    ISOLATION_CONTROL=str(self.control), ISOLATION_ONCE="1" if once else "")

    def fixture_args(self):
        return [os.environ["ISOLATION_FIXTURE_BIN"], "-test.run=^TestOwnerFixture$"]

    def start_owner(self):
        self.owner = subprocess.Popen(self.fixture_args(), env=self.fixture_env(),
                                      start_new_session=True, stdout=subprocess.PIPE,
                                      stderr=subprocess.PIPE, text=True)
        wait_file(str(self.control) + ".ready")

    def stop_owner(self):
        if self.owner is not None:
            # Direct-child ownership does not depend on a readiness handshake.
            try:
                signal_started_group(self.owner, signal.SIGTERM)
                try:
                    self.owner.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    signal_started_group(self.owner, signal.SIGKILL)
            finally:
                out, err = self.owner.communicate(timeout=5)
                self.diagnostics.append(f"OWNER stdout={out!r} stderr={err!r}")
            return
        pidfile = self.home / "owned-pid"
        if pidfile.exists():
            # An orphan lacks the direct-child PID pin: require the recorded
            # identity and the Go fixture's guarded verification before signaling.
            pid = int(pidfile.read_text())
            ready = json.loads(Path(str(self.control) + ".ready").read_text())
            self.assertEqual(ready["pid"], pid)
            environment = dict(self.fixture_env(), ISOLATION_FIXTURE_SIGNAL=json.dumps(ready))
            result = self.captured(self.fixture_args(), environment, timeout=10)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def checker_command(self, *, real_entry_point=False):
        if real_entry_point or CHECKER != HERE / "check.py":
            return [sys.executable, "-u", "-B", str(CHECKER)]
        return self.evaluator_arguments

    def check(self, script, env=None, *, real_entry_point=False):
        return self.captured([*self.checker_command(real_entry_point=real_entry_point),
                              sys.executable, "-c", script], env or self.env)

    def write_during_command(self, rc=0):
        return ("from pathlib import Path; import time; "
                f"p=Path({str(self.control)!r}); "
                "Path(str(p)+'.write').touch(); "
                "deadline=time.monotonic()+15\n"
                "while not Path(str(p)+'.done').exists():\n"
                " if time.monotonic()>deadline: raise RuntimeError('write handshake')\n"
                " time.sleep(.005)\n"
                f"raise SystemExit({rc})")

    def test_foreign_live_workspace_is_excluded(self):
        self.start_owner()
        result = self.check(self.write_during_command())
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("excluded foreign run", result.stdout + result.stderr)
        self.assertIn(TARGET, result.stdout + result.stderr)

    def test_foreign_preserves_command_status(self):
        self.start_owner()
        result = self.check(self.write_during_command(7))
        self.assertEqual(result.returncode, 7, result.stdout + result.stderr)

    def live_child_script(self, scrub=False):
        # This child creates its own session; process-group inequality is no proof.
        environment = self.fixture_env()
        if scrub:
            environment = {k: v for k, v in environment.items()
                           if k.startswith("ISOLATION_") or k in ("HOME", "WEFT_RUNTIME_DIR", "GOCACHE", "GOMODCACHE")}
        script = ("import subprocess,os,time; from pathlib import Path\n"
                  f"p=subprocess.Popen({self.fixture_args()!r}, env={environment!r}, "
                  "start_new_session=True,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)\n"
                  f"Path({str(self.home / 'owned-pid')!r}).write_text(str(p.pid))\n"
                  f"ready=Path({str(self.control)+'.ready'!r}); deadline=time.monotonic()+15\n"
                  "while not ready.exists():\n"
                  " if time.monotonic()>deadline: raise RuntimeError('owner readiness')\n"
                  " time.sleep(.005)\n")
        return script

    def test_command_created_live_owner_is_detected(self):
        result = self.check(self.live_child_script())
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(TARGET, result.stderr)
        self.assertNotIn("excluded foreign run", result.stdout + result.stderr)

    def test_env_scrubbed_command_owner_is_detected(self):
        result = self.check(self.live_child_script(scrub=True))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(TARGET, result.stderr)

    def test_foreign_creates_allocation_during_command(self):
        self.deferred = True
        self.start_owner()
        result = self.check(self.write_during_command())
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("excluded foreign run", result.stderr)

    def test_foreign_removes_allocation_and_registration(self):
        self.start_owner()
        script = self.write_during_command().replace("raise SystemExit(0)", "")
        script += (f"Path({str(self.control)+'.remove'!r}).touch()\n"
                   f"while not Path({str(self.control)+'.removed'!r}).exists():\n"
                   " if time.monotonic()>deadline: raise RuntimeError('remove handshake')\n"
                   " time.sleep(.005)\n")
        result = self.check(script)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_foreign_lock_and_anchor_are_excluded(self):
        self.kind = "effect-lock"
        self.target = "adhoc-effect-locks/" + "c" * 64 + ".lock"
        self.deferred = True
        self.start_owner()
        result = self.check(self.write_during_command())
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(self.target, result.stderr)

    def test_dead_owner_retained_lock_change_is_checked(self):
        """Finished owners retain their lock pair and record, without exclusions."""
        self.kind = "effect-lock"
        self.target = "adhoc-effect-locks/" + "c" * 64 + ".lock"
        self.start_owner()
        Path(str(self.control) + ".stop").touch()
        stdout, stderr = self.owner.communicate(timeout=10)
        self.assertEqual(self.owner.returncode, 0, stdout + stderr)
        # communicate has reaped the owner before even the unchanged control.
        lock = self.runtime / self.target
        anchor = Path(str(lock) + ".anchor")
        registrations = list((self.runtime / "run-owners").glob("*.json"))
        self.assertEqual(len(registrations), 1)
        self.assertEqual(json.loads(registrations[0].read_text())["owner"]["pid"], self.owner.pid)
        self.assertTrue(lock.is_file())
        self.assertTrue(anchor.is_file())
        self.assertTrue(os.path.samefile(lock, anchor))
        result = self.check("pass")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("excluded foreign run", result.stdout + result.stderr)
        for entry, path in (("lock", lock), ("anchor", anchor)):
            with self.subTest(entry=entry):
                result = self.check(f"from pathlib import Path; Path({str(path)!r}).write_text({'changed-' + entry!r})")
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn(str(path), result.stderr)
                self.assertNotIn("excluded foreign run", result.stdout + result.stderr)

    def test_foreign_allocation_does_not_hide_sibling(self):
        self.deferred = True
        self.start_owner()
        sibling = self.runtime / (TARGET[:-32] + "d" * 32) / "leak"
        script = self.write_during_command().replace("raise SystemExit(0)", "")
        script += f"p=Path({str(sibling)!r}); p.parent.mkdir(parents=True); p.write_text('leak')"
        result = self.check(script)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(str(sibling), result.stderr)

    def test_owner_dying_before_final_verification_is_not_excluded(self):
        self.start_owner()
        script = self.write_during_command().replace("raise SystemExit(0)", "")
        def join_owner():
            wait_file(str(self.control) + ".stop")
            self.owner.wait(timeout=10)
            Path(str(self.control) + ".joined").touch()
        joiner = threading.Thread(target=join_owner)
        joiner.start()
        script += (f"Path({str(self.control)+'.stop'!r}).touch()\n"
                   f"while not Path({str(self.control)+'.joined'!r}).exists():\n"
                   " if time.monotonic()>deadline: raise RuntimeError('join handshake')\n"
                   " time.sleep(.005)\n")
        result = self.check(script)
        joiner.join(timeout=10)
        self.assertIn(result.returncode, (1, 2), result.stdout + result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)

    def test_command_created_exited_owner_is_detected(self):
        script = f"import subprocess; subprocess.run({self.fixture_args()!r}, env={self.fixture_env(True)!r}, check=True)"
        result = self.check(script)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(TARGET, result.stderr)

    def later_started_external_owner(self, rc=0):
        started = self.home / "command-started"
        def launch_external_owner():
            wait_file(started)
            self.start_owner()
        launcher = threading.Thread(target=launch_external_owner)
        launcher.start()
        script = (f"from pathlib import Path; import time; Path({str(started)!r}).touch()\n"
                  f"ready=Path({str(self.control)+'.ready'!r}); deadline=time.monotonic()+15\n"
                  "while not ready.exists():\n"
                  " if time.monotonic()>deadline: raise RuntimeError('late owner readiness')\n"
                  " time.sleep(.005)\n")
        script += f"raise SystemExit({rc})\n"
        result = self.check(script)
        launcher.join(timeout=10)
        self.assertEqual(result.returncode, rc, result.stdout + result.stderr)
        self.assertIn(self.target, result.stderr)
        self.assertIn("arm=B", result.stderr)

    def test_later_started_external_owner_under_precommand_parent_is_excluded(self):
        self.later_started_external_owner()

    def test_later_started_external_lock_preserves_command_status(self):
        self.kind = "effect-lock"
        self.target = "adhoc-effect-locks/" + "c" * 64 + ".lock"
        self.later_started_external_owner(7)

    def parent_arm_case(self, case):
        # Deterministic helper evidence isolates each conjunct. Real subprocess
        # controls separately connect kernel capture, record writing and evaluation.
        spec = importlib.util.spec_from_file_location("checker", CHECKER)
        checker = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(checker)
        target = self.runtime / TARGET
        target.mkdir(parents=True, mode=0o700)
        directory = self.runtime / "run-owners"
        directory.mkdir(mode=0o700)
        registration = directory / ("c" * 32 + ".json")
        registration.touch(mode=0o600)
        snap = checker.snapshot(self.runtime)
        birth = "2000-01-01T00:00:00.000000000Z"
        parent_pid = 1 if case == "pid1" else 1001
        record = {"version": 2, "id": "c" * 32,
                  "owner": {"pid": 1002, "birth": birth, "exe": "/fixture"},
                  "parent_pid": parent_pid,
                  "parent": {"pid": parent_pid, "birth": birth, "exe": "/parent"},
                  "targets": [{"kind": "workspace", "path": TARGET,
                               "device": snap[TARGET][4], "inode": snap[TARGET][5]}]}
        view = {"record": record, "path": "run-owners/" + registration.name,
                "file": {"device": snap["run-owners/" + registration.name][4],
                         "inode": snap["run-owners/" + registration.name][5]},
                "verified": True, "parent_verified": case not in ("dead", "recycled"),
                "current_parent_pid": 9999 if case == "reparented" else parent_pid}
        census = [] if case == "absent" else [{"pid": parent_pid, "birth": birth}]
        if case == "unavailable":
            record.pop("parent")
        from unittest.mock import patch
        stderr = io.StringIO()
        unavailable = {"protocol_version": 1, "name": "weft-local", "available": False,
                       "reason": "runtime-binary-absent", "max_aggregate_bytes": 1}
        with patch.object(checker, "probe_call", side_effect=[unavailable, {"census": census}, {"records": [view]}]), \
                contextlib.redirect_stderr(stderr), contextlib.redirect_stdout(io.StringIO()):
            rc = checker.evaluate([sys.executable, "-c", f"from pathlib import Path; Path({str(target / 'leak')!r}).touch()"],
                                  self.home / ".weft", "unused-probe")
        self.assertEqual(rc, 0 if case == "positive" else 1, stderr.getvalue())
        if case != "positive":
            self.assertIn(TARGET, stderr.getvalue())
            self.assertNotIn("excluded foreign run", stderr.getvalue())
        else:
            self.assertIn("excluded foreign run", stderr.getvalue())
            self.assertIn("arm=B", stderr.getvalue())

    def test_parent_absent_from_census_is_checked(self):
        self.parent_arm_case("absent")

    def test_dead_parent_is_checked(self):
        self.parent_arm_case("dead")

    def test_recycled_parent_is_checked(self):
        self.parent_arm_case("recycled")

    def test_parent_pid1_is_checked(self):
        self.parent_arm_case("pid1")

    def test_reparented_owner_is_checked(self):
        self.parent_arm_case("reparented")

    def test_later_owner_parent_arm_is_excluded(self):
        self.parent_arm_case("positive")

    def test_unavailable_parent_evidence_is_checked(self):
        self.parent_arm_case("unavailable")

    def test_known_limit_subreaper_adoption_before_registration_is_excluded_portable(self):
        """Pin README 'Reach and verification': post-adoption facts falsely qualify B.

        The owner is absent from the census; S is present, live, exact and not
        PID 1. Recorded and current PPID both equal S despite earlier ancestry.
        """
        self.parent_arm_case("positive")

    @unittest.skipUnless(sys.platform == "linux",
                         "requires Linux PR_SET_CHILD_SUBREAPER; Darwin has no non-PID-1 subreaper adoption")
    def test_known_limit_subreaper_adoption_before_registration_is_excluded(self):
        """Pin the accepted false negative in README 'Reach and verification'.

        A real pre-command subreaper adopts the command's double-forked owner
        before registration, so current behaviour excludes its workspace.
        """
        try:
            supervisor = self.captured(
                [sys.executable, "-B", str(HERE / "subreaper_fixture.py"), "subreaper",
                 *self.checker_command()],
                dict(self.fixture_env(), ISOLATION_FIXTURE_BIN=os.environ["ISOLATION_FIXTURE_BIN"]),
                timeout=60, grace=20, cancel_signal=signal.SIGTERM)
        finally:
            ready = Path(str(self.control) + ".ready")
            if ready.exists():
                # Also clean up a registered orphan if its supervisor failed.
                (self.home / "owned-pid").write_text(str(json.loads(ready.read_text())["pid"]))
                self.stop_owner()
        stdout, stderr = supervisor.stdout, supervisor.stderr
        self.assertEqual(supervisor.returncode, 0, stdout + stderr)
        result = json.loads(stdout)
        self.assertTrue(Path(str(self.control) + ".subreaper-ready").exists())
        self.assertGreater(result["subreaper_pid"], 1)
        self.assertEqual(result["checker_rc"], 0, result["stdout"] + result["stderr"])
        self.assertIn("arm=B", result["stderr"])
        self.assertIn(TARGET, result["stderr"])
        self.assertIn(f"parent_pid={result['subreaper_pid']}", result["stderr"])
        adopted = json.loads(Path(str(self.control) + ".adopted").read_text())
        registration = next((self.runtime / "run-owners").glob("*.json"))
        record = json.loads(registration.read_text())
        self.assertNotEqual(adopted["pid"], adopted["command_pid"])
        self.assertEqual(adopted["parent_pid"], result["subreaper_pid"])
        self.assertEqual(record["owner"]["pid"], adopted["pid"])
        self.assertEqual(record["parent_pid"], result["subreaper_pid"])
        self.assertEqual(record["parent"]["pid"], result["subreaper_pid"])

    def test_directly_wrapped_owner_is_checked(self):
        """Pin README 'Reach and verification': rule B cannot admit a direct child.

        The census contains the checker, and an owner the checker wraps directly
        records the checker as its parent. The checker reaps that command before
        the final verify, so the owner is never live there and its write is checked.
        """
        Path(str(self.control) + ".write").touch()
        record = {}

        def stop_after_write():
            # Read the registration while the owner is still live, then let it exit.
            wait_file(str(self.control) + ".done")
            registration = next((self.runtime / "run-owners").glob("*.json"))
            record.update(json.loads(registration.read_text()))
            Path(str(self.control) + ".stop").touch()

        stopper = threading.Thread(target=stop_after_write)
        stopper.start()
        try:
            result = self.captured([*self.checker_command(), *self.fixture_args()], self.fixture_env(), timeout=60)
        finally:
            stopper.join(timeout=30)
        output = result.stdout + result.stderr
        self.assertEqual(record.get("version"), 2, output)
        # The checker is the only interpreter between the harness and the owner.
        self.assertTrue(Path(record["parent"]["exe"]).name.lower().startswith("python"), record)
        self.assertEqual(record["parent_pid"], record["parent"]["pid"], record)
        self.assertEqual(result.returncode, 1, output)
        self.assertIn(TARGET, output)
        self.assertNotIn("excluded foreign run", output)

    # A test child resolves its project root by walking up from its resolved
    # working directory, so a marked ancestor of TMPDIR receives an unobserved store.
    STORE_FROM_TEMP = ("import sqlite3, tempfile; from pathlib import Path; "
                       "t = Path(tempfile.gettempdir()).resolve(); "
                       "root = next(p for p in [t, *t.parents] if (p / '.weft').exists() or (p / '.git').exists()); "
                       "(root / '.weft').mkdir(exist_ok=True); "
                       "c = sqlite3.connect(root / '.weft' / 'sdlc.db'); c.execute('create table t(x)'); c.commit()")

    def temp_check(self, temp, script):
        Path(temp).mkdir(parents=True, exist_ok=True)
        return self.captured([*self.checker_command(real_entry_point=True), sys.executable, "-c", script],
                             dict(self.env, TMPDIR=str(temp)))

    def assert_marked_refusal(self, result, ancestor, marker):
        output = result.stdout + result.stderr
        self.assertEqual(result.returncode, 2, output)
        self.assertIn("reason=marked-temp-ancestor", result.stderr)
        self.assertIn(f"ancestor={os.path.realpath(ancestor)} marker={marker}", result.stderr)
        self.assertNotIn("weft home isolation OK", output)
        self.assertFalse((Path(ancestor) / ".weft" / "sdlc.db").exists(), output)

    def test_temp_under_weft_marked_ancestor_is_refused(self):
        outer = self.home / "outer"
        (outer / ".weft").mkdir(parents=True)
        result = self.temp_check(outer / "t", self.STORE_FROM_TEMP)
        self.assert_marked_refusal(result, outer, ".weft")

    def test_temp_under_git_marked_ancestor_is_refused(self):
        outer = self.home / "outer"
        (outer / ".git").mkdir(parents=True)
        result = self.temp_check(outer / "t", self.STORE_FROM_TEMP)
        self.assert_marked_refusal(result, outer, ".git")

    def test_symlinked_temp_is_checked_at_its_real_path(self):
        outer = self.home / "outer"
        (outer / ".weft").mkdir(parents=True)
        (outer / "t").mkdir()
        (self.home / "clean").mkdir()
        link = self.home / "clean" / "t"
        link.symlink_to(outer / "t")
        result = self.temp_check(link, self.STORE_FROM_TEMP)
        self.assert_marked_refusal(result, outer, ".weft")

    def test_unmarked_temp_is_checked(self):
        result = self.temp_check(self.home / "clean" / "t", "pass")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("weft home isolation OK", result.stdout)
        self.assertNotIn("marked-temp-ancestor", result.stderr)

    def test_temp_under_observed_home_markers_is_checked(self):
        # HOME/.weft is the observed scope; a .git there makes a child write
        # HOME/.weft, which is observed too. Neither marker refuses.
        (self.home / ".weft").mkdir(exist_ok=True)
        (self.home / ".git").mkdir()
        result = self.temp_check(self.home / "t", "pass")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("marked-temp-ancestor", result.stderr)

    def test_unverifiable_owner_is_not_excluded(self):
        self.start_owner()
        registration = next((self.runtime / "run-owners").glob("*.json"))
        record = json.loads(registration.read_text())
        record["owner"]["birth"] = "2000-01-01T00:00:00.000000000Z"
        registration.write_text(json.dumps(record))
        result = self.check(self.write_during_command())
        self.assertIn(result.returncode, (1, 2), result.stdout + result.stderr)
        self.assertNotIn("excluded foreign run", result.stdout + result.stderr)

    def test_owner_metadata_cannot_target_workers(self):
        self.start_owner()
        registration = next((self.runtime / "run-owners").glob("*.json"))
        record = json.loads(registration.read_text())
        record["targets"][0]["path"] = "workers/secret"
        registration.write_text(json.dumps(record))
        result = self.check("pass")
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)

    def test_foreign_does_not_hide_shared_directory_chmod(self):
        self.start_owner()
        shared = (self.runtime / TARGET).parent
        script = self.write_during_command().replace("raise SystemExit(0)", "")
        script += f"Path({str(shared)!r}).chmod(0o750)"
        result = self.check(script)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(str(shared), result.stderr)

    def test_replaced_foreign_target_is_not_excluded(self):
        self.start_owner()
        target = self.runtime / TARGET
        script = (f"from pathlib import Path; p=Path({str(target)!r}); "
                  "p.rename(str(p)+'.original'); p.mkdir(mode=0o700); (p/'leak').touch()")
        result = self.check(script)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(str(target), result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)

    def test_nonempty_runtime_override_refuses_before_command(self):
        marker = self.home / "command-ran"
        environment = dict(self.env, WEFT_RUNTIME_DIR=str(self.home / "override"))
        result = self.check(f"from pathlib import Path; Path({str(marker)!r}).touch()",
                            env=environment, real_entry_point=True)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("WEFT_RUNTIME_DIR", result.stderr)
        self.assertFalse(marker.exists())

    def test_orphan_pending_unchanged_preserves_command_status(self):
        directory = self.runtime / "run-owners"
        directory.mkdir(parents=True, mode=0o700)
        pending = directory / (".pending-" + "c" * 32)
        pending.write_bytes(b"incomplete publication, not JSON")
        result = self.check("raise SystemExit(7)")
        self.assertEqual(result.returncode, 7, result.stdout + result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)

    def test_pending_created_during_command_is_checked(self):
        directory = self.runtime / "run-owners"
        directory.mkdir(parents=True, mode=0o700)
        pending = directory / (".pending-" + "c" * 32)
        result = self.check(f"from pathlib import Path; Path({str(pending)!r}).write_text('partial')")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(str(pending), result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)

    def test_foreign_pending_never_grants_exclusion(self):
        self.start_owner()
        registration = next((self.runtime / "run-owners").glob("*.json"))
        registration.rename(registration.with_name(".pending-" + registration.stem))
        result = self.check(self.write_during_command())
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(TARGET, result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)

    def test_stale_owner_with_gone_target_does_not_hide_recreation(self):
        self.start_owner()
        target = self.runtime / TARGET
        # Keep the original inode pinned outside runtime to prevent inode reuse.
        target.rename(self.home / "retained-original")
        result = self.check("pass")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)
        result = self.check(f"from pathlib import Path; p=Path({str(target)!r}); p.mkdir(mode=0o700); (p/'leak').touch()")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(str(target), result.stderr)
        self.assertNotIn("excluded foreign run", result.stderr)

    def test_ordinary_change_is_detected(self):
        path = self.runtime / "ordinary"
        result = self.check(f"from pathlib import Path; p=Path({str(path)!r}); p.parent.mkdir(parents=True); p.write_text('leak')")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(str(path), result.stderr)

    def assert_home_finding(self, result, kind, path):
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(f"weft_home_isolation_{kind} path={path}", result.stderr)
        self.assertIn("command rc=0", result.stderr)
        for line in result.stderr.splitlines():
            if "weft_home_isolation_" in line or "command rc=" in line:
                print(line, flush=True)

    def test_home_store_planted_write(self):
        path = self.home / ".weft/sdlc.db"
        path.parent.mkdir()
        path.write_text("before")
        result = self.check(f"from pathlib import Path; Path({str(path)!r}).write_text('after')")
        self.assert_home_finding(result, "modified", path)

    def test_home_account_identity(self):
        alias = self.home.parent / (self.home.name + "-alias")
        alias.symlink_to(self.home, target_is_directory=True)
        self.addCleanup(alias.unlink)
        sentinel = self.home / "ran"
        probe_started = self.home / "probe-started"
        bin_dir = self.home / "bin"
        bin_dir.mkdir()
        go = bin_dir / "go"
        go.write_text('#!/bin/sh\n: > "$ISOLATION_TEST_PROBE"\nexec "$ISOLATION_TEST_GO" "$@"\n')
        go.chmod(0o700)
        real_go = shutil.which("go", path=self.env["PATH"])
        self.assertIsNotNone(real_go, "Go is required for the distinct-home control")
        environment = dict(self.env, PATH=f"{bin_dir}{os.pathsep}{self.env['PATH']}",
                           ISOLATION_TEST_PROBE=str(probe_started), ISOLATION_TEST_GO=real_go)
        bootstrap = ("import os, runpy, sys; from types import SimpleNamespace; "
                     "from unittest.mock import patch; "
                     "script, account, *args = sys.argv[1:]; sys.argv = [script, *args]; "
                     "sys.path.insert(0, os.path.dirname(script)); "
                     "patcher = patch('pwd.getpwuid', return_value=SimpleNamespace(pw_dir=account), "
                     "side_effect=None if account else KeyError('missing account')); "
                     "patcher.start(); runpy.run_path(script, run_name='__main__')")

        def run(watch, account, command_rc):
            sentinel.unlink(missing_ok=True)
            probe_started.unlink(missing_ok=True)
            return self.captured(
                [sys.executable, "-B", "-c", bootstrap, str(CHECKER), str(account),
                 sys.executable, "-c",
                 f"from pathlib import Path; Path({str(sentinel)!r}).touch(); raise SystemExit({command_rc})"],
                dict(environment, HOME=str(watch)))

        unsupported = ("reason=real_home_unsupported cause=Gates require a fresh per-run HOME. "
                       "Use tools/check-runtime-isolation/run-isolated <new-home-dir> <command>.")
        unverifiable = ("reason=home_identity_unverifiable cause=Cannot verify the invoking account home "
                        "and watched HOME directory identities. Run under a native account with a "
                        "resolvable home and a fresh per-run HOME.")
        for watch, account, reason in ((self.home, self.home, unsupported), (alias, self.home, unsupported),
                                       (self.home, "", unverifiable)):
            with self.subTest(home=watch, account=account):
                result = run(watch, account, 0)
                expected = f"weft_home_isolation_cannot_evaluate path={watch / '.weft'} {reason}"
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertEqual(result.stderr.strip(), expected)
                self.assertEqual(result.stdout, "")
                self.assertFalse(sentinel.exists())
                self.assertFalse(probe_started.exists())
                print(result.stderr.strip(), flush=True)

        distinct = self.home / "account"
        distinct.mkdir()
        result = run(self.home, distinct, 7)
        self.assertEqual(result.returncode, 7, result.stdout + result.stderr)
        self.assertIn("weft home isolation command rc=7", result.stderr)
        self.assertTrue(probe_started.exists())
        self.assertTrue(sentinel.exists())
        print("distinct account home allowed the probe and command rc=7", flush=True)

    def test_home_cache_planted_file(self):
        path = self.home / ".weft/cache/bundled-plugins/planted"
        result = self.check(f"from pathlib import Path; p=Path({str(path)!r}); p.parent.mkdir(parents=True); p.write_text('leak')")
        self.assert_home_finding(result, "created", path)

    def test_home_cache_same_size_marker_rewrite(self):
        path = self.home / ".weft/cache/bundled-plugins/plugin/.weft-materialized.json"
        path.parent.mkdir(parents=True)
        path.write_text("before")
        info = path.stat()
        result = self.check("import os; from pathlib import Path; "
                            f"p=Path({str(path)!r}); p.write_text('after!'); "
                            f"os.utime(p, ns=({info.st_atime_ns}, {info.st_mtime_ns}))")
        self.assertEqual(path.stat().st_size, info.st_size)
        self.assertEqual(path.stat().st_mtime_ns, info.st_mtime_ns)
        self.assert_home_finding(result, "modified", path)

    def test_home_files_outside_runtime(self):
        for relative in ("config.json", "session.json", "plugins/planted",
                         "workers/planted", "cache/workers/planted"):
            with self.subTest(path=relative):
                path = self.home / ".weft" / relative
                result = self.check(f"from pathlib import Path; p=Path({str(path)!r}); p.parent.mkdir(parents=True, exist_ok=True); p.write_text('leak')")
                self.assert_home_finding(result, "created", path)

    def assert_auth_refresh_exempt(self, result):
        root = self.home / ".weft"
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("checked projected metadata unchanged", result.stdout)
        for path in (root / "auth.json", root):
            for kind in ("created", "modified", "deleted"):
                self.assertNotIn(f"weft_home_isolation_{kind} path={path}", result.stderr)

    def test_home_auth_refresh_is_exempt(self):
        root = self.home / ".weft"
        root.mkdir()
        auth = root / "auth.json"
        scenarios = (("created", None, "write_text('token')"),
                     ("modified", "token", "write_text('refreshed token')"),
                     ("deleted", "token", "unlink()"))
        for kind, initial, operation in scenarios:
            with self.subTest(kind=kind):
                if initial is None:
                    auth.unlink(missing_ok=True)
                else:
                    auth.write_text(initial)
                result = self.check(f"from pathlib import Path; Path({str(auth)!r}).{operation}")
                self.assert_auth_refresh_exempt(result)
                self.assertIn("exempt=auth.json(KB de517153)", result.stdout)

    def test_home_auth_refresh_with_sibling_still_fails(self):
        root = self.home / ".weft"
        root.mkdir()
        auth = root / "auth.json"
        sibling = root / "config.json"
        result = self.check("from pathlib import Path; "
                            f"Path({str(auth)!r}).write_text('token'); "
                            f"Path({str(sibling)!r}).write_text('sibling')")
        self.assert_home_finding(result, "created", sibling)
        self.assertIn(f"weft_home_isolation_modified path={root}", result.stderr)
        self.assertNotIn(f"weft_home_isolation_created path={auth}", result.stderr)

    def test_home_auth_refresh_near_names_are_findings(self):
        for relative in ("auth.json.bak", "plugins/auth.json"):
            with self.subTest(path=relative):
                path = self.home / ".weft" / relative
                result = self.check(f"from pathlib import Path; p=Path({str(path)!r}); p.parent.mkdir(parents=True, exist_ok=True); p.write_text('leak')")
                self.assert_home_finding(result, "created", path)

    def test_home_deleted_file(self):
        path = self.home / ".weft/config.json"
        path.parent.mkdir()
        path.write_text("fixture token")
        result = self.check(f"from pathlib import Path; Path({str(path)!r}).unlink()")
        self.assert_home_finding(result, "deleted", path)

    def test_home_scope_and_command_environment(self):
        result = self.check("import os; "
                            f"assert os.environ['HOME'] == {str(self.home)!r}; "
                            "assert os.environ['WEFT_RUNTIME_DIR'] == ''; raise SystemExit(7)",
                            real_entry_point=True)
        self.assertEqual(result.returncode, 7, result.stdout + result.stderr)
        self.assertIn(f"scope={self.home / '.weft'}", result.stdout)
        self.assertIn("skip=runtime/workers(before-stat)", result.stdout)
        self.assertIn("foreign=identity-verified-registered-runtime-targets(A/B)", result.stdout)
        self.assertIn("observation=final-state-metadata", result.stdout)
        self.assertIn("whole-run:no-own-write+no-unattributable-cache-write", result.stdout)
        self.assertIn("including-tools/prune-bundled-cache;future-regressions", result.stdout)
        self.assertIn("leaked-non-tree-test-fixture-bundles", result.stdout)
        self.assertIn("exempt=auth.json(KB de517153)", result.stdout)

    def test_home_cannot_evaluate_is_typed(self):
        outside = self.home / "outside"
        outside.mkdir()
        (self.home / ".weft").symlink_to(outside, target_is_directory=True)
        marker = self.home / "command-ran"
        result = self.check(f"from pathlib import Path; Path({str(marker)!r}).touch()",
                            real_entry_point=True)
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        self.assertIn("weft_home_isolation_cannot_evaluate", result.stderr)
        self.assertIn(str(self.home / ".weft"), result.stderr)
        self.assertFalse(marker.exists())

    def test_home_operator_write_not_hidden_by_foreign_run(self):
        self.start_owner()
        path = self.home / ".weft/config.json"
        path.write_text("before")
        script = self.write_during_command().replace("raise SystemExit(0)", "")
        script += f"Path({str(path)!r}).write_text('after!')"
        result = self.check(script)
        self.assert_home_finding(result, "modified", path)
        self.assertIn("excluded foreign run", result.stderr)

    def test_unchanged_preserves_command_status(self):
        result = self.check("raise SystemExit(7)")
        self.assertEqual(result.returncode, 7, result.stdout + result.stderr)

    def test_symlink_runtime_is_evaluation_failure(self):
        (self.home / ".weft").mkdir()
        outside = self.home / "outside"
        outside.mkdir()
        self.runtime.symlink_to(outside, target_is_directory=True)
        result = self.check("pass")
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)

    def test_unreadable_snapshot_is_evaluation_failure(self):
        self.runtime.mkdir(parents=True)
        blocked = self.runtime / "unreadable"
        blocked.mkdir(mode=0o700)
        blocked.chmod(0)
        try:
            try:
                with os.scandir(blocked) as entries:
                    list(entries)
            except PermissionError:
                pass
            else:
                self.skipTest("permission bits do not deny access to this uid (root/CAP_DAC_OVERRIDE)")
            result = self.check("pass")
            self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
        finally:
            blocked.chmod(0o700)

    def test_symlink_artifact_is_never_followed(self):
        self.runtime.mkdir(parents=True)
        (self.runtime / "alias").symlink_to(self.home, target_is_directory=True)
        result = self.check("pass")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_workers_filtered_before_stat_and_contents_never_opened(self):
        spec = importlib.util.spec_from_file_location("checker", CHECKER)
        checker = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(checker)
        (self.runtime / "workers").mkdir(parents=True)
        (self.runtime / "workers" / "secret").write_text("not readable by guard")
        (self.runtime / "ordinary").write_text("operator artifact")
        real_stat = os.stat
        real_lstat = Path.lstat
        real_open = os.open
        def open_guard(path, *args, **kwargs):
            self.assertNotIn(str(path), ("ordinary", "secret", "workers"))
            return real_open(path, *args, **kwargs)
        def stat_guard(path, *args, **kwargs):
            self.assertNotIn("workers", Path(path).parts if isinstance(path, (str, bytes, Path)) else ())
            return real_stat(path, *args, **kwargs)
        def lstat_guard(path, *args, **kwargs):
            self.assertNotIn("workers", path.parts)
            return real_lstat(path, *args, **kwargs)
        from unittest.mock import patch
        with patch.object(Path, "lstat", lstat_guard), patch.object(os, "stat", stat_guard), \
                patch.object(os, "open", open_guard):
            snap = checker.snapshot(self.home / ".weft")
        self.assertFalse(any("workers" in str(p) for p in snap))


class ScaffoldingTests(unittest.TestCase):
    def test_scaffolding_modes_match_each_namespace(self):
        spec = importlib.util.spec_from_file_location("checker_scaffolding", CHECKER)
        checker = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(checker)
        for path, allowed in (("cache", 0o755), ("cache/bundled-plugins", 0o755),
                              ("runtime", 0o700), ("runtime/workspaces", 0o700)):
            for mode in list(range(0o1000)) + [0o1755, 0o2755, 0o4755]:
                with self.subTest(path=path, mode=oct(mode)):
                    entry = (1, 1, 1, stat.S_IFDIR | mode, 1, 1)
                    snapshot = {path: entry, path + "/entry": entry}
                    expected = [] if mode == allowed else [path]
                    for before, after in (({}, snapshot), (snapshot, {})):
                        self.assertEqual(checker.changes(before, after, {path + "/entry"}), expected)


class HarnessTests(unittest.TestCase):
    def test_case_deadline_is_not_an_os_error(self):
        # Library code treats OSError as "facility unavailable" and falls back:
        # Python 3.15's Popen.wait swallows OSError from its kqueue wait, which
        # silently disarmed the deadline raised from SIGALRM during that wait.
        self.assertFalse(issubclass(CaseDeadlineExceeded, OSError))

    def test_started_owner_is_reaped_without_valid_ready(self):
        for metadata in (None, "not JSON"):
            with self.subTest(metadata=metadata):
                case = IsolationTests("test_unchanged_preserves_command_status")
                case.diagnostics = []
                case.setUp()
                process = subprocess.Popen(
                    [sys.executable, "-c", "import time; time.sleep(30)"],
                    env=case.env, start_new_session=True,
                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                case.owner = process
                if metadata is not None:
                    Path(str(case.control) + ".ready").write_text(metadata)
                try:
                    case.stop_owner()
                    self.assertIsNotNone(process.returncode, "owned fixture was not reaped")
                finally:
                    # Red-test cleanup: this unreaped direct child pins its PID.
                    if process.poll() is None:
                        self.assertGreater(process.pid, 1)
                        self.assertEqual(os.getpgid(process.pid), process.pid)
                        self.assertNotEqual(process.pid, os.getpgrp())
                        try:
                            os.killpg(process.pid, signal.SIGKILL)
                        except ProcessLookupError:
                            pass
                    process.communicate(timeout=5)
                    timer = signal.getitimer(signal.ITIMER_REAL)
                    try:
                        case.doCleanups()
                    finally:
                        signal.setitimer(signal.ITIMER_REAL, *timer)

    def test_capture_exit_races_preserve_diagnostics(self):
        from unittest.mock import Mock, patch
        for fallback in (False, True):
            with self.subTest(fallback=fallback):
                case = BoundedCase()
                case.diagnostics = []
                process = Mock(pid=424242, returncode=0)
                process.poll.return_value = None
                expired = subprocess.TimeoutExpired("fixture", 0)
                process.wait.side_effect = [expired] * (2 if fallback else 1) + [0]
                def launch(*args, **kwargs):
                    kwargs["stdout"].write("checker partial stdout")
                    kwargs["stderr"].write("probe partial stderr")
                    return process
                signals = [None, ProcessLookupError()] if fallback else [ProcessLookupError()]
                with patch.object(subprocess, "Popen", side_effect=launch), \
                        patch.object(os, "getpgid", return_value=process.pid), \
                        patch.object(os, "getpgrp", return_value=7), \
                        patch.object(os, "killpg", side_effect=signals):
                    with self.assertRaises(subprocess.TimeoutExpired):
                        case.captured(["fixture"], {})
                self.assertIn("checker partial stdout", "".join(case.diagnostics))
                self.assertIn("probe partial stderr", "".join(case.diagnostics))

    def test_subtest_failure_reports_parent_diagnostics_immediately(self):
        class FailedSubtest(BoundedCase):
            def runTest(self):
                self.diagnostics.append("parent checker/probe diagnostics")
                with self.subTest(arm="owner"):
                    self.fail("intentional subtest failure")
        stream = io.StringIO()
        result = unittest.TextTestRunner(stream=stream, resultclass=DiagnosticResult).run(FailedSubtest())
        self.assertEqual(len(result.failures), 1)
        self.assertIn("IMMEDIATE FAILURE", stream.getvalue())
        self.assertIn("parent checker/probe diagnostics", stream.getvalue())

    def test_named_timeout_reports_partial_checker_output(self):
        class HungCase(BoundedCase):
            case_seconds = 0.2
            def runTest(self):
                with tempfile.TemporaryDirectory() as scratch:
                    ready = Path(scratch) / "ready"
                    self.captured(diagnostic_child(ready), os.environ, ready=ready)
        stream = io.StringIO()
        started = time.monotonic()
        result = unittest.TextTestRunner(stream=stream, resultclass=DiagnosticResult).run(HungCase())
        self.assertEqual(len(result.errors), 1)
        self.assertLess(time.monotonic() - started, 10)
        self.assertIn("IMMEDIATE FAILURE", stream.getvalue())
        self.assertIn("exceeded per-case deadline", stream.getvalue())
        self.assertIn("checker stdout", stream.getvalue())
        self.assertIn("probe JSON diagnostics", stream.getvalue())


class LauncherEnvironmentTests(unittest.TestCase):
    """The run-isolated launcher clears ambient overrides from the child env.

    WEFT_RUNTIME_DIR is already covered end-to-end by the Go control in
    runner_test.go; this adds WEFT_ADHOC_AUTHORITY_ROOT and proves the launcher
    builds a child environment without either override.
    """

    def test_pinned_environment_clears_runtime_and_authority_overrides(self):
        import importlib.machinery
        from unittest.mock import patch
        loader = importlib.machinery.SourceFileLoader("run_isolated", str(HERE / "run-isolated"))
        spec = importlib.util.spec_from_loader("run_isolated", loader)
        module = importlib.util.module_from_spec(spec)
        loader.exec_module(module)
        with tempfile.TemporaryDirectory(prefix="runtime-isolation-launcher-") as scratch:
            home = Path(scratch) / "per-run-home"
            real = Path(scratch) / "real-home"
            overrides = {
                "WEFT_RUNTIME_DIR": str(Path(scratch) / "operator-runtime"),
                "WEFT_ADHOC_AUTHORITY_ROOT": str(Path(scratch) / "operator-authority"),
            }
            with patch.dict(os.environ, overrides):
                env, _ = module.pinned_environment(home, real)
        self.assertNotIn("WEFT_RUNTIME_DIR", env)
        self.assertNotIn("WEFT_ADHOC_AUTHORITY_ROOT", env)


if __name__ == "__main__":
    from harness_tests import (
        CleanupDeadlineTests, DeadlineRegression, FixtureBuildCacheTests, FixtureHandleTests, LauncherTests, PhaseTests, ReadinessTests,
    )
    from cache_tests import CacheTests, CacheMutationTests, ProbeBuildTests
    from cache_overhead import CacheOverheadTests
    from cache_evidence_tests import CacheEvidenceTests
    unittest.main(testRunner=unittest.TextTestRunner(resultclass=DiagnosticResult))
