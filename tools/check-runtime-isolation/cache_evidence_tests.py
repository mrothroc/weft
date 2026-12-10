"""Deterministic race, budget and content-read-boundary controls."""
import json
import os
from pathlib import Path
from unittest.mock import patch

import cache_evidence
from cache_tests import CacheTests, fixture_probe, fixture_repository, CHECKER_SOURCE, MARKER
from test_check import BoundedCase
from test_checker_launcher import load_checker


class CacheEvidenceTests(BoundedCase):
    @classmethod
    def setUpClass(cls):
        cls.repository, cls.markers = fixture_repository()

    setUp = CacheTests.setUp
    entry = CacheTests.entry
    prepare = CacheTests.prepare
    plant = CacheTests.plant

    def observer(self):
        checker = load_checker(self.repository / CHECKER_SOURCE)
        probe = fixture_probe()
        observer = checker.CacheEvidence(self.home / ".weft", self.repository, probe, checker.probe_call,
                                         checker.metadata, checker.physical_directory, checker.changes)
        return checker, observer

    def test_payload_rewritten_after_hashing_invalidates_entire_cache_proof(self):
        self.plant(1)
        checker, observer = self.observer()
        root = self.home / ".weft"
        before = checker.snapshot(root)
        left = observer.capture(before, "before")
        payload = self.entry(1) / "bin/weft-local"
        payload.write_bytes(payload.read_bytes())
        self.plant(2)
        after = checker.snapshot(root)
        real_call = observer.call
        def interleave(binary, operation, directory, evidence=None):
            if operation == "bundle-checksums":
                payload.write_bytes(payload.read_bytes())
            return real_call(binary, operation, directory, evidence)
        with patch.object(observer, "call", side_effect=interleave):
            right = observer.capture(after, "after")
        relative = self.entry(1).relative_to(root).as_posix()
        self.assertFalse(right[relative]["valid"])
        self.assertEqual(right[relative]["reason"], "snapshot-race")
        excluded, count = observer.exclusions(before, after, left, right)
        self.assertEqual((excluded, count), (set(), 0))
        differences = checker.changes(before, after, excluded)
        self.assertIn(payload.relative_to(root).as_posix(), differences)
        self.assertIn((self.entry(2) / MARKER).relative_to(root).as_posix(), differences)

    def test_content_reads_do_not_open_auth_workers_or_ordinary_files(self):
        self.plant(1)
        root = self.home / ".weft"
        (root / "auth.json").write_text("synthetic fixture")
        (root / "ordinary").write_text("synthetic fixture")
        workers = root / "runtime/workers"
        workers.mkdir(parents=True)
        (workers / "never-open").write_text("synthetic fixture")
        checker, observer = self.observer()
        real_open, real_stat = os.open, os.stat
        def guarded_open(path, *args, **kwargs):
            if isinstance(path, (str, bytes, Path)):
                self.assertFalse({"auth.json", "ordinary", "workers", "never-open"}.intersection(Path(path).parts))
            return real_open(path, *args, **kwargs)
        def guarded_stat(path, *args, **kwargs):
            if isinstance(path, (str, bytes, Path)):
                self.assertNotIn("workers", Path(path).parts)
            return real_stat(path, *args, **kwargs)
        with patch.object(os, "open", side_effect=guarded_open), patch.object(os, "stat", side_effect=guarded_stat):
            raw = checker.snapshot(root)
            evidence = observer.capture(raw, "read-boundary")
        self.assertTrue(all(item["valid"] for item in evidence.values()), evidence)

    def test_exhausted_budget_never_grants_an_exclusion(self):
        self.plant(1)
        checker, observer = self.observer()
        raw = checker.snapshot(self.home / ".weft")
        with patch.object(cache_evidence, "MAX_BYTES", 1):
            evidence = observer.capture(raw, "budget")
        self.assertEqual(next(iter(evidence.values())), {"valid": False, "reason": "evidence-budget"})
        self.assertLessEqual(observer.last_stats["bytes_read"], 1)

    def test_probe_infrastructure_failure_is_not_a_marker_finding(self):
        self.plant(1)
        checker, observer = self.observer()
        raw = checker.snapshot(self.home / ".weft")
        with patch.object(observer, "call", side_effect=OSError("probe infrastructure refused")):
            with self.assertRaisesRegex(OSError, "probe infrastructure refused"):
                observer.capture(raw, "probe-refusal")

    def test_checksum_path_is_bounded_before_ancestor_expansion(self):
        self.plant(1)
        checker, observer = self.observer()
        marker = dict(self.markers[1], checksums=dict(self.markers[1]["checksums"]))
        for relative in ("x/" * 65 + "file", "x" * 4097):
            with self.subTest(length=len(relative)):
                key = "staged/weft-local/" + relative
                marker["checksums"][key] = "a" * 64
                (self.entry(1) / MARKER).write_text(json.dumps(marker))
                evidence = observer.capture(checker.snapshot(self.home / ".weft"), "path-bound")
                self.assertEqual(next(iter(evidence.values())), {"valid": False, "reason": "invalid-marker"})
                del marker["checksums"][key]
