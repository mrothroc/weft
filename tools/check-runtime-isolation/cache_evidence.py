"""Bounded content proof for exact cache entries; no payload digest implementation.

KB bb3495e4: any observed own or unattributable cache write vetoes ALL cache
exclusions. This is a final-state projection, not causal writer authentication.
"""
from datetime import datetime
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import sys
import time


PREFIXES = ("cache/bundled-plugins/weft-local", "cache/bundled-plugins-v2/weft-local")
STAGED = "staged/weft-local/"
MARKER = ".weft-materialized.json"
BINARY = "bin/weft-local"
HEX = re.compile(r"[0-9a-f]{64}\Z")
FILE_FLAGS = os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK
MAX_MARKER = 1 << 20
MAX_FILES = 4096
MAX_PATH_BYTES = 4096
MAX_PATH_COMPONENTS = 64
MAX_ENTRIES = 256
MAX_BYTES = 1 << 30
MAX_SECONDS = 60


class EntryFailure(Exception):
    pass


class Budget:
    def __init__(self):
        self.started = time.monotonic()
        self.bytes = 0

    def consume(self, size=0):
        self.bytes += size
        if self.bytes > MAX_BYTES or time.monotonic() - self.started > MAX_SECONDS:
            raise EntryFailure("evidence-budget")


def closed_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate key")
        result[key] = value
    return result


def entry_root(path):
    parts = path.split("/")
    return "/".join(parts[:4]) if len(parts) >= 4 and "/".join(parts[:3]) in PREFIXES else None


def kind(path, before, after):
    return "created" if path not in before else "deleted" if path not in after else "modified"


