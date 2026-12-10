#!/usr/bin/env python3
"""Prepare a disposable linked source checkout; never install or mutate the input.
Usage: python3 prepare.py INPUT EMPTY_TEMP_ROOT [REVISION]
The optional revision is for reviewer controls. Default copies tracked/current files.
Git-listed trailing-slash nested repositories are logged and skipped: snapshot
commits would retain only gitlinks, not their build inputs. Other directory entries
are instrument failures.
"""
import hashlib
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import sys
import time

from snapshot import copy_source_snapshot

started = time.monotonic()
source, root = (Path(p).resolve() for p in sys.argv[1:3])
if source == root or source in root.parents or any(root.iterdir()):
    raise SystemExit("instrument failure: destination must be an empty independent temp directory")
root.relative_to(Path(os.environ.get("TMPDIR", "/tmp")).resolve())
def output(args, cwd=source, env=None):
    return subprocess.check_output(args, cwd=cwd, env=env, text=True).strip()

module_cache = Path(output(["go", "env", "GOMODCACHE"]))
env = {"PATH": os.environ["PATH"], "GOTOOLCHAIN": "auto", "CGO_ENABLED": "0",
       "HOME": str(root / "home"), "GOPATH": str(root / "go"),
       "GOMODCACHE": str(root / "modules"), "GOCACHE": str(root / "build-cache"),
       "GOENV": "off", "GOBIN": str(root / "bin"),
       "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
       "GIT_AUTHOR_NAME": "AH fixture", "GIT_AUTHOR_EMAIL": "ah@example.invalid",
       "GIT_COMMITTER_NAME": "AH fixture", "GIT_COMMITTER_EMAIL": "ah@example.invalid"}
# Keep scheduling limits while isolating build flags and every mutable cache.
# With GOENV disabled and GOFLAGS absent, Go's default -p follows GOMAXPROCS.
if "GOMAXPROCS" in os.environ:
    env["GOMAXPROCS"] = os.environ["GOMAXPROCS"]
for key, leaf in [("TMPDIR", "tmp"), ("WEFT_BUNDLED_PLUGIN_CACHE", "bundled"),
                  ("XDG_CONFIG_HOME", "config"), ("XDG_CACHE_HOME", "cache"),
                  ("XDG_DATA_HOME", "data"), ("XDG_STATE_HOME", "state"),
                  ("XDG_RUNTIME_DIR", "runtime")]:
    env[key] = str(root / leaf)
for key in ("HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "GOBIN", "TMPDIR",
            "WEFT_BUNDLED_PLUGIN_CACHE", "XDG_CONFIG_HOME", "XDG_CACHE_HOME",
            "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"):
    Path(env[key]).mkdir(parents=True, exist_ok=True)
repo, work = root / "repository", root / "source"
def run(args, cwd=root, command_env=env):
    subprocess.run(args, cwd=cwd, env=command_env, check=True)
if len(sys.argv) == 4:
    run(["git", "clone", "--no-hardlinks", "--no-checkout", str(source), str(repo)])
    revision = output(["git", "rev-parse", sys.argv[3]], repo, env)
else:
    repo.mkdir()
    copy_source_snapshot(source, repo, sys.stdout)
    run(["git", "init", "-q", str(repo)])
    run(["git", "-c", "core.hooksPath=/dev/null", "add", "-A"], repo)
    run(["git", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "AH source snapshot"], repo)
    revision = output(["git", "rev-parse", "HEAD"], repo, env)
run(["git", "worktree", "add", "--detach", str(work), revision], repo)
print("AH acquisition: source ready after %.3fs" % (time.monotonic() - started), flush=True)
# Collect the pinned graph from the actual snapshot, including a historical
# control's versions. The Make build only sees the private copy of that graph.
modules = output(["go", "list", "-m", "-f", "{{.Dir}}", "all"], work).splitlines()
for directory in sorted(set(modules)):
    p = Path(directory)
    if not p.is_relative_to(module_cache):
        continue
    dest = root / "modules" / p.relative_to(module_cache)
    dest.parent.mkdir(parents=True, exist_ok=True)
    shutil.copytree(p, dest, symlinks=True, dirs_exist_ok=True)
# Cached module metadata avoids network; exclude the enormous unrelated downloads.
for directory in sorted(set(modules)):
    p = Path(directory)
    if not p.is_relative_to(module_cache):
        continue
    rel = str(p.relative_to(module_cache))
    module, version = rel.rsplit("@", 1)
    download = module_cache / "cache/download" / module / "@v"
    dest = root / "modules/cache/download" / module / "@v"
    dest.mkdir(parents=True, exist_ok=True)
    # Go resolves requirements through older versions' go.mod files even
    # when their module sources are not selected by minimal version selection.
    for candidate in download.glob("*.mod"):
        shutil.copy2(candidate, dest / candidate.name)
    for suffix in (".info", ".ziphash"):
        candidate = download / (version + suffix)
        if candidate.exists():
            shutil.copy2(candidate, dest / candidate.name)
