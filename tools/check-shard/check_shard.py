"""Run and verify the two-host equivalent of make check-full."""
import argparse
from datetime import datetime, timezone
import os
from pathlib import Path
import platform
import re
import shlex
import socket
import stat
import subprocess
import sys
import tempfile
import time
import uuid

sys.dont_write_bytecode = True
from inventory import (STAGED_BINARY, Refusal, build_workload, canonical, canonical_path, decode,
                       digest, file_digest, make_overrides, query, verify_assignments)


BUILD_OUTPUTS = ("weft", "weft-local", STAGED_BINARY)
SUPPORTED_OS = ("darwin", "linux")
MAIN_FIELDS = ("version kind shard run manifest commit tree profile host plan work "
               "build checked command_rc keychain_guard_rc artifacts worktree")
FINISH_FIELDS = ("version kind shard run manifest commit tree profile host plan "
                 "work receipts")
WORKER_WRAPPER = ("python3", "-B", "tools/check-runtime-isolation/check.py",
                  "--worker-keychain", "--")
WORKER_RESULT_ENV = "GO_WEFT_TEST_WORKER_GUARD_RESULT"
LINUX_ADMISSION_FIELDS = ("version host uid process_view profile qualification_commit "
                          "fix_6113 fix_6193 native_rc isolation_rc check_rc evidence")
PROCESS_VIEW_FIELDS = "boot pid_namespace user_namespace proc_mount kernel"
PIN_QUERY = ("go", "work", "edit", "-print")
PROFILE_KEYS = ("GOVERSION", "GOOS", "GOARCH", "GOHOSTOS", "GOHOSTARCH", "GOWORK", "GOROOT",
                "GOTOOLDIR", "GOFLAGS", "CGO_ENABLED", "GOAMD64", "GOARM64", "GOEXPERIMENT",
                "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS")
SAFE_ENV = frozenset("""
    PATH HOME TMPDIR TMP TEMP USER LOGNAME SHELL
    LANG LC_ALL LC_CTYPE LC_COLLATE LC_MESSAGES LC_MONETARY LC_NUMERIC LC_TIME TZ
    GOPATH GOMODCACHE GOCACHE GOPROXY GONOPROXY GOPRIVATE GOSUMDB GONOSUMDB
    XDG_CACHE_HOME GIT_CONFIG_GLOBAL
    HTTP_PROXY HTTPS_PROXY NO_PROXY ALL_PROXY http_proxy https_proxy no_proxy all_proxy
    SSL_CERT_FILE SSL_CERT_DIR CURL_CA_BUNDLE SYSTEMROOT WEFT_CHECK_CPU_SLOTS
    WEFT_CHECK_PUBLISHED_MODULES
""".split())
OVERRIDES = frozenset("""
    GO_TEST_TIMEOUT SERIAL_TEST_TIMEOUT
    CANARY_GO_TEST_TIMEOUT CHECK_IMPL_GATES TRANSITIVE_GO_TOOLCHAIN_GATES TIMING_SENSITIVE_PKGS
    TIMING_SENSITIVE_PKG_RE ROOT_TEST_PATTERN NESTED_TEST_PATTERN PARITY_APP_PKGS
    PARITY_MODEL_PKGS PARITY_INTEGRATION_PKGS INTEGRATION_TEST_TAG INTEGRATION_TEST_PATTERN
    test_serial_command ROOT_TEST_FLAGS GOCACHEPROG WEFT_CHECK_NO_CPU_LIMIT WEFT_CHECK_NO_LOCK WEFT_CHECK_CPU_ACTIVE
    WEFT_RUNTIME_DIR
""".split())


def full_commit(value):
    if not isinstance(value, str) or not re.fullmatch(r"[a-f0-9]{40}|[a-f0-9]{64}", value):
        raise Refusal("expected an explicit full commit SHA")
    return value


def hex_digest(value, size=64):
    return isinstance(value, str) and re.fullmatch(rf"[a-f0-9]{{{size}}}", value) is not None


