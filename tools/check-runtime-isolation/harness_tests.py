"""Regression controls for test supervision; no process census required."""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import traceback
import unittest
from unittest.mock import Mock, patch

import cache_tests
import test_check
import harness_support

ROOT = Path(__file__).resolve().parents[2]


@contextlib.contextmanager
def mutation_fixture():
    with tempfile.TemporaryDirectory(prefix="weft-deadline-fixture-") as scratch:
        repository = Path(scratch).resolve() / "fixture"
        source = repository / "tools/check-runtime-isolation/cache_evidence.py"
        source.parent.mkdir(parents=True)
        original = (ROOT / "tools/check-runtime-isolation/cache_evidence.py").read_bytes()
        source.write_bytes(original)
        yield repository, original


class VirtualAlarm:
    def __init__(self):
        self.now = 0
        self.deadline = None
        self.handler = signal.SIG_DFL

    def install(self, signum, handler):
        previous, self.handler = self.handler, handler
        return previous

    def remaining(self, which):
        return (max(0, self.deadline - self.now) if self.deadline else 0, 0)

    def arm(self, which, seconds, *args):
        self.deadline = self.now + seconds if seconds else None
        return (0, 0)

    def finish_after_barrier(self, seconds):
        completion = threading.Event()
        writer = threading.Thread(target=completion.set)
        writer.start()
        completion.wait()  # completion event, no load or elapsed-time wait
        writer.join()
        self.now += seconds
        if self.deadline is not None and self.now >= self.deadline:
            self.handler(signal.SIGALRM, sys._getframe())


class DeadlineRegression(unittest.TestCase):
    def test_restored_control_has_its_own_budget(self):
        clock = VirtualAlarm()

        from unittest.mock import Mock
        calls = []
        def launch(arguments, **kwargs):
            phase = len(calls)
            process = Mock(pid=424242, returncode=None)
            process.poll.side_effect = lambda: process.returncode
            def complete(timeout):
                elapsed = (60, 40)[phase]
                self.assertLess(elapsed, timeout)
                clock.finish_after_barrier(elapsed)
                process.returncode = 1 if phase == 0 else 0
                return process.returncode
            process.wait.side_effect = complete
            kwargs['stderr'].write('AssertionError: 0 != 1' if phase == 0 else '')
            calls.append(process)
            return process

        with mutation_fixture() as (repository, _):
            case = cache_tests.CacheMutationTests("test_all_cache_foreign_mutant_is_caught")
            stream = io.StringIO()
            with patch.object(cache_tests, "fixture_repository", return_value=(repository, [])), \
                    patch.object(cache_tests, "fixture_environment", return_value={}, create=True), \
                    patch.object(subprocess, "Popen", side_effect=launch), \
                    patch.object(time, "monotonic", side_effect=lambda: clock.now), \
                    patch.object(signal, "getitimer", side_effect=clock.remaining), \
                    patch.object(signal, "signal", side_effect=clock.install), \
                    patch.object(signal, "setitimer", side_effect=clock.arm):
                result = unittest.TextTestRunner(stream=stream).run(case)
            self.assertTrue(result.wasSuccessful(), stream.getvalue())
            self.assertEqual(len(calls), 2)
            self.assertTrue(all(p.returncode is not None for p in calls))


