"""Cache controls use a synthetic staged bundle and never execute a weft binary."""
import atexit
from contextlib import redirect_stderr
import functools
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import stat
import sys
import tempfile
from unittest import mock

from test_check import BoundedCase
from harness_support import add_note, captured, phase
from test_checker_launcher import checker_arguments, load_checker


HERE = Path(__file__).resolve().parent
CHECKER = Path(os.environ.get("ISOLATION_CHECKER", HERE / "check.py"))
MARKER = ".weft-materialized.json"
PREFIX = "cache/bundled-plugins/weft-local"
V2_PREFIX = "cache/bundled-plugins-v2/weft-local"
CHECKER_SOURCE = Path("tools/check-runtime-isolation/check.py")

# This test-only exporter is compiled in a TEMPORARY repository. It calls the
# existing materializer digest, even during the red-first run before any new API
# exists. There is no Python implementation of the payload digest in fixtures.
EXPORTER = r'''package plugin
import (
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "fmt"
 "testing"
 "time"
 "wefthq.dev/weft/internal/plugin/bundled"
)
func TestIsolationIdentityFixture(t *testing.T) {
 name, manifest, inventory := bundledPluginFixture(t)
 files, err := stagedPluginFilePaths(name); if err != nil { t.Fatal(err) }
 original, err := bundled.FS.ReadFile("staged/weft-local/plugin.yaml"); if err != nil { t.Fatal(err) }
 var markers []materializedMarker
 for variant := 0; variant < 4; variant++ {
  inv := make(map[string]bundled.Entry)
  for key, value := range inventory { inv[key] = value }
  if variant != 0 {
   data := append(append([]byte{}, original...), []byte(fmt.Sprintf("\n# isolation variant %d\n", variant))...)
   sum := sha256.Sum256(data); key := "staged/weft-local/plugin.yaml"
   entry := inv[key]; entry.SHA256 = hex.EncodeToString(sum[:]); entry.SizeBytes = int64(len(data)); inv[key] = entry
  }
  full, _, err := bundledPayloadDigest(name, manifest, inv); if err != nil { t.Fatal(err) }
  checksums := make(map[string]string)
  for _, file := range files {
   if file == "staged/weft-local/bin/weft-local" {
    sha, _, err := bundledFileSHA256(file); if err != nil { t.Fatal(err) }; checksums[file] = sha
   } else { checksums[file] = inv[file].SHA256 }
  }
  markers = append(markers, materializedMarker{Version:manifest.Version, ContentDigest:full, LastUsedAt:time.Unix(1700000000,0).UTC(), Checksums:checksums})
 }
 raw, err := json.Marshal(markers); if err != nil { t.Fatal(err) }
 fmt.Println("ISOLATION_REFERENCE_JSON="+string(raw))
}
'''


def copy_repository(source, destination):
    def ignored(directory, names):
        excluded = {".git", ".lane", ".weft", ".aws", ".agents", ".codex", "__pycache__"}
        if Path(directory) == source:
            excluded.update(("weft", "weft-local"))
        return excluded.intersection(names)
    shutil.copytree(source, destination, ignore=ignored, symlinks=True)


def audited_manifest(root):
    """Record audited bytes and metadata without following any symlink."""
    result = {}

    def visit(path):
        metadata = path.lstat()
        digest = None
        if stat.S_ISREG(metadata.st_mode):
            descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
            with os.fdopen(descriptor, "rb") as stream:
                hasher = hashlib.sha256()
                for chunk in iter(lambda: stream.read(1 << 20), b""):
                    hasher.update(chunk)
                digest = hasher.hexdigest()
        elif stat.S_ISLNK(metadata.st_mode):
            digest = hashlib.sha256(os.fsencode(os.readlink(path))).hexdigest()
        result[path.relative_to(root).as_posix()] = (
            stat.S_IFMT(metadata.st_mode), stat.S_IMODE(metadata.st_mode),
            metadata.st_size, metadata.st_mtime_ns, digest)
        if stat.S_ISDIR(metadata.st_mode):
            for child in sorted(path.iterdir()):
                visit(child)

    visit(root)
    return result


def publish_fixture(repository, markers):
    record = {"version": 1, "repository": audited_manifest(repository), "markers": markers}
    (repository.parent / "fixture.json").write_text(json.dumps(record, sort_keys=True))


