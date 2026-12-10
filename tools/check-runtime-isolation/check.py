#!/usr/bin/env python3
"""Check final-state metadata across the invoking HOME/.weft.

Usage: tools/check-runtime-isolation/run-isolated NEW_HOME_DIR COMMAND
Direct invocation requires a fresh isolated HOME and an unset WEFT_RUNTIME_DIR.
It refuses a temp root (TMPDIR, else /tmp) with .weft or .git at or above it.
Worker-keychain mode: check.py --worker-keychain -- COMMAND [ARG ...]

Skips only runtime/workers before stat, plus exact registered runtime targets
eligible under the existing identity-verified foreign-run census rules (A/B).
Validated foreign-content weft-local entries are excluded only with no observed
own-entry or unattributable cache write in the ENTIRE run (KB bb3495e4).
Every exclusion prints its proof. A pruning regression without own materialization
(including tools/prune-bundled-cache), or a leaked non-tree fixture bundle, can be
classified foreign. Contents are read only for bounded owner metadata, exact cache
payloads/markers and the staged reference. The exact path HOME/.weft/auth.json is
exempt (KB de517153: an installed storage provider rewrites it, temporary file plus
rename, on every token refresh), as is the HOME/.weft directory change that file
alone explains; auth contents are never read. HOME mode preserves the command
environment. Symlinks are never followed. This is a before/after projection, not an
event trace: transient or fully restored writes may escape observation. Missing own
digest disables all cache exclusions.
See README.md for the exact provenance and directory-projection limits.
"""
import json
import os
from pathlib import Path
import re
import stat
import signal
import subprocess
import sys
import tempfile

# The observer itself must not create __pycache__ in the checked-out tree.
sys.dont_write_bytecode = True
from cache_evidence import CacheEvidence


DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
WORKER_RECEIPT_ENV = "GO_WEFT_TEST_WORKER_GUARD"
WORKER_RESULT_ENV = "GO_WEFT_TEST_WORKER_GUARD_RESULT"
WORKER_ATTEMPT = "worker_test_system_keychain_attempt"
WORKER_RECEIPT_LIMIT = 1024 * 1024


def make_jobserver_fds(environment):
    # GNU Make 4.4+ can name a FIFO instead. Only pipe-style jobservers
    # need inherited descriptors across Python's exec boundary.
    flags = environment.get("MAKEFLAGS", "")
    options = re.findall(r"(?:^|\s)--jobserver-(?:auth|fds)=(\S+)", flags)
    match = re.fullmatch(r"(\d+),(\d+)", options[-1]) if options else None
    if not match:
        return ()
    descriptors = tuple(int(value) for value in match.groups())
    try:
        for fd in descriptors:
            if fd < 3 or not stat.S_ISFIFO(os.fstat(fd).st_mode):
                return ()
    except OSError:
        return ()
    return descriptors


def run_worker_command(command, environment):
    with subprocess.Popen(command, env=environment, pass_fds=make_jobserver_fds(environment)) as child:
        def forward(signum, _frame):
            child.send_signal(signum)

        handlers = {signum: signal.signal(signum, forward)
                    for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)}
        try:
            return child.wait()
        finally:
            for signum, previous in handlers.items():
                signal.signal(signum, previous)


def read_worker_receipt(path, original):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as receipt:
        info = os.fstat(receipt.fileno())
        if (not os.path.samestat(original, info) or not stat.S_ISREG(info.st_mode)
                or info.st_uid != os.getuid() or stat.S_IMODE(info.st_mode) != 0o600
                or info.st_nlink != 1):
            raise ValueError("worker receipt identity or permissions changed")
        data = receipt.read(WORKER_RECEIPT_LIMIT + 1)
    if len(data) > WORKER_RECEIPT_LIMIT or (data and not data.endswith(b"\n")):
        raise ValueError("worker receipt is oversized or truncated")
    attempts = set()
    for line in data.splitlines():
        record = json.loads(line)
        if (not isinstance(record, dict)
                or set(record) != {"diagnostic", "pid", "operation", "service", "account_class"}
                or record["diagnostic"] != WORKER_ATTEMPT
                or type(record["pid"]) is not int or record["pid"] <= 0
                or record["operation"] not in ("Set", "Get", "Delete")
                or record["service"] != "weft-worker"
                or record["account_class"] not in ("probe", "worker")):
            raise ValueError("malformed worker receipt record")
        attempts.add((record["operation"], record["service"], record["account_class"]))
    for operation, service, account_class in sorted(attempts):
        print(f"{WORKER_ATTEMPT} operation={operation} service={service} account_class={account_class}",
              file=sys.stderr)
    return int(bool(attempts))