class FixtureHandleTests(unittest.TestCase):
    def test_nested_interpreters_reuse_prepared_fixture(self):
        repository, markers = cache_tests.fixture_repository()
        probe = cache_tests.fixture_probe()
        self.assertTrue(probe.is_file())
        self.assertEqual(cache_tests.fixture_repository(), (repository, markers))
        before = cache_tests.audited_manifest(repository)
        homes = []
        for _ in range(2):
            with tempfile.TemporaryDirectory() as scratch:
                environment = dict(os.environ, HOME=scratch, **cache_tests.fixture_environment(repository))
                script = ("import cache_tests,json; from unittest.mock import patch\n"
                          "with patch.object(cache_tests, 'build_fixture_repository', side_effect=AssertionError('rebuilt fixture')):\n"
                          " repository,markers=cache_tests.fixture_repository()\n"
                          " cache_tests.CacheTests.setUpClass()\n"
                          " case=cache_tests.CacheTests(); case.setUp()\n"
                          " print(json.dumps([str(case.repository), len(markers), str(case.home),"
                          " str(cache_tests.fixture_probe())]))\n"
                          " case.doCleanups()\n"
                          " import harness_support; assert not harness_support.remove_deferred_trees(case.deferred_trees)\n")
                result = harness_support.captured([sys.executable, "-B", "-c", script],
                                                 environment, cwd=ROOT / "tools/check-runtime-isolation")
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                master, count, home, child_probe = json.loads(result.stdout)
                self.assertEqual((master, count), (str(repository), 4))
                self.assertEqual(child_probe, str(probe))
                homes.append(home)
        self.assertNotEqual(*homes)
        self.assertEqual(cache_tests.audited_manifest(repository), before)

    def test_tampered_or_mismatched_fixture_handle_is_refused(self):
        for defect in ("payload", "identity", "manifest", "missing"):
            with self.subTest(defect=defect), tempfile.TemporaryDirectory() as scratch:
                repository = Path(scratch).resolve() / "repo"
                repository.mkdir()
                payload = repository / "payload"
                payload.write_text("prepared fixture")
                cache_tests.publish_fixture(repository, [{"variant": i} for i in range(4)])
                environment = cache_tests.fixture_environment(repository)
                directory = environment["ISOLATION_CACHE_FIXTURE"]
                identity = environment["ISOLATION_CACHE_FIXTURE_IDENTITY"]
                self.assertEqual(cache_tests.load_fixture_handle(directory, identity)[0], repository)
                if defect == "payload":
                    payload.write_text("tampered fixture")
                elif defect == "identity":
                    identity = "0" * 64
                elif defect == "manifest":
                    (Path(directory) / "fixture.json").write_text("{}")
                else:
                    payload.unlink()
                with self.assertRaisesRegex(AssertionError, "fixture handle"):
                    cache_tests.load_fixture_handle(directory, identity)
                with patch.dict(os.environ, ISOLATION_CACHE_FIXTURE=directory,
                                ISOLATION_CACHE_FIXTURE_IDENTITY=identity), \
                        patch.object(cache_tests, 'build_fixture_repository', side_effect=AssertionError('silent fallback')):
                    with self.assertRaisesRegex(AssertionError, "fixture handle"):
                        cache_tests.fixture_repository.__wrapped__()


class FixtureBuildCacheTests(unittest.TestCase):
    def setUp(self):
        # Each test starts with an empty fixture cache without clearing the
        # suite's shared fixture or changing what later consumers observe.
        spec = importlib.util.spec_from_file_location("isolated_cache_tests", cache_tests.__file__)
        self.fixture = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.fixture)
        environment = os.environ.copy()
        environment.pop("ISOLATION_CACHE_FIXTURE", None)
        environment.pop("ISOLATION_CACHE_FIXTURE_IDENTITY", None)
        environ = patch.dict(os.environ, environment, clear=True)
        environ.start()
        self.addCleanup(environ.stop)

    def test_failed_build_is_not_retried(self):
        failure = subprocess.TimeoutExpired(["go", "test"], 120)
        harness_support.add_note(failure, "STDOUT:\nfirst exporter output\nSTDERR:\nfirst exporter diagnostics")
        with patch.object(self.fixture, "build_fixture_repository",
                          side_effect=[failure, (object(), [])]) as build:
            with self.assertRaises(subprocess.TimeoutExpired) as first:
                self.fixture.fixture_repository()
            self.assertIs(first.exception, failure)
            with self.assertRaisesRegex(AssertionError, "cached first failure") as second:
                self.fixture.fixture_repository()
        self.assertIs(second.exception.__cause__, failure)
        self.assertEqual(second.exception.__cause__.__notes__, [
            "STDOUT:\nfirst exporter output\nSTDERR:\nfirst exporter diagnostics"
        ])
        build.assert_called_once_with()

    def test_successful_build_is_reused(self):
        fixture = (object(), [])
        with patch.object(self.fixture, "build_fixture_repository", return_value=fixture) as build:
            self.assertIs(self.fixture.fixture_repository(), fixture)
            self.assertIs(self.fixture.fixture_repository(), fixture)
        build.assert_called_once_with()

    def test_exporter_failure_reports_stdout_and_stderr(self):
        def make_staging(_source, destination):
            (destination / "internal/plugin/bundled/staged/weft-local/bin").mkdir(parents=True)

        for returncode in (1, 0):
            with self.subTest(returncode=returncode), \
                    patch.object(self.fixture, "copy_repository", side_effect=make_staging), \
                    patch.object(self.fixture, "captured", return_value=subprocess.CompletedProcess(
                        ["go", "test"], returncode, "exporter stdout\n", "exporter stderr\n")):
                with self.assertRaises(AssertionError) as failure:
                    self.fixture.build_fixture_repository()
                report = harness_support.format_failure(failure.exception)
                self.assertIn("STDOUT:\nexporter stdout", report)
                self.assertIn("STDERR:\nexporter stderr", report)