def fixture_environment(repository):
    manifest = repository.parent / "fixture.json"
    return {"ISOLATION_CACHE_FIXTURE": str(repository.parent),
            "ISOLATION_CACHE_FIXTURE_IDENTITY": hashlib.sha256(manifest.read_bytes()).hexdigest()}


def load_fixture_handle(directory, identity):
    try:
        base = Path(directory)
        if not base.is_absolute() or base != base.resolve():
            raise ValueError("noncanonical directory")
        data = (base / "fixture.json").read_bytes()
        if hashlib.sha256(data).hexdigest() != identity:
            raise ValueError("identity mismatch")
        record = json.loads(data)
        if not isinstance(record, dict) or set(record) != {"version", "repository", "markers"} or record["version"] != 1:
            raise ValueError("manifest schema")
        if not isinstance(record["markers"], list) or len(record["markers"]) != 4:
            raise ValueError("marker schema")
        repository = base / "repo"
        observed = json.loads(json.dumps(audited_manifest(repository)))
        if record["repository"] != observed:
            raise ValueError("repository mismatch")
        return repository, record["markers"]
    except (OSError, ValueError, TypeError, AssertionError) as error:
        raise AssertionError("fixture handle refused: " + str(error)) from error


_fixture_build_failure = None


@functools.lru_cache(maxsize=1)
def fixture_repository():
    global _fixture_build_failure
    if _fixture_build_failure is not None:
        raise AssertionError("fixture build failed (cached first failure)") from _fixture_build_failure
    with phase("fixture setup"):
        if "ISOLATION_CACHE_FIXTURE" in os.environ or "ISOLATION_CACHE_FIXTURE_IDENTITY" in os.environ:
            return load_fixture_handle(os.environ.get("ISOLATION_CACHE_FIXTURE", ""),
                                       os.environ.get("ISOLATION_CACHE_FIXTURE_IDENTITY", ""))
        # lru_cache only retains successful returns. Save the original failure
        # (including subprocess output) before giving it back to the first caller.
        try:
            return build_fixture_repository()
        except Exception as error:
            _fixture_build_failure = error
            raise


def fixture_probe():
    repository, _ = fixture_repository()
    return repository.parent / "runtime-isolation-probe"


def build_fixture_repository():
    scratch = tempfile.TemporaryDirectory(prefix="weft-cache-fixture-")
    atexit.register(scratch.cleanup)
    base = Path(scratch.name).resolve()
    repository = base / "repo"
    copy_repository(HERE.parents[1], repository)
    binary = repository / "internal/plugin/bundled/staged/weft-local/bin/weft-local"
    binary.write_bytes(b"synthetic runtime payload; never executed\n")
    binary.chmod(0o755)
    exporter = repository / "internal/plugin/isolation_identity_fixture_test.go"
    exporter.write_text(EXPORTER)
    home = base / "exporter-home"
    home.mkdir()
    environment = dict(os.environ, HOME=str(home), WEFT_RUNTIME_DIR="",
                       GOPROXY="off", GOSUMDB="off", PYTHONDONTWRITEBYTECODE="1")
    result = captured(["go", "test", "-trimpath", "-count=1", "-p", "1", "-parallel", "1",
                       "-run", "^TestIsolationIdentityFixture$", "-v", "./internal/plugin"],
                      environment, cwd=repository, timeout=120)
    try:
        if result.returncode:
            raise AssertionError(f"reference fixture prerequisite failed (exit {result.returncode})")
        line = next((line for line in result.stdout.splitlines() if line.startswith("ISOLATION_REFERENCE_JSON=")),
                    None)
        if line is None:
            raise AssertionError("reference fixture exporter did not emit ISOLATION_REFERENCE_JSON")
        markers = json.loads(line.partition("=")[2])
        # The probe embeds the same synthetic bundle used by the exporter.
        # Keep it beside the repository so nested controls can reuse it.
        load_checker(repository / CHECKER_SOURCE).build_probe(base)
        publish_fixture(repository, markers)
    except Exception as error:
        # captured() attaches the streams itself when the subprocess wait fails.
        add_note(error, f"STDOUT:\n{result.stdout}\nSTDERR:\n{result.stderr}")
        raise
    return repository, markers