class CacheEvidence:
    def __init__(self, root, repository, probe, call, metadata, physical_directory, changes):
        self.root, self.repository, self.probe = root, repository, probe
        self.call, self.metadata = call, metadata
        self.physical_directory, self.changes = physical_directory, changes
        self.reference = call(probe, "bundle-reference", root)
        reference = self.reference
        if (not isinstance(reference, dict) or reference.get("protocol_version") != 1 or reference.get("name") != "weft-local" or
                not isinstance(reference.get("available"), bool) or
                not isinstance(reference.get("max_aggregate_bytes"), int) or
                reference["max_aggregate_bytes"] <= 0):
            raise OSError("invalid bundle reference protocol")
        self.cap = reference["max_aggregate_bytes"]
        if reference["available"]:
            if not HEX.fullmatch(reference.get("content_digest", "")) or not self.reference_stable():
                raise OSError("bundle reference does not match physical staged inputs")
            print("weft home isolation cache_exclusions=pending-correlation", file=sys.stderr)
        else:
            if reference.get("reason") != "runtime-binary-absent":
                raise OSError("invalid unavailable bundle reference")
            print("weft home isolation cache_exclusions=disabled reason=runtime-binary-absent", file=sys.stderr)

    def read_file(self, root, relative, raw, budget, limit, keep=False, marker=False):
        """Pin each physical ancestor and file to the original metadata snapshot."""
        budget.consume()
        path = Path(relative)
        try:
            parent = self.physical_directory(root / path.parent)
            try:
                fd = os.open(path.name, FILE_FLAGS, dir_fd=parent)
            finally:
                os.close(parent)
        except OSError as error:
            raise EntryFailure("unreadable-marker" if marker else "incomplete-entry") from error
        try:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_uid != os.getuid():
                raise EntryFailure("unsupported-entry")
            if marker and not stat.S_IMODE(info.st_mode) & 0o444:
                raise EntryFailure("unreadable-marker")
            if self.metadata(info) != raw.get(relative):
                raise EntryFailure("snapshot-race")
            if info.st_size > limit:
                raise EntryFailure("evidence-budget")
            hasher, data, size = hashlib.sha256(), bytearray(), 0
            while size < info.st_size:
                budget.consume()
                amount = min(1 << 20, info.st_size - size, MAX_BYTES - budget.bytes)
                if amount <= 0:
                    raise EntryFailure("evidence-budget")
                block = os.read(fd, amount)
                if not block:
                    raise EntryFailure("snapshot-race")
                size += len(block)
                budget.consume(len(block))
                if size > limit:
                    raise EntryFailure("evidence-budget")
                hasher.update(block)
                if keep:
                    data.extend(block)
            if self.metadata(os.fstat(fd)) != raw.get(relative):
                raise EntryFailure("snapshot-race")
            # Check the path binding again, not just the still-open old inode.
            parent = self.physical_directory(root / path.parent)
            try:
                rebound = os.stat(path.name, dir_fd=parent, follow_symlinks=False)
            finally:
                os.close(parent)
            if self.metadata(rebound) != raw.get(relative):
                raise EntryFailure("snapshot-race")
            return hasher.hexdigest(), bytes(data)
        finally:
            os.close(fd)

    def reference_stable(self):
        root = self.repository / "internal/plugin/bundled"
        expected = self.reference.get("source_checksums", {})
        try:
            raw = self.source_snapshot(root)
            actual_files = {path for path, info in raw.items() if stat.S_ISREG(info[3])}
            if actual_files != set(expected):
                return False
            budget = Budget()
            for path, checksum in expected.items():
                if self.read_file(root, path, raw, budget, self.cap)[0] != checksum:
                    return False
            return self.source_snapshot(root) == raw
        except (OSError, EntryFailure):
            return False

    def source_snapshot(self, root):
        """Only inventory and the exact staged bundle are reference inputs."""
        result = {}
        def visit(relative):
            fd = self.physical_directory(root / relative)
            try:
                result[relative] = self.metadata(os.fstat(fd))
                for name in sorted(os.listdir(fd)):
                    if not relative and name not in ("inventory.json", "staged"):
                        continue
                    path = relative + "/" + name if relative else name
                    if relative == "staged" and name != "weft-local":
                        continue
                    info = os.stat(name, dir_fd=fd, follow_symlinks=False)
                    result[path] = self.metadata(info)
                    if stat.S_ISDIR(info.st_mode):
                        visit(path)
                    elif not stat.S_ISREG(info.st_mode):
                        raise OSError("unsupported reference input")
            finally:
                os.close(fd)
        visit("")
        return result

    def capture(self, raw, phase):
        evidence, budget = {}, Budget()
        roots = sorted(path for path in raw if entry_root(path) == path)
        for index, path in enumerate(roots):
            try:
                if index >= MAX_ENTRIES:
                    raise EntryFailure("evidence-budget")
                budget.consume()
                evidence[path] = self.validate_entry(path, raw, budget)
            except (EntryFailure, ValueError, TypeError, KeyError, UnicodeError, RecursionError) as error:
                reason = str(error) if isinstance(error, EntryFailure) else "invalid-marker"
                evidence[path] = {"valid": False, "reason": reason}
        elapsed = time.monotonic() - budget.started
        self.last_stats = {"entries": len(roots), "bytes_read": budget.bytes, "elapsed_seconds": elapsed,
                           "limit_bytes": MAX_BYTES, "limit_seconds": MAX_SECONDS}
        print(f"weft_home_isolation_cache_snapshot phase={phase} entries={len(roots)} "
              f"bytes_read={budget.bytes} elapsed_seconds={elapsed:.6f} "
              f"limit_bytes={MAX_BYTES} limit_seconds={MAX_SECONDS}", file=sys.stderr)
        return evidence

    def validate_entry(self, entry, raw, budget):
        name = entry.rsplit("/", 1)[1]
        if name.startswith(".") or not re.fullmatch(r"[^/]+-[0-9a-f]{16}", name):
            raise EntryFailure("unsupported-entry")
        if not stat.S_ISDIR(raw[entry][3]):
            raise EntryFailure("unsupported-entry")
        marker_path = entry + "/" + MARKER
        if marker_path not in raw:
            raise EntryFailure("missing-marker")
        _, data = self.read_file(self.root, marker_path, raw, budget, MAX_MARKER, True, True)
        try:
            marker = json.loads(data, object_pairs_hook=closed_object)
        except (ValueError, UnicodeError, RecursionError) as error:
            raise EntryFailure("invalid-marker") from error
        if (not isinstance(marker, dict) or set(marker) != {"version", "content_digest", "last_used_at", "checksums"} or
                not isinstance(marker["version"], str) or not marker["version"] or
                not isinstance(marker["content_digest"], str) or not HEX.fullmatch(marker["content_digest"]) or
                not isinstance(marker["last_used_at"], str) or
                not isinstance(marker["checksums"], dict) or not 0 < len(marker["checksums"]) <= MAX_FILES):
            raise EntryFailure("invalid-marker")
        # A timestamp is schema data, never writer evidence.
        try:
            if datetime.fromisoformat(marker["last_used_at"].replace("Z", "+00:00")).tzinfo is None:
                raise ValueError("missing timezone")
        except ValueError as error:
            raise EntryFailure("invalid-marker") from error
        if name != marker["version"] + "-" + marker["content_digest"][:16]:
            raise EntryFailure("name-digest-mismatch")
        files, directories = {}, {entry}
        for path, checksum in marker["checksums"].items():
            budget.consume()
            if (not path.startswith(STAGED) or "\\" in path or "\x00" in path or
                    not isinstance(checksum, str) or not HEX.fullmatch(checksum)):
                raise EntryFailure("invalid-marker")
            relative = path[len(STAGED):]
            if len(relative.encode()) > MAX_PATH_BYTES:
                raise EntryFailure("invalid-marker")
            components = relative.split("/")
            if (len(components) > MAX_PATH_COMPONENTS or
                    any(part in ("", ".", "..") for part in components) or relative == MARKER):
                raise EntryFailure("invalid-marker")
            destination = entry + "/" + relative
            files[destination] = checksum
            parent = destination.rpartition("/")[0]
            while parent != entry:
                budget.consume()
                directories.add(parent)
                parent = parent.rpartition("/")[0]
        observed = {path for path in raw if path == entry or path.startswith(entry + "/")}
        if observed != set(files) | directories | {marker_path} or entry + "/" + BINARY not in files:
            raise EntryFailure("incomplete-entry")
        payload_bytes, manifest = 0, None
        for path, checksum in sorted(files.items()):
            is_manifest = path == entry + "/plugin.yaml"
            actual, content = self.read_file(self.root, path, raw, budget,
                                             min(self.cap, MAX_MARKER) if is_manifest else self.cap,
                                             keep=is_manifest)
            payload_bytes += raw[path][2]
            if payload_bytes > self.cap:
                raise EntryFailure("evidence-budget")
            if actual != checksum:
                raise EntryFailure("file-checksum-mismatch")
            expected_mode = 0o755 if path == entry + "/" + BINARY else 0o644
            if stat.S_IMODE(raw[path][3]) != expected_mode:
                raise EntryFailure("unsupported-entry")
            if is_manifest:
                manifest = content.decode("utf-8")
        if manifest is None or stat.S_IMODE(raw[marker_path][3]) != 0o644:
            raise EntryFailure("unsupported-entry")
        request = {"checksums": marker["checksums"], "manifest": manifest}
        if len(json.dumps(request).encode()) > 2 << 20:
            raise EntryFailure("evidence-budget")
        budget.consume()
        validation = self.call(self.probe, "bundle-checksums", self.root, request)
        if not isinstance(validation, dict) or not isinstance(validation.get("valid"), bool):
            raise OSError("invalid bundle validation protocol")
        if not validation.get("valid"):
            raise EntryFailure(validation.get("reason", "invalid-marker"))
        if validation["digest"] != marker["content_digest"]:
            raise EntryFailure("aggregate-digest-mismatch")
        if validation["version"] != marker["version"]:
            raise EntryFailure("manifest-mismatch")
        for directory in sorted(directories):
            budget.consume()
            fd = self.physical_directory(self.root / directory)
            try:
                info = os.fstat(fd)
                if self.metadata(info) != raw[directory]:
                    raise EntryFailure("snapshot-race")
                if stat.S_IMODE(info.st_mode) != 0o755 or info.st_uid != os.getuid():
                    raise EntryFailure("unsupported-entry")
                expected = {path.rsplit("/", 1)[1] for path in observed if path.rpartition("/")[0] == directory}
                if set(os.listdir(fd)) != expected:
                    raise EntryFailure("snapshot-race")
            finally:
                os.close(fd)
        if self.read_file(self.root, marker_path, raw, budget, MAX_MARKER, True, True)[1] != data:
            raise EntryFailure("snapshot-race")
        # A payload read early in the entry must still have its original binding
        # after the OTHER files and Go reduction have been observed. Directory
        # timestamps alone cannot reveal an in-place payload rewrite.
        plugin_path = entry.rpartition("/")[0]
        cache_path = plugin_path.rpartition("/")[0]
        bindings = observed | {"", "cache", cache_path, plugin_path}
        for path in sorted(bindings):
            budget.consume()
            try:
                parent = self.physical_directory(self.root / Path(path).parent if path else self.root)
                try:
                    info = os.stat(Path(path).name, dir_fd=parent, follow_symlinks=False) if path else os.fstat(parent)
                finally:
                    os.close(parent)
            except OSError as error:
                raise EntryFailure("snapshot-race") from error
            if self.metadata(info) != raw.get(path):
                raise EntryFailure("snapshot-race")
        return {"valid": True, "digest": marker["content_digest"], "version": marker["version"],
                "checksums": marker["checksums"], "binary_sha256": files[entry + "/" + BINARY]}

    def exclusions(self, before, after, left, right):
        raw = {path for path in before.keys() | after.keys() if before.get(path) != after.get(path)}
        roots = {entry_root(path) for path in raw if entry_root(path) is not None}
        reference = self.reference
        own_paths = set()
        if reference["available"]:
            name = reference["version"] + "-" + reference["content_digest"][:16]
            own_paths = {prefix + "/" + name for prefix in PREFIXES}
        own = bool(roots & own_paths)
        tentative, explained, reports, failures = set(), set(), [], []
        for entry in sorted(roots):
            observations = [view[entry] for snap, view in ((before, left), (after, right)) if entry in snap]
            valid = observations and all(item.get("valid") for item in observations)
            reason = next((item.get("reason", "unsupported-entry") for item in observations if not item.get("valid")), None)
            if valid and len(observations) == 2 and observations[0] != observations[1]:
                valid, reason = False, "changed-identity"
            if not valid:
                failures.append((entry, reason or "unsupported-entry"))
                continue
            identity = observations[0]
            explained.add(entry)
            if reference["available"] and identity["digest"] == reference["content_digest"]:
                own = True
                continue
            tentative.add(entry)
            change = kind(entry, before, after)
            descendants = {p for p in raw if p.startswith(entry + "/")}
            proof = ("create/full-after" if change == "created" else "delete/full-before" if change == "deleted" else
                     "marker-rewrite/full-before+after" if descendants <= {entry + "/" + MARKER} else
                     "content-rewrite/full-before+after")
            reports.append((entry, change, proof, identity))
        unattributable = bool(failures) or any(path == "cache" or path.startswith("cache/")
                                              for path in self.changes(before, after, explained))
        stable = reference["available"] and self.reference_stable()
        enabled = stable and not own and not unattributable  # correlation guard
        reasons = (["reference-unavailable"] if not reference["available"] else
                   ["reference-changed"] if not stable else [])
        reasons += [name for flag, name in ((own, "own-write"), (unattributable, "unattributable-write")) if flag]
        print(f"weft_home_isolation_cache_correlation reference={'stable' if stable else 'changed' if reference['available'] else 'unavailable'} "
              f"own_write={str(own).lower()} unattributable_write={str(unattributable).lower()} "
              f"exclusions={'enabled' if enabled else 'disabled'} reasons={','.join(reasons) or 'none'}", file=sys.stderr)
        for entry, reason in failures:
            print(f"weft_home_isolation_cache_unattributed change={kind(entry, before, after)} "
                  f"path={json.dumps(str(self.root / entry))} reason={reason} excluded=false", file=sys.stderr)
        if not enabled:
            return set(), 0
        for entry, change, proof, identity in reports:
            binary = identity["binary_sha256"]
            relation = "same" if binary == reference["binary_sha256"] else "different"
            observation = "after" if change == "created" else "before" if change == "deleted" else "before+after"
            print(f"weft_home_isolation_foreign_cache change={change} path={json.dumps(str(self.root / entry))} "
                  f"proof={proof} content_digest={identity['digest']} tested_content_digest={reference['content_digest']} "
                  f"binary_sha256={binary} tested_binary_sha256={reference['binary_sha256']} binary_relation={relation} "
                  f"integrity=all-files+aggregate+name observation={observation} "
                  "correlation=no-own-write+no-unattributable-cache-write writer=unproven excluded=true", file=sys.stderr)
        return tentative, len(reports)