def write_worker_status(destination, command_rc, guard_rc):
    path = Path(destination)
    fd, temporary = tempfile.mkstemp(prefix=".weft-worker-status-", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as output:
            json.dump({"command_rc": command_rc, "keychain_guard_rc": guard_rc}, output)
            output.write("\n")
        os.replace(temporary, path)
    finally:
        Path(temporary).unlink(missing_ok=True)


def worker_keychain(command):
    environment = dict(os.environ)
    destination = environment.pop(WORKER_RESULT_ENV, "")
    command_rc, guard_rc = None, 2
    try:
        if not command:
            raise ValueError("usage: check.py --worker-keychain -- COMMAND [ARG ...]")
        with tempfile.TemporaryDirectory(prefix="weft-worker-keychain-") as directory:
            fd, path = tempfile.mkstemp(prefix="receipt-", dir=directory)
            # Hold the original inode open so a replacement cannot reuse it.
            with os.fdopen(fd, "rb") as receipt:
                original = os.fstat(receipt.fileno())
                environment[WORKER_RECEIPT_ENV] = path
                command_rc = run_worker_command(command, environment)
                guard_rc = read_worker_receipt(path, original)
    except (OSError, ValueError, RecursionError) as error:
        guard_rc = 2
        print(f"worker_test_keychain_cannot_evaluate cause={error}", file=sys.stderr)
    if destination:
        try:
            write_worker_status(destination, command_rc, guard_rc)
        except OSError as error:
            print(f"worker_test_keychain_cannot_evaluate cause={error}", file=sys.stderr)
            return 2
    if guard_rc:
        return guard_rc
    return 128 - command_rc if command_rc < 0 else command_rc


def physical_directory(path):
    """Open every ancestor without following a symlink, including HOME."""
    path = Path(path)
    if not path.is_absolute() or ".." in path.parts:
        raise OSError("runtime path must be absolute and normalized")
    fd = os.open("/", DIRECTORY_FLAGS)
    try:
        for part in path.parts[1:]:
            next_fd = os.open(part, DIRECTORY_FLAGS, dir_fd=fd)
            os.close(fd)
            fd = next_fd
        return fd
    except BaseException:
        os.close(fd)
        raise


def metadata(info):
    return (info.st_mtime_ns, info.st_ctime_ns, info.st_size, info.st_mode,
            info.st_dev, info.st_ino)


def snapshot(root):
    result = {}
    try:
        root_fd = physical_directory(root)
    except FileNotFoundError:
        return result

    def visit(fd, relative):
        result[relative] = metadata(os.fstat(fd))
        with os.scandir(fd) as entries:
            for entry in entries:
                # Name-only filter: never stat, open or enter workers.
                if relative == "runtime" and entry.name == "workers":
                    continue
                name = f"{relative}/{entry.name}" if relative else entry.name
                info = os.stat(entry.name, dir_fd=fd, follow_symlinks=False)
                result[name] = metadata(info)
                if stat.S_ISDIR(info.st_mode):
                    child = os.open(entry.name, DIRECTORY_FLAGS, dir_fd=fd)
                    try:
                        if (info.st_dev, info.st_ino) != (os.fstat(child).st_dev,
                                                        os.fstat(child).st_ino):
                            raise OSError(f"directory changed during snapshot: {name}")
                        visit(child, name)
                    finally:
                        os.close(child)
    try:
        visit(root_fd, "")
    finally:
        os.close(root_fd)
    return result


def bounded_tool(arguments, *, timeout, input_data=None, **kwargs):
    with subprocess.Popen(arguments, start_new_session=True, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True, **kwargs) as process:
        try:
            stdout, stderr = process.communicate(input=input_data, timeout=timeout)
        except BaseException:
            # This exact group was created above; never signal a discovered PID.
            if process.pid > 1 and process.pid != os.getpgrp():
                try:
                    os.killpg(process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            try:
                process.communicate(timeout=5)
            except subprocess.TimeoutExpired:
                process.stdout.close()
                process.stderr.close()
            raise
        return subprocess.CompletedProcess(arguments, process.returncode, stdout, stderr)


def probe_call(binary, operation, root, baseline=None):
    try:
        result = bounded_tool([str(binary), operation, str(root)], timeout=15,
                              stdin=subprocess.PIPE if baseline is not None else subprocess.DEVNULL,
                              input_data=json.dumps(baseline) if baseline is not None else None)
    except subprocess.TimeoutExpired as error:
        raise OSError("identity probe deadline exceeded") from error
    if os.environ.get("WEFT_ISOLATION_DIAGNOSTICS") == "1":
        print(f"identity probe {operation} rc={result.returncode} JSON={result.stdout} diagnostics={result.stderr}",
              file=sys.stderr, flush=True)
    if result.returncode:
        raise OSError(f"identity probe failed: {result.stderr.strip()}")
    try:
        return json.loads(result.stdout)
    except (ValueError, TypeError) as error:
        raise OSError("invalid identity probe protocol") from error


def build_probe(directory):
    repository = Path(__file__).resolve().parents[2]
    binary = Path(directory) / "runtime-isolation-probe"
    environment = dict(os.environ, GOPROXY="off", GOSUMDB="off")
    try:
        result = bounded_tool(["go", "build", "-trimpath", "-o", str(binary),
                               "./tools/check-runtime-isolation/probe"],
                              cwd=repository, env=environment, timeout=120)
    except subprocess.TimeoutExpired as error:
        raise OSError("identity helper build deadline exceeded") from error
    if result.returncode:
        raise OSError(f"cannot build repository identity helper: {result.stderr.strip()}")
    return binary


def proved_foreign_owner(registration, census):
    """A is causal; B assumes no adoption before parent recording (see README)."""
    record = registration["record"]
    owner = record["owner"]
    parent = record.get("parent")
    return registration["verified"] and (
        (owner["pid"], owner["birth"]) in census or (
            record.get("version") == 2 and parent is not None and
            record.get("parent_pid", 0) > 1 and
            parent["pid"] == record["parent_pid"] and
            (parent["pid"], parent["birth"]) in census and
            registration.get("parent_verified", False) and
            registration.get("current_parent_pid") == record["parent_pid"]))


def binding_matches(path, binding, before, after, directory=False):
    found = False
    for snap in (before, after):
        info = snap.get(path)
        if info is None:
            continue
        found = True
        if (info[4], info[5]) != (binding["device"], binding["inode"]):
            return False
        if directory and (not stat.S_ISDIR(info[3]) or stat.S_IMODE(info[3]) != 0o700):
            return False
        if not directory and (not stat.S_ISREG(info[3]) or stat.S_IMODE(info[3]) != 0o600):
            return False
    return found


def exclusions(registrations, census, before, after):
    excluded = set()
    reports = []
    for registration in registrations:
        if not proved_foreign_owner(registration, census):
            continue
        if not binding_matches(registration["path"], registration["file"], before, after):
            continue
        targets = []
        for target in registration["record"]["targets"]:
            workspace = target["kind"] == "workspace"
            if not binding_matches(target["path"], target, before, after, workspace):
                break
            targets.append(target["path"])
            if not workspace:
                anchor = target["path"] + ".anchor"
                if not binding_matches(anchor, target, before, after):
                    break
                targets.append(anchor)
        else:
            excluded.update(targets)
            excluded.add(registration["path"])
            reports.append(registration)
    return excluded, reports


def covered(path, excluded):
    return any(path == target or path.startswith(target + "/") for target in excluded)


def ancestor(path, excluded):
    return any(target.startswith(path + "/") if path else True for target in excluded)


def children(snapshot_entries, parent):
    prefix = parent + "/" if parent else ""
    return {path for path in snapshot_entries if path != parent and
            path.startswith(prefix) and "/" not in path[len(prefix):]}


def changes(before, after, excluded):
    """Compare the visible projection; normalize only explained namespace effects."""
    visible = [{p: value for p, value in snap.items() if not covered(p, excluded)}
               for snap in (before, after)]
    scaffolds = set()
    # Remove newly created/deleted scaffolding only if all its children are removed
    # by exact exclusions (or are themselves proven empty scaffolding).
    for path in sorted(before.keys() | after.keys(), key=lambda p: p.count("/") + bool(p), reverse=True):
        if path in before and path in after:
            continue
        value = before.get(path, after.get(path))
        cache_ancestor = any((target == "cache" or target.startswith("cache/")) and
                             (not path or target.startswith(path + "/")) for target in excluded)
        runtime_ancestor = any(target.startswith("runtime/") and
                               (not path or target.startswith(path + "/")) for target in excluded)
        # Default cache mkdirs: bundled_cache.go / extractPlugin use 0755.
        # Runtime owner ancestors: runtimepath/owner.go uses 0700.
        expected_mode = ((cache_ancestor and stat.S_IMODE(value[3]) == 0o755) or
                         (runtime_ancestor and stat.S_IMODE(value[3]) == 0o700))
        if (stat.S_ISDIR(value[3]) and expected_mode and
                ancestor(path, excluded) and
                not any(p != path and (p.startswith(path + "/") if path else True)
                        for snap in visible for p in snap)):
            scaffolds.add(path)
            for snap in visible:
                snap.pop(path, None)
    result = []
    for path in sorted(visible[0].keys() | visible[1].keys()):
        left, right = visible[0].get(path), visible[1].get(path)
        if left == right:
            continue
        if left is not None and right is not None and stat.S_ISDIR(left[3]):
            delta = children(before, path) ^ children(after, path)
            explained = delta and all(covered(child, excluded) or child in scaffolds
                                      for child in delta)
            if explained and left[3:] == right[3:]:
                continue
        result.append(path)
    return result


# KB de517153: an installed storage provider rewrites exactly this file (temporary
# file plus rename) on every token refresh. Near-miss names such as auth.json.bak or
# plugins/auth.json are ordinary findings.
AUTH_REFRESH_PATH = "auth.json"


def auth_refresh_exemption(differences):
    """Exempt the one token-refresh file, and the parent change it alone explains.

    KB de517153: the exact path is exempt for created, modified and deleted. The
    HOME/.weft directory's own metadata change (that rename) is not a finding when
    auth.json is its only remaining changed child; any other changed child keeps it.
    """
    if AUTH_REFRESH_PATH not in differences:
        return differences
    remaining = [path for path in differences if path != AUTH_REFRESH_PATH]
    if not [path for path in remaining if path]:
        return []
    return remaining


def runtime_projection(entries):
    """Keep the probe's existing runtime-relative binding coordinates."""
    return {path.partition("/")[2]: value for path, value in entries.items()
            if path == "runtime" or path.startswith("runtime/")}


def scope_description(root):
    return (f"scope={root} skip=runtime/workers(before-stat) "
            "foreign=identity-verified-registered-runtime-targets(A/B) "
            "cache=validated-foreign-content(weft-local;whole-run:no-own-write+no-unattributable-cache-write;writer-unproven) "
            "residual-foreign=prune-without-own-materialization(including-tools/prune-bundled-cache;future-regressions)"
            "+leaked-non-tree-test-fixture-bundles observation=final-state-metadata+bounded-cache-content "
            "exempt=auth.json(KB de517153)")


def evaluate(command, root, probe):
    # Capture metadata fully, even inside an eventual exclusion. An unreadable
    # snapshot must remain rc2; changing owner liveness cannot lose raw evidence.
    runtime = root / "runtime"
    cache = CacheEvidence(root, Path(__file__).resolve().parents[2], probe, probe_call,
                          metadata, physical_directory, changes)
    baseline = probe_call(probe, "baseline", runtime)
    before = snapshot(root)
    cache_before = cache.capture(before, "before")
    code = subprocess.call(command)
    print(f"weft home isolation command rc={code}", file=sys.stderr)
    after = snapshot(root)
    cache_after = cache.capture(after, "after")
    verification = probe_call(probe, "verify", runtime, baseline)
    census = {(p["pid"], p["birth"]) for p in baseline["census"]}
    excluded, reports = exclusions(verification["records"], census,
                                   runtime_projection(before), runtime_projection(after))
    excluded = {"runtime/" + path for path in excluded}
    cache_excluded, cache_count = cache.exclusions(before, after, cache_before, cache_after)
    excluded.update(cache_excluded)
    differences = auth_refresh_exemption(changes(before, after, excluded))
    for registration in reports:
        record = registration["record"]
        targets = ", ".join(str(runtime / target["path"]) for target in record["targets"])
        arm = "A" if (record["owner"]["pid"], record["owner"]["birth"]) in census else "B"
        parent = record.get("parent")
        parent_report = (f" parent_pid={parent['pid']} parent_birth={parent['birth']} "
                         f"current_ppid={registration['current_parent_pid']}" if arm == "B" else "")
        print(f"weft home isolation excluded foreign run {record['id']} "
              f"arm={arm} pid={record['owner']['pid']} birth={record['owner']['birth']}{parent_report}: {targets}",
              file=sys.stderr)
    if differences:
        print(f"weft home isolation FAILED: {scope_description(root)}", file=sys.stderr)
        for path in differences:
            kind = "created" if path not in before else "deleted" if path not in after else "modified"
            print(f"weft_home_isolation_{kind} path={root / path}", file=sys.stderr)
        return 1
    print(f"weft home isolation OK: {scope_description(root)}; "
          f"checked projected metadata unchanged; verified foreign runs excluded={len(reports)}; "
          f"validated foreign cache entries excluded={cache_count}")
    return code


def home_refusal(home):
    """Use account identity only to refuse unsafe execution."""
    try:
        import pwd

        if os.getuid() != os.geteuid():
            raise ValueError("account IDs differ")
        account_home = Path(pwd.getpwuid(os.getuid()).pw_dir)
        if not home.is_absolute() or not account_home.is_absolute():
            raise ValueError("relative home")
        watched, account = home.stat(), account_home.stat()
        if not stat.S_ISDIR(watched.st_mode) or not stat.S_ISDIR(account.st_mode):
            raise ValueError("home is not a directory")
    except (ImportError, OSError, KeyError, ValueError):
        return ("home_identity_unverifiable",
                "Cannot verify the invoking account home and watched HOME directory identities. "
                "Run under a native account with a resolvable home and a fresh per-run HOME.")
    if os.path.samestat(watched, account):
        return ("real_home_unsupported",
                "Gates require a fresh per-run HOME. Use tools/check-runtime-isolation/run-isolated "
                "<new-home-dir> <command>.")
    return None


def marked_temp_ancestor(environ, home):
    """Return (ancestor, marker, temp) when the temp root sits under a marked directory.

    A test child walks up from its resolved working directory to the nearest .git
    or .weft (internal/cli/project_root.go), so a marked directory at or above the
    temp root would receive a store outside the observed HOME/.weft. The temp root
    follows Go's os.TempDir (TMPDIR, else /tmp). The observed HOME is skipped:
    a store resolved there is inside the observed scope.
    """
    temp = Path(os.path.realpath(environ.get("TMPDIR") or "/tmp"))
    try:
        observed = os.stat(home)
    except OSError:
        observed = None
    for directory in (temp, *temp.parents):
        try:
            if observed is not None and os.path.samestat(os.stat(directory), observed):
                continue
        except OSError:
            pass
        for marker in (".weft", ".git"):
            if os.path.lexists(directory / marker):
                return directory, marker, temp
    return None


def main():
    if sys.argv[1:2] == ["--worker-keychain"]:
        return worker_keychain(sys.argv[3:] if sys.argv[2:3] == ["--"] else [])
    if len(sys.argv) == 2 and sys.argv[1] in ("--help", "-h"):
        print(__doc__.strip())
        return 0
    if len(sys.argv) < 2:
        print("usage: check.py COMMAND [ARG ...]", file=sys.stderr)
        return 2
    try:
        home = Path.home()
    except (RuntimeError, KeyError, OSError):
        home = Path(".")
    root = home / ".weft"
    refusal = home_refusal(home)
    if refusal:
        reason, message = refusal
        print(f"weft_home_isolation_cannot_evaluate path={root} reason={reason} cause={message}",
              file=sys.stderr)
        return 2
    marked = marked_temp_ancestor(os.environ, home)
    if marked:
        ancestor, marker, temp = marked
        print(f"weft_home_isolation_cannot_evaluate path={root} reason=marked-temp-ancestor "
              f"ancestor={ancestor} marker={marker} temp={temp} cause=A test child resolves its "
              f"project root by walking up to the nearest .weft or .git, so it would open "
              f"{ancestor / '.weft'} outside the observed HOME. Set TMPDIR to a directory with no "
              f".weft or .git at or above it.", file=sys.stderr)
        return 2
    print(f"weft home isolation {scope_description(root)}", flush=True)
    if os.environ.get("WEFT_RUNTIME_DIR", ""):
        raise OSError("WEFT_RUNTIME_DIR must be unset or empty; checker monitors the invoking HOME")
    with tempfile.TemporaryDirectory(prefix="weft-isolation-probe-") as scratch:
        return evaluate(sys.argv[1:], root, build_probe(scratch))


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"weft_home_isolation_cannot_evaluate path={Path.home() / '.weft'} cause={error}",
              file=sys.stderr)
        sys.exit(2)