class ProbeBuildTests(BoundedCase):
    def test_build_probe_passes_trimpath(self):
        checker = load_checker(CHECKER)
        with tempfile.TemporaryDirectory() as directory:
            with mock.patch.object(checker, "bounded_tool", return_value=mock.Mock(returncode=0)) as build:
                checker.build_probe(directory)
        build.assert_called_once()
        arguments = build.call_args.args[0]
        self.assertEqual(arguments[:2], ["go", "build"])
        self.assertIn("-trimpath", arguments)

    def test_build_probe_reuses_cache_across_repository_copies(self):
        scratch = self.scratch_directory("weft-probe-build-")
        first = Path(scratch.name).resolve() / "first"
        second = first.with_name("second")
        copy_repository(HERE.parents[1], first)
        # Force a first-copy compilation of the probe even with a warm shared
        # cache, while still reusing cached standard library and dependencies.
        source_file = first / "tools/check-runtime-isolation/probe/main.go"
        with source_file.open("a", encoding="utf-8") as source:
            source.write(f"\n// Probe cache test: {first.parent.name}\n")
        copy_repository(first, second)

        compiled = []
        for repository in (first, second):
            checker = load_checker(repository / CHECKER_SOURCE)
            bounded_tool = checker.bounded_tool

            def trace_build(arguments, *, env, **kwargs):
                result = bounded_tool(arguments, env=dict(env, GOFLAGS="-v"), **kwargs)
                compiled.append(result.stderr.splitlines())
                return result

            with mock.patch.object(checker, "bounded_tool", side_effect=trace_build):
                self.assertTrue(checker.build_probe(repository).is_file())

        self.assertIn("wefthq.dev/weft/tools/check-runtime-isolation/probe", compiled[0])
        self.assertEqual([name for name in compiled[1] if name.startswith("wefthq.dev/weft/")], [],
                         "second repository copy recompiled probe packages")