class CleanupDeadlineTests(unittest.TestCase):
    def test_runtime_isolation_case_deadline_excludes_cleanup(self):
        """Deleting a mutation case's repository copy is not what its cleanup deadline measures.

        The real CacheMutationTests case runs with its children stubbed. The cleanup phase is
        shortened, and deleting the case's populated scratch tree is made slower than that,
        standing in for removing a repository-copy HOME under host IO load. The case must
        still pass, and its tree must be gone once the case has finished.
        """
        real_phase, real_rmtree = test_check.phase, shutil.rmtree
        real_cleanup = tempfile.TemporaryDirectory.cleanup
        trees = []

        def short_cleanup(name, seconds=90, on_timeout=None):
            return real_phase(name, 0.5 if name.endswith(": cleanup") else seconds, on_timeout)

        def slow_when_populated(path):
            if Path(path).is_dir() and any(Path(path).iterdir()):
                time.sleep(1.5)

        def slow_rmtree(path, *args, **kwargs):
            slow_when_populated(path)
            return real_rmtree(path, *args, **kwargs)

        def slow_cleanup(directory):
            # TemporaryDirectory does not delete through shutil.rmtree on every Python.
            slow_when_populated(directory.name)
            real_cleanup(directory)

        def copy(source_root, destination):
            trees.append(Path(destination).parent)
            shutil.copytree(source_root, destination)

        def launch(arguments, **kwargs):
            refused = not launched
            process = Mock(pid=525252 + len(launched), returncode=1 if refused else 0)
            process.poll.side_effect = lambda: process.returncode
            process.wait.side_effect = lambda timeout: process.returncode
            kwargs["stderr"].write("AssertionError: 0 != 1" if refused else "")
            launched.append(process)
            return process

        launched = []
        with mutation_fixture() as (repository, _):
            case = cache_tests.CacheMutationTests("test_all_cache_foreign_mutant_is_caught")
            result = unittest.TestResult()
            with patch.object(cache_tests, "fixture_repository", return_value=(repository, [])), \
                    patch.object(cache_tests, "fixture_environment", return_value={}), \
                    patch.object(cache_tests, "copy_repository", side_effect=copy), \
                    patch.object(test_check, "phase", short_cleanup), \
                    patch.object(shutil, "rmtree", slow_rmtree), \
                    patch.object(tempfile.TemporaryDirectory, "cleanup", slow_cleanup), \
                    patch.object(subprocess, "Popen", side_effect=launch):
                case.run(result)
        self.assertEqual([], [text for _, text in result.errors + result.failures])
        self.assertTrue(result.wasSuccessful())
        self.assertEqual(len(launched), 2)
        self.assertEqual(len(trees), 1)
        self.assertFalse(trees[0].exists(), "mutation scratch tree outlived its case")

    def test_probe_build_case_deadline_excludes_repository_copy_deletion(self):
        """Deleting the probe-build case's two repository copies is not what its deadline measures.

        The real ProbeBuildTests case runs with the repository copy and the checker stubbed.
        Its orchestration phase is shortened, and deleting a populated tree is made slower
        than that, standing in for removing two repository copies under host IO load.
        """
        real_phase, real_rmtree = test_check.phase, shutil.rmtree
        real_cleanup = tempfile.TemporaryDirectory.cleanup
        roots = []

        def short_orchestration(name, seconds=90, on_timeout=None):
            return real_phase(name, 1.0 if name.endswith(": orchestration") else seconds, on_timeout)

        def slow_when_populated(path):
            if Path(path).is_dir() and any(Path(path).iterdir()):
                time.sleep(1.5)

        def slow_rmtree(path, *args, **kwargs):
            slow_when_populated(path)
            return real_rmtree(path, *args, **kwargs)

        def slow_cleanup(directory):
            # TemporaryDirectory does not delete through shutil.rmtree on every Python.
            slow_when_populated(directory.name)
            real_cleanup(directory)

        def copy(source_root, destination):
            destination = Path(destination)
            roots.append(destination.parent)
            probe = destination / "tools/check-runtime-isolation/probe/main.go"
            probe.parent.mkdir(parents=True, exist_ok=True)
            probe.touch()

        builds = []

        def checker_for(_source):
            checker = type("Checker", (), {})()
            checker.bounded_tool = lambda arguments, *, env, **kwargs: Mock(
                stderr="" if builds else "wefthq.dev/weft/tools/check-runtime-isolation/probe\n")

            def build_probe(repository):
                builds.append(checker.bounded_tool(["go", "build"], env={}))
                binary = Path(repository) / "probe-binary"
                binary.touch()
                return binary
            checker.build_probe = build_probe
            return checker

        case = cache_tests.ProbeBuildTests("test_build_probe_reuses_cache_across_repository_copies")
        result = unittest.TestResult()
        with patch.object(cache_tests, "copy_repository", side_effect=copy), \
                patch.object(cache_tests, "load_checker", side_effect=checker_for), \
                patch.object(test_check, "phase", short_orchestration), \
                patch.object(shutil, "rmtree", slow_rmtree), \
                patch.object(tempfile.TemporaryDirectory, "cleanup", slow_cleanup):
            case.run(result)
        self.assertEqual([], [text for _, text in result.errors + result.failures])
        self.assertTrue(result.wasSuccessful())
        self.assertEqual(len(builds), 2)
        self.assertTrue(roots)
        self.assertFalse(any(root.exists() for root in roots), "probe-build scratch tree outlived its case")