def read_object(path):
    # O_NONBLOCK prevents a FIFO from turning a missing/partial receipt into a
    # wait. Open once, and check the descriptor before reading.
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
                raise Refusal(f"unreadable receipt or input {path}: expected a regular file")
            raw = stream.read((16 << 20) + 1)
            if len(raw) > 16 << 20:
                raise Refusal(f"oversized receipt or input {path}")
            value = decode(raw, path)
    except OSError as error:
        raise Refusal(f"missing or unreadable receipt or input {path}: {error}") from error
    if not isinstance(value, dict):
        raise Refusal(f"partial or invalid receipt or input {path}: expected an object")
    return value


def write_object(path, document):
    if path.exists() or path.is_symlink():
        raise Refusal(f"refusing to replace existing evidence {path}")
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=path.parent, prefix=".check-shard-", delete=False) as out:
        temporary = Path(out.name)
        try:
            out.write(canonical(document))
            out.flush()
            os.fsync(out.fileno())
            out.close()
            os.replace(temporary, path)
        finally:
            temporary.unlink(missing_ok=True)


def outside(root, candidate):
    path = canonical_path(Path.cwd() / candidate)
    if path.is_relative_to(root):
        raise Refusal(f"split evidence must be outside the checkout: {candidate}")
    return path


def environment(root):
    original = os.environ
    for name in sorted(OVERRIDES):
        if original.get(name):
            raise Refusal(f"split gate refuses override {name}")
    for name in ("GOOS", "GOARCH", "GOROOT", "GOEXPERIMENT", "GOAMD64", "GOARM64",
                 "CGO_ENABLED", "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS",
                 "CGO_LDFLAGS", "CGO_FFLAGS", "CGO_FCFLAGS"):
        if original.get(name):
            raise Refusal(f"split gate refuses semantic Go override {name}")
    if original.get("GOTOOLCHAIN", "auto") != "auto":
        raise Refusal("split gate requires automatic pinned toolchain selection")
    workspace = original.get("GOWORK")
    if workspace and (not Path(workspace).is_absolute() or
                      canonical_path(workspace) != canonical_path(root / "go.work")):
        raise Refusal("split gate refuses alternate GOWORK")
    flags = original.get("GOFLAGS", "")
    if flags not in ("", "-count=1"):
        raise Refusal("split gate only accepts empty GOFLAGS or GOFLAGS=-count=1")
    env = {name: value for name, value in original.items() if name in SAFE_ENV}
    # The root must discover its own workspace, but nested fixture commands
    # retain their usual automatic discovery from their own directory.
    env.update(GOENV="off", GOFLAGS=flags, LC_ALL="C")
    return env


def checkout(root, env, commit, built):
    full_commit(commit)
    actual = query(["git", "rev-parse", "--verify", "HEAD"], root, env).strip()
    if actual != commit:
        raise Refusal(f"checkout commit {actual} differs from requested commit {commit}")
    detached = subprocess.run(["git", "symbolic-ref", "-q", "HEAD"], cwd=root, env=env,
                              capture_output=True)
    if detached.returncode != 1:
        raise Refusal("gate checkout must be a clean detached worktree")
    top = query(["git", "rev-parse", "--show-toplevel"], root, env).strip()
    if canonical_path(top) != root:
        raise Refusal("run the split tool from the checkout root")
    output = query(["git", "--no-optional-locks", "status", "--porcelain=v1", "-z",
                    "--ignored=matching", "--untracked-files=all", "--ignore-submodules=none"],
                   root, env)
    allowed = {"!! " + name for name in BUILD_OUTPUTS} if built else set()
    extra = {entry for entry in output.split("\0") if entry} - allowed
    if extra:
        raise Refusal(f"gate checkout is dirty: {', '.join(sorted(extra))}")
    return query(["git", "rev-parse", "HEAD^{tree}"], root, env).strip()


def build_artifacts(root):
    result = {}
    for name in BUILD_OUTPUTS:
        artifact = root / name
        if artifact.is_symlink() or not artifact.is_file() or artifact.stat().st_size == 0:
            raise Refusal(f"missing or invalid build artifact {name}")
        result[name] = file_digest(artifact)
    return result