class CacheTests(BoundedCase):
    @classmethod
    def setUpClass(cls):
        cls.repository, cls.markers = fixture_repository()

    def setUp(self):
        scratch = self.scratch_directory("weft-cache-home-")
        self.home = Path(scratch.name).resolve()
        self.env = dict(os.environ, HOME=str(self.home), WEFT_RUNTIME_DIR="",
                        PYTHONDONTWRITEBYTECODE="1")
        self.cache = self.home / ".weft" / PREFIX
        self.cache.mkdir(parents=True)

    def use_private_repository(self):
        repository = self.home / "repo"
        copy_repository(self.repository, repository)
        self.repository = repository

    def entry(self, variant):
        marker = self.markers[variant]
        return self.cache / (marker["version"] + "-" + marker["content_digest"][:16])

    def prepare(self, variant):
        source = self.home / "prepared" / str(variant)
        staged = self.repository / "internal/plugin/bundled/staged/weft-local"
        shutil.copytree(staged, source)
        if variant:
            with (source / "plugin.yaml").open("ab") as stream:
                stream.write(f"\n# isolation variant {variant}\n".encode())
        (source / MARKER).write_text(json.dumps(self.markers[variant], indent=2))
        for directory, _, files in os.walk(source):
            Path(directory).chmod(0o755)
            for file in files:
                path = Path(directory) / file
                path.chmod(0o755 if path.relative_to(source).as_posix() == "bin/weft-local" else 0o644)
        return source

    def create(self, variant):
        source = self.prepare(variant)
        return f"shutil.copytree({str(source)!r}, {str(self.entry(variant))!r})\n"

    def plant(self, variant):
        shutil.copytree(self.prepare(variant), self.entry(variant))

    def check_cache(self, script, *, real_entry_point=False):
        # An override selects the checker source in mutation controls.
        source = CHECKER if os.environ.get("ISOLATION_CHECKER") else self.repository / CHECKER_SOURCE
        arguments = ([sys.executable, "-u", "-B", str(source)] if real_entry_point else
                     checker_arguments(source, fixture_probe()))
        result = self.captured([*arguments, sys.executable, "-c",
                                "import shutil,os,json; from pathlib import Path\n" + script], self.env)
        for line in (result.stdout + result.stderr).splitlines():
            if "weft_home_isolation_" in line or "command rc=" in line:
                print(line, flush=True)
        return result

    def finding(self, result, kind, path):
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(f"weft_home_isolation_{kind} path={path}", result.stderr)

    def foreign(self, result, kind, variant):
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(f"weft_home_isolation_foreign_cache change={kind}", result.stderr)
        self.assertIn("content_digest=" + self.markers[variant]["content_digest"], result.stderr)
        self.assertIn("tested_content_digest=" + self.markers[0]["content_digest"], result.stderr)
        self.assertIn("correlation=no-own-write+no-unattributable-cache-write", result.stderr)
        self.assertIn("writer=unproven excluded=true", result.stderr)

    def assert_observer_read_only(self, populated, *, real_entry_point=False):
        # Exercise the actual default-cache path, even if the caller uses an override.
        self.env.pop("WEFT_BUNDLED_PLUGIN_CACHE", None)
        self.env["WEFT_ISOLATION_DIAGNOSTICS"] = "1"
        root = self.home / ".weft"
        if populated:
            self.plant(0)
            self.plant(1)
        else:
            shutil.rmtree(root / "cache")
        (root / "runtime").mkdir()
        before = audited_manifest(root)
        result = self.check_cache("pass", real_entry_point=real_entry_point)
        after = audited_manifest(root)
        self.assertEqual(before, after, "checker changed audited HOME/.weft")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("reference=stable", result.stderr)
        self.assertIn("identity probe bundle-reference rc=0", result.stderr)
        if populated:
            self.assertIn("identity probe bundle-checksums rc=0", result.stderr)
        for phase in ("before", "after"):
            self.assertIn(f"cache_snapshot phase={phase} entries={2 if populated else 0} ", result.stderr)

    def test_observer_read_only_without_cache(self):
        # The Go materialization mutant must rebuild from the selected source.
        self.assert_observer_read_only(populated=False, real_entry_point=True)

    def test_observer_read_only_populated_cache(self):
        self.assert_observer_read_only(populated=True)

    def test_cache_own_digest_create_is_finding(self):
        result = self.check_cache(self.create(0))
        self.finding(result, "created", self.entry(0) / MARKER)
        self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)

    def test_cache_foreign_create_is_reported(self):
        self.foreign(self.check_cache(self.create(1)), "created", 1)

    def observe_cache_delta(self, change):
        checker = load_checker(self.repository / CHECKER_SOURCE)
        root = self.home / ".weft"
        observer = checker.CacheEvidence(root, self.repository, fixture_probe(), checker.probe_call,
                                         checker.metadata, checker.physical_directory, checker.changes)
        before = checker.snapshot(root)
        left = observer.capture(before, "before")
        change()
        after = checker.snapshot(root)
        right = observer.capture(after, "after")
        log = io.StringIO()
        with redirect_stderr(log):
            exclusions, _ = observer.exclusions(before, after, left, right)
        return exclusions, log.getvalue()

    def test_cache_v2_foreign_create_is_reported(self):
        self.cache = self.home / ".weft" / V2_PREFIX
        self.cache.mkdir(parents=True)
        exclusions, log = self.observe_cache_delta(lambda: self.plant(1))
        self.assertEqual(exclusions, {self.entry(1).relative_to(self.home / ".weft").as_posix()}, log)
        self.assertIn("weft_home_isolation_foreign_cache change=created", log)

    def test_cache_v2_own_write_vetoes_legacy_exclusion(self):
        v2 = self.home / ".weft" / V2_PREFIX
        v2.mkdir(parents=True)

        def change():
            self.plant(1)
            self.cache = v2
            self.plant(0)
            (self.entry(0) / MARKER).write_text("corrupt")

        exclusions, log = self.observe_cache_delta(change)
        self.assertIn("own_write=true unattributable_write=true exclusions=disabled", log)
        self.assertEqual(exclusions, set(), log)

    def test_cache_v2_lock_file_vetoes_legacy_exclusion(self):
        lock = (self.home / ".weft" / V2_PREFIX).with_suffix(".lock")
        lock.parent.mkdir(parents=True)

        def change():
            self.plant(1)
            lock.touch(mode=0o600)

        exclusions, log = self.observe_cache_delta(change)
        self.assertIn("own_write=false unattributable_write=true exclusions=disabled", log)
        self.assertEqual(exclusions, set(), log)

    def test_cache_foreign_marker_rewrite_is_reported(self):
        self.plant(1)
        path = self.entry(1) / MARKER
        script = (f"p=Path({str(path)!r}); info=p.stat(); m=json.loads(p.read_text()); "
                  "m['last_used_at']='2026-10-25T00:00:00Z'; p.write_text(json.dumps(m,indent=2)); "
                  "os.utime(p,ns=(info.st_atime_ns,info.st_mtime_ns))\n")
        self.foreign(self.check_cache(script), "modified", 1)

    def test_cache_foreign_content_rewrite_is_reported(self):
        self.plant(1)
        path = self.entry(1) / "bin/weft-local"
        self.foreign(self.check_cache(f"p=Path({str(path)!r}); p.write_bytes(p.read_bytes())\n"), "modified", 1)

    def test_cache_foreign_whole_entry_delete_is_reported(self):
        self.plant(1)
        self.foreign(self.check_cache(f"shutil.rmtree({str(self.entry(1))!r})\n"), "deleted", 1)

    def test_cache_own_write_disables_all_exclusions(self):
        for action in ("create", "marker", "content", "delete", "corrupt-marker"):
            with self.subTest(action=action):
                for variant in (0, 1):
                    shutil.rmtree(self.entry(variant), ignore_errors=True)
                    shutil.rmtree(self.home / "prepared" / str(variant), ignore_errors=True)
                if action != "create":
                    self.plant(0)
                own = self.entry(0) / MARKER
                kind = "modified"
                script = self.create(1)  # foreign first; own discovered later must veto it.
                if action == "create":
                    script += self.create(0)
                    kind = "created"
                elif action == "delete":
                    script += f"shutil.rmtree({str(self.entry(0))!r})\n"
                    kind = "deleted"
                else:
                    own = self.entry(0) / ("bin/weft-local" if action == "content" else MARKER)
                    body = "b'corrupt'" if action == "corrupt-marker" else "p.read_bytes()"
                    script += f"p=Path({str(own)!r}); p.write_bytes({body})\n"
                result = self.check_cache(script)
                self.finding(result, kind, own)
                # This assertion, not merely rc1, kills a correlation-only mutant.
                self.assertIn(f"weft_home_isolation_created path={self.entry(1) / MARKER}", result.stderr)
                self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)
                for variant in (0, 1):
                    shutil.rmtree(self.entry(variant), ignore_errors=True)
                    shutil.rmtree(self.home / "prepared" / str(variant), ignore_errors=True)

    def test_cache_unattributable_write_disables_all_exclusions(self):
        for defect in ("unreadable-marker", "invalid-marker", "aggregate", "binary", "asset", "name", "extra"):
            with self.subTest(defect=defect):
                for entry in self.cache.iterdir():
                    shutil.rmtree(entry)
                shutil.rmtree(self.home / "prepared", ignore_errors=True)
                source = self.prepare(2)
                marker_path = source / MARKER
                marker = json.loads(marker_path.read_text())
                if defect == "unreadable-marker":
                    marker_path.chmod(0)
                elif defect == "invalid-marker":
                    marker_path.write_text("{")
                elif defect == "aggregate":
                    marker["content_digest"] = "f" * 64
                    marker_path.write_text(json.dumps(marker))
                elif defect in ("binary", "asset"):
                    (source / ("bin/weft-local" if defect == "binary" else "plugin.yaml")).write_bytes(b"tampered")
                elif defect == "extra":
                    (source / "unknown").write_text("not declared")
                destination = self.entry(2)
                if defect == "aggregate":
                    destination = self.cache / (marker["version"] + "-" + marker["content_digest"][:16])
                if defect == "name":
                    destination = self.cache / (marker["version"] + "-" + "e" * 16)
                script = self.create(1) + f"shutil.copytree({str(source)!r}, {str(destination)!r})\n"
                # copytree must copy an unreadable marker before denying its read.
                if defect == "unreadable-marker":
                    marker_path.chmod(0o644)
                    script += f"Path({str(destination / MARKER)!r}).chmod(0)\n"
                result = self.check_cache(script)
                self.finding(result, "created", destination / MARKER)
                self.assertIn(f"weft_home_isolation_created path={self.entry(1) / MARKER}", result.stderr)
                self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)
                self.assertIn("weft_home_isolation_cache_unattributed", result.stderr)
                reason = {"unreadable-marker": "unreadable-marker", "invalid-marker": "invalid-marker",
                          "aggregate": "aggregate-digest-mismatch", "binary": "file-checksum-mismatch",
                          "asset": "file-checksum-mismatch", "name": "name-digest-mismatch",
                          "extra": "incomplete-entry"}[defect]
                self.assertIn("reason=" + reason, result.stderr)
                for path in (destination, self.entry(1)):
                    shutil.rmtree(path, ignore_errors=True)
                shutil.rmtree(self.home / "prepared")

    def test_cache_placeholder_disables_all_exclusions(self):
        self.use_private_repository()
        binary = self.repository / "internal/plugin/bundled/staged/weft-local/bin/weft-local"
        script = self.create(1)
        saved = binary.read_bytes()
        binary.unlink()
        try:
            # This probe must embed the placeholder-only bundle.
            result = self.check_cache(script, real_entry_point=True)
        finally:
            binary.write_bytes(saved)
            binary.chmod(0o755)
        self.finding(result, "created", self.entry(1) / MARKER)
        self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)
        self.assertIn("cache_exclusions=disabled reason=runtime-binary-absent", result.stderr)

    def test_cache_unknown_sibling_disables_all_exclusions(self):
        unknown = self.home / ".weft/cache/unknown"
        result = self.check_cache(self.create(1) + f"Path({str(unknown)!r}).write_text('unattributed')\n")
        self.finding(result, "created", unknown)
        self.assertIn(f"weft_home_isolation_created path={self.entry(1) / MARKER}", result.stderr)
        self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)

    def test_cache_operator_write_remains_a_finding(self):
        # auth.json is exempt (KB de517153); any other operator write is still a finding.
        config = self.home / ".weft/config.json"
        result = self.check_cache(self.create(1) + f"Path({str(config)!r}).write_text('synthetic fixture')\n")
        self.finding(result, "created", config)
        self.assertIn("weft_home_isolation_foreign_cache change=created", result.stderr)

    def test_cache_partial_delete_disables_all_exclusions(self):
        self.plant(2)
        deleted = self.entry(2) / "bin/weft-local"
        result = self.check_cache(self.create(1) + f"Path({str(deleted)!r}).unlink()\n")
        self.finding(result, "deleted", deleted)
        self.assertIn(f"weft_home_isolation_created path={self.entry(1) / MARKER}", result.stderr)
        self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)

    def test_cache_foreign_preserves_nonzero_command_status(self):
        result = self.check_cache(self.create(1) + "raise SystemExit(7)\n")
        self.assertEqual(result.returncode, 7, result.stdout + result.stderr)
        self.assertIn("weft_home_isolation_foreign_cache", result.stderr)

    def test_cache_reference_change_disables_all_exclusions(self):
        self.use_private_repository()
        binary = self.repository / "internal/plugin/bundled/staged/weft-local/bin/weft-local"
        saved = binary.read_bytes()
        try:
            result = self.check_cache(self.create(1) + f"Path({str(binary)!r}).write_bytes(b'changed staged reference')\n")
        finally:
            binary.write_bytes(saved)
            binary.chmod(0o755)
        self.finding(result, "created", self.entry(1) / MARKER)
        self.assertIn("reference-changed", result.stderr)
        self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)

    def test_cache_known_limit_leaked_non_tree_fixture_is_foreign(self):
        self.foreign(self.check_cache(self.create(1)), "created", 1)

    def test_cache_known_limit_prune_without_own_materialization_is_foreign(self):
        self.plant(1)
        self.foreign(self.check_cache(f"shutil.rmtree({str(self.entry(1))!r})\n"), "deleted", 1)

    def test_cache_unchanged_own_entry_does_not_veto_foreign(self):
        self.plant(0)
        self.foreign(self.check_cache(self.create(1)), "created", 1)

    def test_cache_unchanged_corrupt_entry_does_not_veto_foreign(self):
        self.plant(2)
        (self.entry(2) / MARKER).write_text("{")
        self.foreign(self.check_cache(self.create(1)), "created", 1)

    def test_cache_shared_parent_chmod_disables_all_exclusions(self):
        result = self.check_cache(self.create(1) + f"Path({str(self.cache)!r}).chmod(0o700)\n")
        self.finding(result, "modified", self.cache)
        self.assertIn(f"weft_home_isolation_created path={self.entry(1) / MARKER}", result.stderr)
        self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)

    def test_cache_marker_rewrite_does_not_excuse_parent_timestamp(self):
        self.plant(1)
        path = self.entry(1) / MARKER
        result = self.check_cache(f"p=Path({str(path)!r}); p.write_bytes(p.read_bytes()); "
                                  f"p=Path({str(self.cache)!r}); os.utime(p,ns=(1,1))\n")
        self.finding(result, "modified", path)
        self.assertNotIn("weft_home_isolation_foreign_cache", result.stderr)

    def test_cache_foreign_creation_explains_only_empty_scaffolding(self):
        script = self.create(1)
        shutil.rmtree(self.home / ".weft")
        script = f"Path({str(self.cache)!r}).mkdir(parents=True)\n" + script
        self.foreign(self.check_cache(script), "created", 1)