class LauncherTests(unittest.TestCase):
    def test_missing_arguments_print_usage(self):
        for arguments in ([], ["check.py"], ["check.py", "probe"]):
            with self.subTest(arguments=arguments):
                result = harness_support.captured(
                    [sys.executable, "-B", str(Path(cache_tests.__file__).with_name("test_checker_launcher.py")),
                     *arguments], os.environ)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertEqual(result.stdout, "")
                self.assertEqual(result.stderr.splitlines(), [
                    "usage: test_checker_launcher.py SOURCE PROBE COMMAND [ARG ...]"
                ])


class ReadinessTests(unittest.TestCase):
    def test_ready_child_timeout_waits_for_diagnostics(self):
        with tempfile.TemporaryDirectory() as scratch:
            ready = Path(scratch) / "ready"
            class HungCase(test_check.BoundedCase):
                case_seconds = 0.2
                def runTest(self):
                    self.captured(harness_support.diagnostic_child(ready), os.environ, ready=ready)
            stream = io.StringIO()
            result = unittest.TextTestRunner(stream=stream, resultclass=test_check.DiagnosticResult).run(HungCase())
            self.assertEqual(len(result.errors), 1)
            self.assertTrue(ready.exists(), stream.getvalue())
            self.assertIn("exceeded per-case deadline", stream.getvalue())
            self.assertIn("checker stdout", stream.getvalue())
            self.assertIn("probe JSON diagnostics", stream.getvalue())