def go_profile(root, env, checked=False):
    data = decode(query(["go", "env", "-json", *PROFILE_KEYS], root, env), "go env")
    goos, arch = data["GOOS"], data["GOARCH"]
    if sys.platform == "darwin":
        # Choose the native slice even when the invoking Python runs under Rosetta.
        machine = query(["/usr/bin/arch", "-arm64", "-x86_64", "/usr/bin/uname", "-m"],
                        root, env).strip()
    else:
        machine = os.uname().machine
    native = {"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(machine)
    if (goos not in SUPPORTED_OS or goos != sys.platform or arch != native or
            (goos, arch) != (data["GOHOSTOS"], data["GOHOSTARCH"])):
        raise Refusal(f"unsupported non-native GOOS/GOARCH {goos}/{arch}")
    workspace = data["GOWORK"]
    if (not Path(workspace).is_absolute() or
            canonical_path(workspace) != canonical_path(root / "go.work")):
        raise Refusal("Go selected a workspace other than the checkout's go.work")
    directive = re.search(r"^toolchain (go[0-9.]+)$", query(PIN_QUERY, root, env), re.MULTILINE)
    if not directive or directive[1] != data["GOVERSION"]:
        raise Refusal(f"selected Go toolchain {data['GOVERSION']} differs from the repository pin")
    flags = data["GOFLAGS"].split()
    if checked:
        flags = [flag for flag in flags if not re.fullmatch(r"-p=[1-9][0-9]*", flag)]
    if flags not in ([], ["-count=1"]):
        raise Refusal(f"unsupported effective GOFLAGS: {data['GOFLAGS']}")
    make = query(["make", "--version"], root, env).splitlines()[0]
    if not re.fullmatch(r"GNU Make (?:3\.81|4\.[0-9.]+)", make):
        raise Refusal(f"unsupported Make build: {make}")
    return {
        "toolchain": data["GOVERSION"], "goos": goos, "goarch": arch,
        "go_sha256": file_digest(Path(data["GOROOT"]) / "bin" / "go"),
        "compile_sha256": file_digest(Path(data["GOTOOLDIR"]) / "compile"),
        "make": make, "goflags": " ".join(flags),
        "go_settings": {key: data[key] for key in PROFILE_KEYS[9:]},
    }


def profile_matches(actual, expected):
    if not isinstance(actual, dict) or actual.keys() != expected.keys():
        raise Refusal("malformed or partial build profile")
    labels = {"goos": "GOOS", "goarch": "GOARCH", "go_sha256": "toolchain Go binary",
              "compile_sha256": "toolchain compiler binary"}
    for field, value in expected.items():
        if actual[field] != value:
            label = labels.get(field, field)
            raise Refusal(f"{label} mismatch: observed {actual[field]!r}, expected {value!r}")


def make_manifest(root, env, commit):
    tree = checkout(root, env, commit, built=True)
    profile = go_profile(root, env)
    workload = build_workload(root, env)
    if checkout(root, env, commit, built=True) != tree:
        raise Refusal("checkout changed during manifest discovery")
    return {"version": 1, "kind": "split-check-manifest", "commit": commit, "tree": tree,
            "profile": profile, "inventory": digest(canonical(workload)), "workload": workload}


def expect_fields(document, fields, label):
    if not isinstance(document, dict) or document.keys() != set(fields.split()):
        raise Refusal(f"partial or invalid {label}: expected fields {fields}")


def common_identity(manifest, request, index):
    shard = manifest["workload"]["shards"][index]
    return {
        "version": 1, "shard": index, "run": request["run"], "manifest": request["manifest"],
        "commit": manifest["commit"], "tree": manifest["tree"],
        "host": request["hosts"][index], "plan": digest(canonical(shard)),
    }


def check_identity(receipt, manifest, request, index):
    for field, expected in common_identity(manifest, request, index).items():
        if type(receipt[field]) is not type(expected) or receipt[field] != expected:
            raise Refusal(f"shard {index} {field} mismatch: observed {receipt[field]!r}")
    profile_matches(receipt["profile"], manifest["profile"])


def phase_status(phase, logfile):
    expect_fields(phase, "rc start end wall_ms log", "phase record")
    if (phase["log"] != logfile or type(phase["rc"]) is not int or
            type(phase["wall_ms"]) is not int or phase["wall_ms"] < 0 or
            not all(isinstance(phase[field], str) and phase[field].endswith("Z")
                    for field in ("start", "end"))):
        raise Refusal(f"invalid phase status for {logfile}")
    # fromisoformat accepts a trailing "Z" only from Python 3.11; gate hosts may run 3.9.
    def utc(stamp):
        return datetime.fromisoformat(stamp[:-1] + "+00:00")
    try:
        if utc(phase["end"]) < utc(phase["start"]):
            raise ValueError("end precedes start")
    except ValueError as error:
        raise Refusal(f"invalid timestamps in {logfile}: {error}") from error
    return phase["rc"]


def main_work(manifest, index):
    work = manifest["workload"]["shards"][index]["work"]
    return [identity for identity in work if identity != "target test"]


def checked_failure(wrapper, command, guard):
    if guard != 0:
        return 1 if guard == 1 else 2
    # GNU Make also uses rc 2 for a failed target. When Make was observed
    # succeeding, rc 2 belongs to the isolation checker, not to the gate.
    return 2 if command is None or (wrapper == 2 and command == 0) else 1


def worker_status(document):
    command = document["command_rc"]
    guard = document["keychain_guard_rc"]
    if ((command is not None and type(command) is not int)
            or type(guard) is not int or guard not in (0, 1, 2)
            or (guard != 2 and command is None)):
        raise Refusal("invalid worker-keychain guard or Make status")
    return command, guard


def validate_main(receipt, manifest, request, index):
    expect_fields(receipt, MAIN_FIELDS, "main receipt")
    if receipt["kind"] != "split-check-main":
        raise Refusal("invalid main receipt kind")
    check_identity(receipt, manifest, request, index)
    build_rc = phase_status(receipt["build"], "build.log")
    check_rc = phase_status(receipt["checked"], "main.log")
    command_rc, guard_rc = worker_status(receipt)
    if (build_rc, check_rc, command_rc, guard_rc) != (0, 0, 0, 0):
        raise Refusal(f"shard {index} failed: build rc={build_rc}, "
                      f"wrapped rc={check_rc}, Make rc={command_rc}, keychain guard rc={guard_rc}",
                      1 if build_rc else checked_failure(check_rc, command_rc, guard_rc))
    if receipt["work"] != main_work(manifest, index):
        raise Refusal(f"shard {index} completed work differs from its main assignment", 1)
    if not isinstance(receipt["worktree"], str) or not Path(receipt["worktree"]).is_absolute():
        raise Refusal(f"invalid worktree evidence for shard {index}")
    artifacts = receipt["artifacts"]
    if (not isinstance(artifacts, dict) or artifacts.keys() != set(BUILD_OUTPUTS) or
            not all(hex_digest(value) for value in artifacts.values())):
        raise Refusal(f"invalid build artifact evidence for shard {index}")


def check_terminal(result, manifest, request, index):
    expect_fields(result, "version kind main finish", f"shard {index} terminal result")
    if type(result["version"]) is not int or result["version"] != 1 or result["kind"] != "split-check-result":
        raise Refusal(f"invalid shard {index} terminal result version or kind")
    validate_main(result["main"], manifest, request, index)
    if index == 1 and result["finish"] is not None:
        raise Refusal("unexpected finish receipt on shard 1")
    if index == 0 and not isinstance(result["finish"], dict):
        raise Refusal("missing finish receipt on shard 0")


def verify_results(results, manifest, request):
    if len(results) != 2:
        raise Refusal("expected exactly two terminal shard results")
    for index, result in enumerate(results):
        check_terminal(result, manifest, request, index)
    finish = results[0]["finish"]
    expect_fields(finish, FINISH_FIELDS, "finish receipt")
    if finish["kind"] != "split-check-finish":
        raise Refusal("invalid finish receipt kind")
    check_identity(finish, manifest, request, 0)
    if finish["receipts"] != [digest(canonical(result["main"])) for result in results]:
        raise Refusal("finish receipt belongs to different main receipts")
    if finish["work"] != ["target test"]:
        raise Refusal("finish receipt has missing or unexpected work", 1)
    assignments = [sorted(results[0]["main"]["work"] + finish["work"]), results[1]["main"]["work"]]
    workload = manifest["workload"]
    verify_assignments(workload["work"].keys(), assignments)
    for index, assigned in enumerate(assignments):
        if assigned != workload["shards"][index]["work"]:
            raise Refusal(f"terminal work differs from assignment for shard {index}", 1)


def linux_process_view():
    mounts = Path("/proc/self/mountinfo").read_text().splitlines()
    proc_mount = [line for line in mounts if len(line.split()) > 6 and line.split()[4] == "/proc"]
    if not proc_mount:
        raise Refusal("cannot identify the Linux /proc mount")
    return {"boot": Path("/proc/sys/kernel/random/boot_id").read_text().strip(),
            "pid_namespace": os.readlink("/proc/self/ns/pid"),
            "user_namespace": os.readlink("/proc/self/ns/user"),
            "proc_mount": digest(canonical(proc_mount)), "kernel": platform.release()}


def linux_admit(data, root, env, profile, commit, host, local=False):
    if data is None:
        raise Refusal(f"Linux gate host {host} has no post-fix admission")
    expect_fields(data, LINUX_ADMISSION_FIELDS, "Linux admission")
    if (type(data["version"]) is not int or data["version"] != 1 or data["host"] != host or
            type(data["uid"]) is not int or data["uid"] <= 0 or
            not isinstance(data["evidence"], str) or not data["evidence"].strip() or
            any(type(data[key]) is not int or data[key] != 0
                for key in ("native_rc", "isolation_rc", "check_rc"))):
        raise Refusal(f"invalid Linux gate host admission for {host}")
    profile_matches(data["profile"], profile)
    qualified = full_commit(data["qualification_commit"])
    fixes = [full_commit(data[key]) for key in ("fix_6113", "fix_6193")]
    if fixes[0] == fixes[1]:
        raise Refusal("Linux admission must identify both landed fixes")
    for fix in fixes:
        for descendant in (qualified, commit):
            query(["git", "merge-base", "--is-ancestor", fix, descendant], root, env)
    view = data["process_view"]
    expect_fields(view, PROCESS_VIEW_FIELDS, "Linux process view")
    if not all(isinstance(value, str) and value for value in view.values()):
        raise Refusal(f"invalid Linux process view for {host}")
    if local and (data["uid"] != os.geteuid() or view != linux_process_view()):
        raise Refusal(f"Linux process view or user changed since admission for {host}")


def validate_request(request, manifest, root, env):
    expect_fields(request, "version kind run commit manifest hosts admissions", "run request")
    if (type(request["version"]) is not int or request["version"] != 1 or
            request["kind"] != "split-check-request" or not hex_digest(request["run"], 32)):
        raise Refusal("invalid run request identity")
    if request["commit"] != manifest["commit"] or request["manifest"] != digest(canonical(manifest)):
        raise Refusal("run request commit or manifest mismatch")
    hosts, admissions = request["hosts"], request["admissions"]
    if (not isinstance(hosts, list) or len(hosts) != 2 or
            not all(isinstance(host, str) and re.fullmatch(r"[A-Za-z0-9_.-]+", host) for host in hosts) or
            hosts[0] == hosts[1]):
        raise Refusal("run request requires two distinct host identities")
    if not isinstance(admissions, list) or len(admissions) != 2:
        raise Refusal("run request requires an admission slot for both hosts")
    for host, admission in zip(hosts, admissions):
        if manifest["profile"]["goos"] == "linux":
            linux_admit(admission, root, env, manifest["profile"], manifest["commit"], host)
        elif admission is not None:
            raise Refusal(f"Linux admission supplied for non-Linux host {host}")


def require_host(root, env, manifest, request, index):
    expected = request["hosts"][index]
    if socket.gethostname() != expected:
        raise Refusal(f"shard {index} is assigned to host {expected}, observed {socket.gethostname()}")
    if manifest["profile"]["goos"] == "linux":
        linux_admit(request["admissions"][index], root, env, manifest["profile"],
                    manifest["commit"], expected, local=True)


def timestamp():
    return datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")


def logged(argv, log, root, env):
    with log.open("x") as output:
        print("$", shlex.join(argv), file=output, flush=True)
        begin = timestamp()
        start = time.monotonic_ns()
        print(f"{log.name} start={begin}", flush=True)
        status = subprocess.run(argv, cwd=root, env=env, stdout=output, stderr=subprocess.STDOUT)
        end = timestamp()
        wall = (time.monotonic_ns() - start) // 1_000_000
        print(f"{log.name} rc={status.returncode} wall_ms={wall}", file=output, flush=True)
        print(f"{log.name} end={end} rc={status.returncode} wall_ms={wall}", flush=True)
    return {"rc": status.returncode, "start": begin, "end": end, "wall_ms": wall, "log": log.name}


def result_envelope(receipt, finish=None):
    return {"version": 1, "kind": "split-check-result", "main": receipt, "finish": finish}


def make_command(shard):
    return ["make", "-j1", "check-shard-impl", *make_overrides(shard)]


def phase_command(root, env, manifest_path, manifest, evidence, index):
    home = evidence / "homes.noindex" / "main"
    observed = evidence / "main-command.json"
    manifest_digest = digest(canonical(manifest))
    argv = [sys.executable, "-B", "tools/check-runtime-isolation/run-isolated", str(home),
            sys.executable, "-B", "tools/check-shard/check_shard.py", "_protected",
            str(index), manifest_digest, str(manifest_path), str(observed)]
    # Discovery runs outside the isolated HOME. Inside it, leave GOENV unset
    # like plain check so tests can select the default Go config in fixture homes.
    phase_env = dict(env)
    phase_env.pop("GOENV", None)
    phase_result = logged(argv, evidence / "main.log", root, phase_env)
    status, guard, profile = None, 2, None
    if observed.is_file():
        observation = read_object(observed)
        expect_fields(observation, "command_rc keychain_guard_rc profile argv wrapper", "checked Make evidence")
        if observation["argv"] != make_command(manifest["workload"]["shards"][index]):
            raise Refusal("checked Make arguments differ from the validated main plan")
        if observation["wrapper"] != list(WORKER_WRAPPER):
            raise Refusal("checked worker-keychain wrapper differs from the validated main plan")
        status, guard = worker_status(observation)
        profile = observation["profile"]
    if phase_result["rc"] == 0 and (status, guard) != (0, 0):
        raise Refusal("missing successful checked Make evidence for main")
    return phase_result, status, guard, profile


def child_phase(argv, root):
    mode, index, manifest_digest, manifest_path, output = argv
    index = int(index)
    manifest_path, output = Path(manifest_path), Path(output)
    if index not in (0, 1):
        raise Refusal("invalid private phase")
    env = os.environ.copy()
    if mode == "_protected":
        preflight = subprocess.run(["internal/scripts/check-build-toolchain"], cwd=root, env=env)
        if preflight.returncode:
            return preflight.returncode
        tmp = Path(env.get("TMPDIR") or "/tmp")
        lock = tmp / f"weft-check-{os.getuid()}.lock"
        if env.get("WEFT_CHECK_NO_LOCK") or env.get("WEFT_CHECK_NO_CPU_LIMIT"):
            raise Refusal("split gate requires the stock lock and CPU policy")
        command = ["internal/scripts/check-lock", str(lock), "sh", "tools/check-cpu-budget/run",
                   sys.executable, "-B", "tools/check-shard/check_shard.py", "_make",
                   str(index), manifest_digest, str(manifest_path), str(output)]
        return subprocess.run(command, cwd=root, env=env).returncode
    manifest = read_object(outside(root, manifest_path))
    if digest(canonical(manifest)) != manifest_digest:
        raise Refusal("manifest changed before checked Make execution")
    outside(root, output)
    profile = go_profile(root, env, checked=True)
    profile_matches(profile, manifest["profile"])
    if checkout(root, env, manifest["commit"], built=True) != manifest["tree"]:
        raise Refusal("checked Make checkout tree does not match manifest")
    command = make_command(manifest["workload"]["shards"][index])
    wrapped = [*WORKER_WRAPPER, *command]
    print("$", shlex.join(wrapped), flush=True)
    with tempfile.TemporaryDirectory(prefix=".worker-guard-", dir=output.parent) as temporary:
        result = Path(temporary) / "status.json"
        status = subprocess.run(wrapped, cwd=root, env={**env, WORKER_RESULT_ENV: str(result)}).returncode
        evidence = read_object(result)
        expect_fields(evidence, "command_rc keychain_guard_rc", "worker-keychain evidence")
        command_rc, guard_rc = worker_status(evidence)
        expected = guard_rc or command_rc
        if expected < 0:
            expected = 128 - expected
        if status != expected:
            raise Refusal("worker-keychain wrapper and status evidence disagree")
    if checkout(root, env, manifest["commit"], built=True) != manifest["tree"]:
        raise Refusal("checked Make checkout tree changed")
    profile_matches(go_profile(root, env, checked=True), profile)
    write_object(output, {**evidence, "profile": profile, "argv": command,
                          "wrapper": list(WORKER_WRAPPER)})
    return status


def terminal_file(root, path, index):
    path = outside(root, path)
    result = read_object(path)
    try:
        expect_fields(result, "version kind main finish", f"shard {index} terminal result")
        check_main_file_shape(result["main"])
        if index == 0:
            expect_fields(result["finish"], FINISH_FIELDS, "finish evidence")
    except Refusal as error:
        raise Refusal(f"partial or invalid receipt {path}: {error}") from error
    return result


def check_main_file_shape(receipt):
    expect_fields(receipt, MAIN_FIELDS, "main evidence")
    phase_status(receipt["build"], "build.log")
    phase_status(receipt["checked"], "main.log")


def read_canonical_manifest(root, env, args):
    path = outside(root, args.manifest)
    supplied = read_object(path)
    expected = make_manifest(root, env, args.commit)
    if supplied != expected or path.read_bytes() != canonical(expected):
        raise Refusal(f"supplied manifest {path} differs from the canonical manifest for {args.commit}")
    return expected


def run_shard(args, root, env, manifest, request):
    index = args.shard
    require_host(root, env, manifest, request, index)
    if checkout(root, env, args.commit, built=False) != manifest["tree"]:
        raise Refusal("pre-build tree differs from manifest")
    evidence = outside(root, args.evidence)
    evidence.mkdir(mode=0o700, parents=True)
    build = logged(["make", "build"], evidence / "build.log", root, env)
    if build["rc"] != 0:
        raise Refusal(f"shard {index} make build failed rc={build['rc']}", 1)
    if checkout(root, env, args.commit, built=True) != manifest["tree"]:
        raise Refusal("post-build tree differs from manifest")
    build_artifacts(root)
    read_canonical_manifest(root, env, args)
    checked, status, guard, profile = phase_command(root, env, outside(root, args.manifest), manifest,
                                                    evidence, index)
    success = (checked["rc"], status, guard) == (0, 0, 0)
    if profile is not None:
        profile_matches(profile, manifest["profile"])
    if checkout(root, env, args.commit, built=True) != manifest["tree"]:
        raise Refusal("post-check tree differs from manifest")
    receipt = {
        **common_identity(manifest, request, index), "kind": "split-check-main",
        "profile": profile if profile is not None else go_profile(root, env),
        "artifacts": build_artifacts(root), "worktree": str(root),
        "build": build, "checked": checked, "command_rc": status,
        "keychain_guard_rc": guard,
        "work": main_work(manifest, index) if success else [],
    }
    write_object(evidence / f"main-{index}.json", receipt)
    if index == 1:
        write_object(evidence / "shard-1.json", result_envelope(receipt))
    if not success:
        raise Refusal(f"shard {index} failed: wrapped rc={checked['rc']}, Make rc={status}, "
                      f"keychain guard rc={guard}", checked_failure(checked["rc"], status, guard))


def finish_shard(args, root, env, manifest, request, main, peer):
    require_host(root, env, manifest, request, 0)
    check_terminal(peer, manifest, request, 1)
    evidence = outside(root, args.evidence)
    validate_main(main, manifest, request, 0)
    if canonical_path(main["worktree"]) != root or build_artifacts(root) != main["artifacts"]:
        raise Refusal("shard 0 worktree or build artifacts changed since its main phase")
    if checkout(root, env, manifest["commit"], built=True) != manifest["tree"]:
        raise Refusal("shard 0 checkout tree changed since its main phase")
    profile = go_profile(root, env)
    profile_matches(profile, manifest["profile"])
    finish = {
        **common_identity(manifest, request, 0), "kind": "split-check-finish",
        "profile": profile,
        "work": ["target test"],
        "receipts": [digest(canonical(main)), digest(canonical(peer["main"]))],
    }
    terminal = result_envelope(main, finish)
    verify_results([terminal, peer], manifest, request)
    write_object(evidence / "shard-0.json", terminal)


def parser():
    root = argparse.ArgumentParser(description=__doc__)
    operations = root.add_subparsers(dest="action", required=True)
    descriptions = {
        "manifest": "derive the canonical manifest from Make and Go",
        "request": "bind a manifest and two hosts to a fresh run",
        "run": "build and execute one shard's main phase",
        "finish": "bind the two successful main receipts immediately",
        "combine": "validate two terminal shards and emit one verdict without waiting",
    }
    for action, description in descriptions.items():
        command = operations.add_parser(action, help=description, description=description)
        command.add_argument("--commit", required=True)
        if action != "manifest":
            command.add_argument("--manifest", required=True, type=Path)
        if action in ("manifest", "request"):
            command.add_argument("--output", required=True, type=Path)
        if action == "request":
            command.add_argument("--host-0", required=True)
            command.add_argument("--host-1", required=True)
            admission_help = (f"operator-issued Linux admission JSON, with {LINUX_ADMISSION_FIELDS}. "
                              f"The process_view object contains {PROCESS_VIEW_FIELDS}.")
            command.add_argument("--linux-admission-0", type=Path, help=admission_help)
            command.add_argument("--linux-admission-1", type=Path, help=admission_help)
        if action in ("run", "finish", "combine"):
            command.add_argument("--request", required=True, type=Path)
        if action in ("run", "finish"):
            command.add_argument("--evidence", required=True, type=Path)
        if action == "run":
            command.add_argument("--shard", type=int, choices=(0, 1), required=True)
        if action == "finish":
            command.add_argument("--peer-shard", required=True, type=Path)
        if action == "combine":
            command.add_argument("--shard-0", required=True, type=Path)
            command.add_argument("--shard-1", required=True, type=Path)
    return root


def dispatch(argv, root):
    root = canonical_path(root)
    if argv and argv[0] in ("_protected", "_make"):
        return child_phase(argv, root)
    args = parser().parse_args(argv)
    full_commit(args.commit)

    # A peer is never polled. Read it before any checkout or toolchain query.
    terminal = None
    main_receipt = None
    if args.action == "finish":
        terminal = terminal_file(root, args.peer_shard, 1)
        path = outside(root, args.evidence) / "main-0.json"
        main_receipt = read_object(path)
        try:
            check_main_file_shape(main_receipt)
        except Refusal as error:
            raise Refusal(f"partial or invalid receipt {path}: {error}") from error
    if args.action == "combine":
        terminal = [terminal_file(root, path, index)
                    for index, path in enumerate((args.shard_0, args.shard_1))]

    env = environment(root)
    if args.action == "manifest":
        write_object(outside(root, args.output), make_manifest(root, env, args.commit))
        return 0
    manifest = read_canonical_manifest(root, env, args)
    if args.action == "request":
        admissions = [read_object(outside(root, path)) if path else None
                      for path in (args.linux_admission_0, args.linux_admission_1)]
        request = {
            "version": 1, "kind": "split-check-request", "run": uuid.uuid4().hex,
            "commit": args.commit, "manifest": digest(canonical(manifest)),
            "hosts": [args.host_0, args.host_1], "admissions": admissions,
        }
        validate_request(request, manifest, root, env)
        write_object(outside(root, args.output), request)
        return 0
    request = read_object(outside(root, args.request))
    validate_request(request, manifest, root, env)
    if args.action == "run":
        run_shard(args, root, env, manifest, request)
    elif args.action == "finish":
        finish_shard(args, root, env, manifest, request, main_receipt, terminal)
    else:
        verify_results(terminal, manifest, request)
        print(f"make check-full equivalent (split): rc=0 commit={args.commit} "
              f"run={request['run']} manifest={request['manifest']}")
    return 0


def main():
    try:
        return dispatch(sys.argv[1:], Path.cwd())
    except Refusal as error:
        print(f"check-shard: {error}", file=sys.stderr)
        return error.status
    except (OSError, ValueError, TypeError, KeyError, RecursionError) as error:
        print(f"check-shard: cannot evaluate: {error}", file=sys.stderr)
        return 2
    except KeyboardInterrupt:
        print("check-shard: interrupted", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