for current, directories, files in os.walk(root / "modules"):
    os.chmod(current, 0o700)  # Copied Go module directories are normally read-only.
# Derive from the checkout being built, including reviewer-selected revisions.
pin = pin_source = None
for name in ("go.work", "go.mod"):
    path = work / name
    try:
        lines = path.read_text().splitlines()
    except FileNotFoundError:
        continue
    except (OSError, UnicodeError) as exc:
        raise SystemExit(f"instrument failure: toolchain_pin_read: {path}: {exc}")
    declarations = [line.split("//", 1)[0].strip() for line in lines]
    declarations = [line for line in declarations if re.match(r"^toolchain(?:\s|$)", line)]
    if not declarations:
        continue
    if len(declarations) != 1 or not re.fullmatch(r"toolchain\s+go[0-9]+\.[0-9]+\.[0-9]+", declarations[0]):
        raise SystemExit(f"instrument failure: toolchain_pin_malformed: {path}: {declarations}")
    pin, pin_source = declarations[0].split()[1], name
    break
if pin is None:
    raise SystemExit("instrument failure: toolchain_pin_missing: go.work and go.mod")

neutralization = None
build_env = env
if len(sys.argv) == 4 and revision == "5b8f853d6c01a78b6853e7035453bbe78944dce0":
    # This historical reviewer control predates the test-host adapter. Overlay
    # only the old native source so Make still sees the exact clean revision.
    leaf = "internal/worker/credential_source_keychain.go"
    old_import = '"github.com/zalando/go-keyring"'
    old = (work / leaf).read_text()
    if old.count(old_import) != 1:
        raise SystemExit("instrument failure: historical keychain import changed")
    patched = old.replace(old_import, '"errors"') + """
type unavailableControlKeyring struct { ErrNotFound error }
var keyring = unavailableControlKeyring{errors.New("AH historical control: native keychain unavailable")}
func (k unavailableControlKeyring) Set(string, string, string) error { return k.ErrNotFound }
func (k unavailableControlKeyring) Get(string, string) (string, error) { return "", k.ErrNotFound }
func (k unavailableControlKeyring) Delete(string, string) error { return k.ErrNotFound }
"""
    replacement = root / "historical-credential-source.go"
    replacement.write_text(patched)
    overlay = root / "historical-keychain-overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(work / leaf): str(replacement)}}))
    overlay_flag = "-overlay=" + str(overlay)
    if "'" in overlay_flag:
        raise SystemExit("instrument failure: unsupported quote in historical overlay path")
    build_env = dict(env, GOFLAGS="'" + overlay_flag + "'")
    neutralization = {"revision": revision, "removed_import": old_import.strip('"'),
                      "replacement_sha256": {leaf: hashlib.sha256(replacement.read_bytes()).hexdigest()}}

host_builder = root / "e2e-test"
# Compile the current owner with the caller's toolchain/cache. The historical
# Make child uses its own pinned toolchain and the disposable cache above.
output(["go", "build", "-o", str(host_builder), "./tools/e2e-test"])
run([str(host_builder), "build-test-host", "-development-make", "-root", str(work)], source, build_env)
try:
    build_info = output(["go", "version", "-m", str(work / "weft")], work, env)
except (OSError, subprocess.CalledProcessError, UnicodeError) as exc:
    raise SystemExit(f"instrument failure: binary_toolchain_read: {exc}")
header = build_info.splitlines()[0] if build_info else ""
match = re.fullmatch(re.escape(str(work / "weft")) + r":\s+(go[0-9]+\.[0-9]+\.[0-9]+)", header)
if match is None:
    raise SystemExit(f"instrument failure: binary_toolchain_malformed: {header!r}")
built_toolchain = match.group(1)
if built_toolchain != pin:
    raise SystemExit(f"instrument failure: binary_toolchain_mismatch: built={built_toolchain} pinned={pin} ({pin_source})")
tags = [line.strip().removeprefix("build\t-tags=") for line in build_info.splitlines()
        if line.strip().startswith("build\t-tags=")]
if len(tags) != 1 or "weft_test_host" not in re.split(r"[,\s]+", tags[0]):
    raise SystemExit("instrument failure: binary_test_host_tag_missing")
print(build_info, flush=True)
if output(["git", "status", "--porcelain"], work, env):
    raise SystemExit("instrument failure: make build dirtied source snapshot")
binary = work / "weft"
manifest = {"schema": 1, "root": str(root), "source": str(work), "repository": str(repo),
            "binary": str(binary), "revision": revision,
            "toolchain_pin": pin, "toolchain_pin_source": pin_source,
            "built_toolchain": built_toolchain,
            "sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
            "input_revision": output(["git", "rev-parse", "HEAD"], source),
            "snapshot_tree": output(["git", "rev-parse", "HEAD^{tree}"], work, env),
            "acquisition_seconds": time.monotonic() - started}
if neutralization is not None:
    manifest["native_keychain_neutralization"] = neutralization
(root / "ownership.json").write_text(json.dumps(manifest, indent=2) + "\n")
print(json.dumps(manifest), flush=True)
