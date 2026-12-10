"""Real-sized 13-entry measurement, constructed exclusively in synthetic HOME."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import tempfile

import check as checker
from test_check import BoundedCase


class CacheOverheadTests(BoundedCase):
    def test_thirteen_entry_snapshot_budget(self):
        with tempfile.TemporaryDirectory(prefix="weft-cache-corpus-") as scratch:
            home = Path(scratch).resolve()
            root = home / ".weft"
            repository = Path(__file__).resolve().parents[2]
            probe = checker.build_probe(home)
            observer = checker.CacheEvidence(root, repository, probe, checker.probe_call,
                                             checker.metadata, checker.physical_directory, checker.changes)
            reference = observer.reference
            self.assertTrue(reference["available"], "measurement requires the real staged binary; run `make build` first")
            staged = repository / "internal/plugin/bundled/staged/weft-local"
            original = (staged / "plugin.yaml").read_bytes()
            cache = root / "cache/bundled-plugins-v2/weft-local"
            cache.mkdir(parents=True)
            for index in range(13):
                data = original + f"\n# measured corpus variant {index}\n".encode()
                checksums = dict(reference["checksums"])
                checksums["staged/weft-local/plugin.yaml"] = hashlib.sha256(data).hexdigest()
                identity = checker.probe_call(probe, "bundle-checksums", root,
                                              {"checksums": checksums, "manifest": data.decode()})
                self.assertTrue(identity["valid"], identity)
                entry = cache / (reference["version"] + "-" + identity["digest"][:16])
                shutil.copytree(staged, entry)
                (entry / "plugin.yaml").write_bytes(data)
                (entry / ".weft-materialized.json").write_text(json.dumps({
                    "version": reference["version"], "content_digest": identity["digest"],
                    "last_used_at": "2026-10-25T00:00:00Z", "checksums": checksums}))
                for directory, _, files in os.walk(entry):
                    Path(directory).chmod(0o755)
                    for name in files:
                        path = Path(directory) / name
                        path.chmod(0o755 if path.relative_to(entry).as_posix() == "bin/weft-local" else 0o644)
            for phase in ("before", "after"):
                raw = checker.snapshot(root)
                evidence = observer.capture(raw, "corpus-" + phase)
                self.assertEqual(len(evidence), 13)
                self.assertTrue(all(item["valid"] for item in evidence.values()), evidence)
                stats = observer.last_stats
                self.assertLess(stats["elapsed_seconds"], stats["limit_seconds"])
                self.assertLess(stats["bytes_read"], stats["limit_bytes"])
                print("cache_corpus_measurement " + json.dumps(dict(stats, phase=phase,
                      binary_bytes=(staged / "bin/weft-local").stat().st_size,
                      source="tested-tree-staged-bundle", home="synthetic"), sort_keys=True), flush=True)