class CacheMutationTests(BoundedCase):
    def mutation(self, label, old, new, control, expected,
                 source_relative="tools/check-runtime-isolation/cache_evidence.py"):
        with self.phase("mutation setup"):
            repository, _ = fixture_repository()
            scratch = self.scratch_directory("weft-cache-mutation-")
            mutant = Path(scratch.name).resolve() / "repo"
            copy_repository(repository, mutant)
            source = mutant / source_relative
            original = source.read_bytes()
            text = original.decode()
            self.assertEqual(text.count(old), 1, "mutation did not identify exactly one site")
            changed = text.replace(old, new)
            self.assertNotEqual(changed, text, "mutation did not apply")
            environment = dict(os.environ, HOME=scratch.name, WEFT_RUNTIME_DIR="",
                               ISOLATION_CHECKER=str(mutant / CHECKER_SOURCE),
                               **fixture_environment(repository))
            arguments = [sys.executable, "-u", "-B", str(HERE / "test_check.py"), "-v", control]
            def restore():
                if source.read_bytes() != original:
                    source.write_bytes(original)
            # A failure during the explicit restoration still has an independent
            # cleanup phase before the temporary repository is removed.
            self.addCleanup(restore)
        try:
            with self.phase("mutant child"):
                source.write_text(changed)
                refused = self.captured(arguments, environment)
        finally:
            with self.phase("source restore"):
                restore()
        self.assertEqual(refused.returncode, 1, refused.stdout + refused.stderr)
        self.assertIn(expected, refused.stderr)
        self.assertNotIn("ERROR:", refused.stderr)
        with self.phase("restored child"):
            restored = self.captured(arguments, environment)
        self.assertEqual(restored.returncode, 0, restored.stdout + restored.stderr)
        for line in refused.stderr.splitlines():
            if "IMMEDIATE FAILURE:" in line or "AssertionError:" in line:
                print(f"MUTATION {label}: {line[:240]}", flush=True)
        print(f"cache_mutation name={label} mutant_test_rc={refused.returncode} "
              f"restored_test_rc={restored.returncode}", flush=True)

    def test_materializing_probe_mutant_is_caught(self):
        self.mutation("materializing-probe", '\tif operation == "bundle-reference" {\n',
                      '\tif operation == "bundle-reference" {\n'
                      '\t\tif _, err := plugin.MaterializeBundled(nil); err != nil { return err }\n',
                      "CacheTests.test_observer_read_only_without_cache",
                      "checker changed audited HOME/.weft",
                      "tools/check-runtime-isolation/probe/bundle.go")

    def test_all_cache_foreign_mutant_is_caught(self):
        self.mutation("all-cache-foreign", "        if not enabled:\n            return set(), 0",
                      "        return {'cache'}, 0  # all cache writes foreign mutant",
                      "CacheTests.test_cache_own_digest_create_is_finding", "AssertionError: 0 != 1")

    def test_correlation_guard_mutant_is_caught(self):
        self.mutation("correlation-disabled", "enabled = stable and not own and not unattributable  # correlation guard",
                      "enabled = stable  # correlation disabled mutant",
                      "CacheTests.test_cache_own_write_disables_all_exclusions",
                      "AssertionError: 'weft_home_isolation_created path=")


if __name__ == "__main__":
    import unittest
    unittest.main()
