"""Fast snapshot regressions; all repositories and outputs are temporary."""
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

from snapshot import copy_source_snapshot


class SnapshotCopyTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.source = Path(temp.name) / "input"
        self.repo = Path(temp.name) / "snapshot"
        self.source.mkdir()
        self.repo.mkdir()
        config = mock.patch.dict(os.environ, {
            "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1"})
        config.start()
        self.addCleanup(config.stop)
        self.git("init", "-q")

    def git(self, *args, cwd=None):
        return subprocess.check_output(
            ["git", "-c", "core.hooksPath=/dev/null", *args],
            cwd=cwd or self.source, stderr=subprocess.STDOUT)

    def test_nested_repository_is_logged_and_excluded(self):
        (self.source / "tracked.txt").write_text("index version")
        self.git("add", "tracked.txt")
        (self.source / "tracked.txt").write_text("current version")
        (self.source / "scratch").mkdir()
        (self.source / "scratch/ordinary.txt").write_text("untracked source")
        nested = self.source / "scratch/nested"
        nested.mkdir()
        self.git("init", "-q", cwd=nested)
        (nested / "content.txt").write_text("nested source")
        self.git("add", "content.txt", cwd=nested)
        self.git("-c", "user.name=AH test", "-c", "user.email=ah@example.invalid",
                 "commit", "-qm", "nested fixture", cwd=nested)
        paths = self.git("ls-files", "-z", "--cached", "--others", "--exclude-standard").split(b"\0")
        self.assertIn(b"scratch/nested/", paths)
        log = io.StringIO()
        copy_source_snapshot(self.source, self.repo, log)
        self.assertFalse((self.repo / "scratch/nested").exists())
        self.assertEqual((self.repo / "tracked.txt").read_text(), "current version")
        self.assertEqual((self.repo / "scratch/ordinary.txt").read_text(), "untracked source")
        self.assertEqual(log.getvalue().splitlines(), [
            "AH acquisition: skipping nested repository scratch/nested/"])

    def test_unexpected_directory_is_instrument_failure(self):
        directory = self.source / "unexpected"
        directory.mkdir()
        broken = self.source / "broken"
        broken.mkdir()
        (broken / ".git").mkdir()  # A marker alone is not a valid repository.
        repository = self.source / "repository"
        repository.mkdir()
        self.git("init", "-q", cwd=repository)
        # Inject Git output to prove both conditions are required: a valid
        # repository AND a trailing slash. Plain directories cannot disappear.
        for entry in (b"unexpected/", b"unexpected", b"broken/", b"repository"):
            with self.subTest(entry=entry):
                with mock.patch.object(subprocess, "check_output", return_value=entry + b"\0"):
                    reason = "instrument failure: unexpected source directory .*" + os.fsdecode(entry).rstrip("/")
                    with self.assertRaisesRegex(SystemExit, reason):
                        copy_source_snapshot(self.source, self.repo, io.StringIO())