class PhaseTests(unittest.TestCase):
    def clock_patches(self, clock):
        stack = contextlib.ExitStack()
        stack.enter_context(patch.object(signal, "signal", side_effect=clock.install))
        stack.enter_context(patch.object(signal, "getitimer", side_effect=clock.remaining))
        stack.enter_context(patch.object(signal, "setitimer", side_effect=clock.arm))
        return stack

    def test_parent_remaining_budget_resumes_and_hung_phase_expires(self):
        clock = VirtualAlarm()
        with self.clock_patches(clock):
            with harness_support.phase("parent"):
                clock.finish_after_barrier(10)
                with harness_support.phase("bounded child", None):
                    clock.finish_after_barrier(60)
                self.assertEqual(clock.remaining(signal.ITIMER_REAL)[0], 80)
                with self.assertRaisesRegex(test_check.CaseDeadlineExceeded, "parent"):
                    clock.finish_after_barrier(81)
            for name in ("setup", "mutant child", "source restore", "restored child", "cleanup"):
                with self.subTest(phase=name):
                    with self.assertRaisesRegex(test_check.CaseDeadlineExceeded, name):
                        with harness_support.phase(name, 20 if name == "cleanup" else 90):
                            clock.finish_after_barrier(91)
            self.assertIsNone(clock.deadline)

    def test_delayed_ready_barrier_does_not_spend_execution_budget(self):
        from unittest.mock import Mock
        clock = VirtualAlarm()
        ready = threading.Event()
        process = Mock(pid=424242, returncode=None)
        process.poll.side_effect = lambda: process.returncode
        streams = {}
        def launch(*args, **kwargs):
            streams.update(kwargs)
            return process
        def release(_interval):
            clock.finish_after_barrier(10)  # startup exceeds 0.2s, but not readiness's 15s
            streams['stdout'].write('checker stdout')
            streams['stderr'].write('probe JSON diagnostics')
            ready.set()
        def wait(timeout):
            if ready.is_set() and process.returncode is None:
                self.assertAlmostEqual(clock.remaining(signal.ITIMER_REAL)[0], 0.2)
                clock.finish_after_barrier(0.3)
            return process.returncode
        def cancel(*args):
            process.returncode = -2
        process.wait.side_effect = wait
        diagnostics = []
        with self.clock_patches(clock), patch.object(subprocess, "Popen", side_effect=launch), \
                patch.object(Path, "exists", side_effect=ready.is_set), \
                patch.object(time, "sleep", side_effect=release), \
                patch.object(harness_support, "signal_started_group", side_effect=cancel):
            with self.assertRaises(test_check.CaseDeadlineExceeded):
                harness_support.captured(['ready fixture'], {}, ready='ready', execution_seconds=0.2,
                                         diagnostics=diagnostics)
        self.assertEqual(process.returncode, -2)
        self.assertIn('checker stdout', ''.join(diagnostics))
        self.assertIn('probe JSON diagnostics', ''.join(diagnostics))

    def test_phase_exceptions_restore_source_reap_children_and_keep_diagnostics(self):
        from unittest.mock import Mock
        for fault in ('setup', 'mutant child', 'source restore', 'restored child', 'cleanup'):
            with self.subTest(phase=fault), mutation_fixture() as (repository, original):
                processes, signals, restored = [], [], []
                real_copy, real_cleanup = cache_tests.copy_repository, harness_support.ScratchDirectory.cleanup
                real_phase = harness_support.phase

                def copy(source_root, destination):
                    real_copy(source_root, destination)
                    if fault == 'setup':
                        raise RuntimeError('injected setup exception')

                @contextlib.contextmanager
                def supervise(name, *args, **kwargs):
                    with real_phase(name, *args, **kwargs):
                        if fault == 'source restore' and name.endswith(': source restore'):
                            raise RuntimeError('injected restore exception')
                        yield

                def cleanup(directory):
                    if Path(directory.name).name.startswith('weft-cache-mutation-'):
                        candidate = Path(directory.name) / 'repo/tools/check-runtime-isolation/cache_evidence.py'
                        if candidate.exists():
                            restored.append(candidate.read_bytes())
                    real_cleanup(directory)
                    if fault == 'cleanup' and restored:
                        raise RuntimeError('injected cleanup exception')

                def launch(arguments, **kwargs):
                    index = len(processes)
                    process = Mock(pid=424242 + index, returncode=None)
                    process.poll.side_effect = lambda: process.returncode
                    process.wait_count = 0
                    failing = fault == ('mutant child' if index == 0 else 'restored child')
                    def wait(timeout):
                        process.wait_count += 1
                        if failing:
                            if process.wait_count == 1:
                                raise RuntimeError('injected child exception')
                            if process.wait_count == 2:
                                raise subprocess.TimeoutExpired(arguments, timeout)
                            process.returncode = -9
                        else:
                            process.returncode = 1 if index == 0 else 0
                        return process.returncode
                    process.wait.side_effect = wait
                    kwargs['stdout'].write('partial checker stdout')
                    kwargs['stderr'].write('AssertionError: 0 != 1; partial probe diagnostics' if index == 0
                                           else 'partial restored diagnostics')
                    processes.append(process)
                    return process

                case = cache_tests.CacheMutationTests('test_all_cache_foreign_mutant_is_caught')
                stream = io.StringIO()
                with patch.object(cache_tests, 'fixture_repository', return_value=(repository, [])), \
                        patch.object(cache_tests, 'fixture_environment', return_value={}), \
                        patch.object(cache_tests, 'copy_repository', side_effect=copy), \
                        patch.object(test_check, 'phase', side_effect=supervise), \
                        patch.object(harness_support.ScratchDirectory, 'cleanup', cleanup), \
                        patch.object(subprocess, 'Popen', side_effect=launch), \
                        patch.object(harness_support, 'signal_started_group',
                                     side_effect=lambda process, signum: signals.append(signum)):
                    result = unittest.TextTestRunner(stream=stream, resultclass=test_check.DiagnosticResult).run(case)
                self.assertFalse(result.wasSuccessful())
                self.assertTrue(restored, stream.getvalue())
                self.assertTrue(all(data == original for data in restored))
                self.assertTrue(all(process.returncode is not None for process in processes))
                if fault in ('mutant child', 'restored child'):
                    self.assertEqual(signals, [signal.SIGINT, signal.SIGKILL])
                if processes:
                    self.assertIn('partial checker stdout', stream.getvalue())
                    self.assertIn('partial probe diagnostics', stream.getvalue())

