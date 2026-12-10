#!/bin/sh
# Task 1221; 2026-11-08. Test-only native verification and tracked-input controls.
# Derived jq, verified module cache and a recorded random machine-id precede the offline run.
# No checkout mount: the only input is filtered selected-commit blobs and explicit
# nonsecret control metadata. The coordinator owns the native host and its slot.
exec python3 - "$0" "$@" <<'PY'
import argparse
import base64
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import secrets
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time


RECIPE = "test/e2e/testdata/worker-hardening/run-linux-arm64.sh"
PACKAGE = "./test/e2e/capstones/workerhardening"
REGISTRY = "test/e2e/capstones/workerhardening/worker_hardening_capstone_test.go"
CONTROL = "__recipe__/manifest.json"
# Independent of the generated manifest; mutations cannot redefine this oracle.
CANARIES = {
    ".env": b"synthetic ignored input canary\n",
    "untracked-source-canary.txt": b"synthetic untracked input canary\n",
    "credentials.json": b"synthetic denied input canary\n",
    "neutral-ignore-canary.txt": b"synthetic neutral ignored input canary\n",
}
CANARY_HASHES = {hashlib.sha256(value).hexdigest() for value in CANARIES.values()}
FIXED_ENV = {
    "HOME": "/tmp", "GOCACHE": "/tmp/gocache", "GOPATH": "/tmp/gopath",
    "GOMODCACHE": "/opt/capstone/gomodcache", "GOFLAGS": "-mod=readonly", "GOTMPDIR": "/tmp/gotmp",
    "TMPDIR": "/tmp", "CGO_ENABLED": "1", "GOTOOLCHAIN": "auto",
    "XDG_CACHE_HOME": "/tmp/cache", "XDG_CONFIG_HOME": "/tmp/config",
    "XDG_DATA_HOME": "/tmp/data", "LC_ALL": "C",
    "GOPROXY": "off", "GOSUMDB": "off", "PYTHONDONTWRITEBYTECODE": "1", "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_TERMINAL_PROMPT": "0",
    "PATH": "/usr/local/go/bin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
}


class Refused(Exception):
    pass


def require(ok, message):
    if not ok:
        raise Refused(message)


def encoded(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


def digest(data):
    return hashlib.sha256(data).hexdigest()


def git(root, *args, data=None, allowed=(0,)):
    # Neither global ignore/config policy nor inherited Git redirection is input.
    env = {"PATH": os.environ.get("PATH", os.defpath), "LC_ALL": "C",
           "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
           "GIT_TERMINAL_PROMPT": "0", "HOME": str(root)}
    command = ["git", "-C", str(root), "-c", "core.hooksPath=/dev/null",
               "-c", "core.excludesFile=/dev/null", "-c", "core.ignoreCase=false", *args]
    print("SOURCE_COMMAND=" + shlex.join(command), flush=True)
    result = subprocess.run(command, input=data, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, env=env, check=False)
    require(result.returncode in allowed,
            "git preparation refused: " + result.stderr.decode(errors="replace"))
    return result.stdout


def local_path(path):
    p = PurePosixPath(path)
    require(path and "\0" not in path and "\\" not in path and
            not p.is_absolute() and all(x not in ("", ".", "..") for x in path.split("/")),
            "unsafe source path")
    require(path == p.as_posix(), "noncanonical source path")
    return p


def credential_path(path):
    for part in local_path(path).parts:
        part = part.lower()
        if (part in (".aws", ".gcloud", ".ssh", ".docker", ".kube", ".netrc",
                     ".gitconfig", ".git-credentials", ".npmrc", ".pypirc",
                     "credentials.json", ".env", "auth.json", "tokens.json") or part.startswith(".env.") or
                part.endswith("-sa-key.json") or
                (part.startswith("service-account") and part.endswith(".json"))):
            return True
    return False


def private_path(path):
    parts = local_path(path).parts
    return (any(p in (".git", ".lane", ".weft", ".codex", ".agents", ".claude",
                      ".pi", "__recipe__", "node_modules", ".cache", "__pycache__")
                for p in parts) or
            path.endswith((".db", ".db-shm", ".db-wal", ".sqlite", ".sqlite3")))


def tracked_entries(worktree, commit):
    raw = git(worktree, "ls-tree", "-r", "-z", "--full-tree", commit)
    entries = []
    for item in raw.split(b"\0"):
        if not item:
            continue
        header, path = item.split(b"\t", 1)
        mode, kind, oid = header.decode("ascii").split()
        path = path.decode("utf-8", errors="strict")
        local_path(path)
        entries.append({"path": path, "mode": mode, "kind": kind, "oid": oid})
    return entries


def blob(worktree, oid):
    return git(worktree, "cat-file", "blob", oid)


def selected_ignored(worktree, entries, private):
    policy = private / "ignore-policy"
    policy.mkdir()
    git(policy, "init", "-q")
    for entry in entries:
        if (PurePosixPath(entry["path"]).name == ".gitignore" and
                not private_path(entry["path"]) and not credential_path(entry["path"])):
            require(entry["mode"] in ("100644", "100755") and entry["kind"] == "blob",
                    "nonregular ignore policy")
            target = policy / entry["path"]
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(blob(worktree, entry["oid"]))
    names = [e["path"] for e in entries]
    result = git(policy, "check-ignore", "--no-index", "-z", "--stdin",
                 data=("\0".join(names) + "\0").encode(), allowed=(0, 1))
    return set(result.decode("utf-8").rstrip("\0").split("\0")) - {""}


def toolchain(data):
    directives = {"go": [], "toolchain": []}
    for line in data.decode("utf-8").splitlines():
        line = line.split("//", 1)[0].strip()
        if re.match(r"^(go|toolchain)(?:\s|$)", line):
            fields = line.split()
            require(len(fields) == 2, "malformed toolchain directive")
            directives[fields[0]].append(fields[1])
    go, tool = directives["go"], directives["toolchain"]
    require(len(go) == 1 and len(tool) <= 1, "ambiguous toolchain directives")
    require(re.fullmatch(r"[1-9][0-9]*\.[0-9]+(?:\.[0-9]+)?", go[0]),
            "malformed language version")
    require(not tool or tool[0].startswith("go"), "toolchain must name one concrete release")
    version = tool[0].removeprefix("go") if tool else go[0]
    require(re.fullmatch(r"[1-9][0-9]*\.[0-9]+(?:\.[0-9]+)?", version),
            "toolchain must name one concrete release")
    if version.count(".") == 1:
        version += ".0"
    return version


def build_payload(worktree, revision, out, task, script_hash):
    commit = git(worktree, "rev-parse", "--verify", "--end-of-options",
                 revision + "^{commit}").decode().strip()
    entries = tracked_entries(worktree, commit)
    with tempfile.TemporaryDirectory(prefix="arm64-policy-", dir="/tmp") as private:
        ignored = selected_ignored(worktree, entries, Path(private))
    admitted, excluded = [], []
    for entry in entries:
        path = entry["path"]
        reason = ""
        if private_path(path):
            reason = "private metadata/runtime/cache"
        if credential_path(path):  # Credential admission control.
            reason = "credential"
        if path in ignored:  # Selected-tree ignore admission control.
            reason = "selected ignore policy"
        if reason:
            excluded.append({"path": path, "reason": reason})
            continue
        require(entry["kind"] == "blob" and entry["mode"] in ("100644", "100755"),
                "nonregular tracked input: " + path)
        admitted.append(entry)
    admitted.sort(key=lambda e: e["path"])
    require(len({e["path"] for e in admitted}) == len(admitted), "duplicate selected path")
    config = next((e for name in ("go.work", "go.mod") for e in admitted
                   if e["path"] == name), None)
    require(config is not None, "required toolchain input excluded or absent")
    # If go.work is selected but denied, never fall back to a different go.mod.
    require(not any(e["path"] == "go.work" for e in entries) or config["path"] == "go.work",
            "selected go.work excluded")
    version = toolchain(blob(worktree, config["oid"]))
    manifest, contents = [], []
    # One persistent batch process avoids a subprocess per tracked file.
    env = {"PATH": os.environ.get("PATH", os.defpath), "HOME": str(out),
           "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}
    command = ["git", "-C", str(worktree), "cat-file", "--batch"]
    with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, env=env) as process:
        try:
            for entry in admitted:
                process.stdin.write((entry["oid"] + "\n").encode())
                process.stdin.flush()
                header = process.stdout.readline().decode().split()
                require(len(header) == 3 and header[1] == "blob", "blob read refused")
                data = process.stdout.read(int(header[2]))
                require(len(data) == int(header[2]) and process.stdout.read(1) == b"\n",
                        "incomplete selected blob")
                manifest.append({"path": entry["path"], "mode": int(entry["mode"], 8) & 0o777,
                                 "blob": entry["oid"], "sha256": digest(data), "size": len(data)})
                contents.append(data)
        finally:
            process.stdin.close()
        require(process.wait() == 0, "batch blob reader failed")
    meta = {"format": 1, "task": task, "date": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "commit": commit, "toolchain": version, "image_tag": "golang:" + version,
            "script_sha256": script_hash, "manifest": manifest,
            "manifest_sha256": digest(encoded(manifest)), "excluded": excluded}
    archive = out / "source.tar"
    with tarfile.open(archive, "w", format=tarfile.PAX_FORMAT) as target:
        def add(name, data, mode):
            item = tarfile.TarInfo(name)
            item.mode, item.size, item.mtime = mode, len(data), 0
            target.addfile(item, io.BytesIO(data))
        add(CONTROL, encoded(meta), 0o600)
        for entry, data in zip(manifest, contents):
            add("source/" + entry["path"], data, entry["mode"])
    (out / "manifest.json").write_bytes(encoded(meta) + b"\n")
    print("PAYLOAD " + json.dumps({k: v for k, v in meta.items()
                                 if k not in ("manifest", "excluded")}, sort_keys=True), flush=True)
    print("ARCHIVE_SHA256=" + digest(archive.read_bytes()), flush=True)
    return archive, meta


def check_payload(archive, extract=None, fixture_control=False):
    # This SAME checker runs on host controls and inside the native container,
    # before extraction or any build. Its canary labels do not come from metadata.
    with tarfile.open(archive, "r:") as payload:
        items = payload.getmembers()
        require(items and items[0].name == CONTROL and items[0].isfile(),
                "missing payload control manifest")
        meta = json.loads(payload.extractfile(items[0]).read())
        require(meta["format"] == 1 and digest(encoded(meta["manifest"])) == meta["manifest_sha256"],
                "manifest digest mismatch")
        expected = {entry["path"]: entry for entry in meta["manifest"]}
        require(len(expected) == len(meta["manifest"]), "duplicate manifest path")
        require(list(expected) == sorted(expected), "unsorted manifest")
        seen = set()
        verified = []
        for item in items[1:]:
            require(item.isfile() and item.name.startswith("source/"), "nonregular or extra archive entry")
            path = item.name.removeprefix("source/")
            parts = local_path(path).parts
            require(not any(p in CANARIES for p in parts), "payload canary path admitted: " + path)
            require(not private_path(path) and not credential_path(path), "private input admitted")
            require(path in expected and path not in seen, "extra or duplicate archive path")
            entry = expected[path]
            data = payload.extractfile(item).read()
            require(digest(data) not in CANARY_HASHES, "payload canary bytes admitted")
            require(item.mode == entry["mode"] and item.mode in (0o644, 0o755) and
                    item.size == entry["size"] and digest(data) == entry["sha256"],
                    "payload content/mode mismatch")
            seen.add(path)
            verified.append((path, item.mode, data))
        require(seen == set(expected), "manifest member missing")
        end = max(item.offset_data + ((item.size + 511) // 512) * 512 for item in items)
        with archive.open("rb") as raw:
            raw.seek(end)
            while True:
                padding = raw.read(65536)
                if not padding:
                    break
                require(not any(padding), "trailing archive bytes outside manifest")
        config = next((path for path in ("go.work", "go.mod") if path in expected), None)
        require(config is not None, "toolchain input missing")
        data = next(data for path, mode, data in verified if path == config)
        require(toolchain(data) == meta["toolchain"] and
                meta["image_tag"] == "golang:" + meta["toolchain"], "toolchain provenance mismatch")
        if fixture_control:
            require("tracked-source-control.txt" in expected, "positive fixture control missing")
            require(any(path == "tracked-source-control.txt" and data == b"tracked positive control\n"
                        for path, mode, data in verified), "positive fixture control missing")
        if extract is not None:
            require(not extract.exists(), "extraction destination already exists")
            extract.mkdir(mode=0o700)
            for path, mode, data in verified:
                destination = extract / path
                destination.parent.mkdir(parents=True, exist_ok=True)
                destination.write_bytes(data)
                destination.chmod(mode)
            for canary in CANARIES:
                require(not list(extract.rglob(canary)), "extracted canary present: " + canary)
    print("PAYLOAD_CHECK=PASS files=" + str(len(seen)), flush=True)
    return meta


def fixture(root, version):
    git(root, "init", "-q")
    (root / "go.work").write_text("go " + version + "\ntoolchain go" + version + "\n")
    (root / "tracked-source-control.txt").write_bytes(b"tracked positive control\n")
    for name, data in CANARIES.items():
        (root / name).write_bytes(data)
    git(root, "add", "go.work", "tracked-source-control.txt", "credentials.json", "neutral-ignore-canary.txt")
    commit = ("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid",
              "commit", "-qm")
    git(root, *commit, "tracked fixture")
    (root / ".gitignore").write_text("/.env\n/neutral-ignore-canary.txt\n")
    git(root, "add", ".gitignore")
    git(root, *commit, "selected ignore rules")


def self_check(script_hash, version):
    with tempfile.TemporaryDirectory(prefix="arm64-selfcheck-", dir="/tmp") as private:
        root, out = Path(private) / "repo", Path(private) / "payload"
        root.mkdir()
        out.mkdir()
        fixture(root, version)
        archive, meta = build_payload(root, "HEAD", out, "1221", script_hash)
        check_payload(archive, fixture_control=True)
        require("neutral-ignore-canary.txt" in {e["path"] for e in meta["excluded"]},
                "committed ignored fixture was not excluded")


def test_arguments(args):
    if not args:
        args = ["-timeout=30m", "-race", "-count=1", "-v", "-p=1", "-parallel=1",
                "-run=^TestWorkerHardeningCapstone$/^(ContainerInput|Base|A|B|C|D|E)$", PACKAGE]
    values = {}
    packages = []
    i = 0
    while i < len(args):
        arg = args[i]
        if not arg.startswith("-"):
            packages.append(arg)
        else:
            name, sep, value = arg.partition("=")
            require(name in ("-race", "-v", "-json", "-count", "-timeout", "-p", "-parallel", "-run"),
                    "unsafe or unsupported go test argument: " + name)
            require(name not in values, "duplicate go test flag: " + name)
            if not sep and name not in ("-race", "-v", "-json"):
                i += 1
                require(i < len(args), "missing go test flag value")
                value = args[i]
            values[name] = value if sep or name not in ("-race", "-v", "-json") else "true"
        i += 1
    require(values.get("-race") == "true" and values.get("-count") == "1",
            "require exactly -race and -count=1")
    require(values.get("-p", "1") == "1" and values.get("-parallel", "1") == "1",
            "e2e package must be serialized")
    require(packages == [PACKAGE], "require the single capstone package")
    if "-p" not in values:
        args = ["-p=1", *args]
    if "-parallel" not in values:
        args = ["-parallel=1", *args]
    if "-timeout" not in values:
        args = ["-timeout=30m", *args]
    if "-v" not in values and "-json" not in values:
        args = ["-v", *args]
    require(values.get("-v", "true") != "false" or values.get("-json") == "true",
            "verbose or JSON evidence required")
    return args


def admission(args):
    began = time.monotonic()
    while True:
        # Linux native slot has no Darwin lock path. Every Go invocation, including
        # build-tool children, uses this shim; coordinator owns host-slot admission.
        load = subprocess.check_output(["uptime"], text=True).strip()
        with open("/tmp/go-admission.log", "a", encoding="utf-8") as output:
            output.write(json.dumps({"date": time.time(), "load": load, "argv": args}) + "\n")
        if os.getloadavg()[0] <= 40:
            return
        require(time.monotonic() - began < 1800, "BLOCKED: load1 above 40 for 30 minutes")
        time.sleep(60)  # Admission pacing only; never scenario synchronization.


def load_record(label):
    print(label + "=" + Path("/proc/loadavg").read_text().strip(), flush=True)


def inner(archive_hash, machine_id, args):
    rc = 2
    try:
        os.environ.clear()
        os.environ.update(FIXED_ENV)
        check_machine_id(Path("/etc/machine-id"), machine_id)
        require(os.uname().machine == "aarch64", "native architecture must be aarch64")
        print("NATIVE " + json.dumps({"uname": list(os.uname()), "cpus": os.cpu_count()}), flush=True)
        for tool in ("gcc", "git", "make", "python3", "bash", "ps", "uptime", "sha256sum", "jq"):
            require(shutil.which(tool), "missing native prerequisite: " + tool)
        jq_version = subprocess.check_output(["dpkg-query", "-W", "-f=${Version}", "jq"], text=True).strip()
        require(jq_version == Path("/usr/local/share/capstone-jq-version").read_text().strip(), "jq package provenance mismatch")
        print("JQ_PACKAGE_VERSION=" + jq_version, flush=True)
        for path in ("gocache", "gopath", "gotmp", "cache", "config", "data", "control", "bin"):
            (Path("/tmp") / path).mkdir(exist_ok=True)
        archive = Path("/tmp/input.tar")
        with archive.open("wb") as output:
            shutil.copyfileobj(sys.stdin.buffer, output)
        require(digest(archive.read_bytes()) == archive_hash, "streamed archive digest mismatch")
        source = Path("/tmp/source")
        meta = check_payload(archive, extract=source)
        print("SELECTED " + json.dumps({k: v for k, v in meta.items()
                                       if k not in ("manifest", "excluded")}, sort_keys=True), flush=True)
        script = source / RECIPE
        require(script.is_file() and digest(script.read_bytes()) == meta["script_sha256"],
                "executing recipe must match the selected committed recipe")
        require((source / "test/e2e/capstones/workerhardening/container_input_test.go").is_file(),
                "container controls must be committed in the selected candidate")
        code = script.read_text().split("<<'PY'\n", 1)[1].rsplit("\nPY\n", 1)[0]
        Path("/tmp/control/recipe.py").write_text(code)
        shim = Path("/tmp/bin/go")
        shim.write_text("#!/bin/sh\nexec python3 /tmp/control/recipe.py --go-gate \"$@\"\n")
        shim.chmod(0o700)
        os.environ["PATH"] = "/tmp/bin:" + FIXED_ENV["PATH"]
        version = subprocess.check_output(["go", "env", "GOVERSION", "GOOS", "GOARCH"], text=True).split()
        require(version == ["go" + meta["toolchain"], "linux", "arm64"], "image toolchain/platform mismatch")
        print("GCC=" + subprocess.check_output(["gcc", "--version"], text=True).splitlines()[0], flush=True)
        require(Path(FIXED_ENV["GOMODCACHE"]).is_dir() and subprocess.check_output(["go", "env", "GOMODCACHE"], text=True).strip() == FIXED_ENV["GOMODCACHE"], "baked module cache missing or not selected")
        probe = Path("/tmp/race-probe")
        probe.mkdir()
        (probe / "go.mod").write_text("module nativeprobe\n\ngo " + meta["toolchain"] + "\n")
        (probe / "probe_test.go").write_text("package nativeprobe\nimport \"testing\"\nfunc TestNativeRace(t *testing.T) {}\n")
        probe_env = dict(os.environ, GOWORK="off")
        result = subprocess.run(["go", "test", "-race", "-count=1", "-timeout=1m", "./..."],
                                cwd=probe, env=probe_env, check=False)
        require(result.returncode == 0, "native toolchain lacks working cgo/race support")
        # The isolation wrapper observes ONLY synthetic /tmp/.weft; there is no
        # operator home mount. RunTests creates another private test HOME.
        require("WEFT_RUNTIME_DIR" not in os.environ, "runtime override at wrapper boundary")
        git(source, "init", "-q")
        git(source, "add", ".")
        git(source, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid",
            "commit", "-qm", "selected source snapshot")
        print("SYNTHETIC_COMMIT=" + git(source, "rev-parse", "HEAD").decode().strip(), flush=True)
        for command in (["make", "stage-bundled-package"],
                        ["go", "build", "-race", "-buildvcs=false", "-o",
                         "internal/plugin/bundled/staged/weft-local/bin/weft-local", "./cmd/weft-local"]):
            print("PREPARE=" + shlex.join(command), flush=True)
            result = subprocess.run(command, cwd=source, check=False)
            require(result.returncode == 0, "native staging prerequisite failed")
        registry = (source / REGISTRY).read_text()
        present = [arm for arm in ("Base", "A", "B", "C", "D", "E")
                   if re.search(r't\.Run\("' + arm + r'"', registry)]
        require(all(arm in present for arm in ("Base", "B", "C", "D")), "merged carrier arm missing")
        missing = [arm for arm in ("A", "E") if arm not in present]
        print("BIND AT MERGE: " + (",".join(missing) if missing else "none"), flush=True)
        print("SCOPE=" + ("PARTIAL; full acceptance unavailable" if missing else "FULL required arm set"), flush=True)
        command = ["python3", "tools/check-runtime-isolation/check.py", "go", "test", *test_arguments(args)]
        print("TEST_COMMAND=" + shlex.join(command), flush=True)
        passed = set()
        skipped = False
        load_record("LOAD_BEFORE")
        try:
            with Path("/tmp/test-output.txt").open("w") as log:
                with subprocess.Popen(command, cwd=source, stdout=subprocess.PIPE,
                                      stderr=subprocess.STDOUT, text=True) as child:
                    for line in child.stdout:
                        print(line, end="", flush=True)
                        log.write(line)
                        match = re.search(r"--- PASS: (TestWorkerHardeningCapstone[^\s]*)", line)
                        if match:
                            passed.add(match[1])
                        if line.startswith("{"):
                            try:
                                event = json.loads(line)
                                if event.get("Action") == "pass" and event.get("Test"):
                                    passed.add(event["Test"])
                            except json.JSONDecodeError:
                                pass
                        skipped = skipped or "--- SKIP:" in line or '"Action":"skip"' in line or "no tests to run" in line
                    rc = child.wait()
        finally:
            load_record("LOAD_AFTER")
        if rc == 0:
            require(not skipped, "active skip/no-tests is not acceptance")
            for arm in present:
                prefix = "TestWorkerHardeningCapstone/" + arm
                require(prefix in passed and
                        any(p.startswith(prefix + "/") and p.endswith("/Composed") for p in passed) and
                        any(p.startswith(prefix + "/") and p.endswith("/Assembled") for p in passed),
                        "required composed/assembled arm did not pass: " + arm)
        print("FULL_ACCEPTANCE=" + ("YES" if rc == 0 and not missing else "NO"), flush=True)
    except (Refused, OSError, ValueError, KeyError, tarfile.TarError, subprocess.SubprocessError) as error:
        print("NATIVE_ERROR=" + str(error), file=sys.stderr, flush=True)
        rc = 2
    print("RC=" + str(rc), flush=True)
    return rc


def module_inputs(worktree, revision):
    commit = git(worktree, "rev-parse", "--verify", "--end-of-options", revision + "^{commit}").decode().strip()
    entries = {e["path"]: e for e in tracked_entries(worktree, commit)}
    result = {}
    def take(path, required=False):
        require(not private_path(path) and not credential_path(path), "module metadata path denied")
        require(not required or path in entries, "required module metadata missing: " + path)
        if path in entries:
            entry = entries[path]
            require(entry["kind"] == "blob" and entry["mode"] in ("100644", "100755"), "nonregular module metadata")
            result[path] = blob(worktree, entry["oid"]).decode("utf-8")
    take("go.work")
    modules = ["."]
    if "go.work" in result:
        modules = []
        block = False
        for line in result["go.work"].splitlines():
            line = line.split("//", 1)[0].strip()
            if line == "use (":
                block = True
                continue
            if block and line == ")":
                block = False
                continue
            if block and line:
                modules.append(line)
            elif line.startswith("use "):
                modules.append(line[4:].strip())
        require(modules, "workspace use entries missing")
        take("go.work.sum")
    normalized = []
    for directory in modules:
        directory = directory.removeprefix("./")
        if directory != ".":
            local_path(directory)
        prefix = "" if directory == "." else directory + "/"
        take(prefix + "go.mod", required=True)
        take(prefix + "go.sum")
        normalized.append(directory)
    return result, normalized


def check_machine_id(path, expected):
    require(path.is_file(), "machine-id missing")
    data = path.read_bytes()
    require(re.fullmatch(rb"[0-9a-f]{32}\n", data), "malformed machine-id")
    require(re.fullmatch(r"[0-9a-f]{32}", expected) and data == (expected + "\n").encode(),
            "machine-id differs from derived image record")
    print("MACHINE_ID=" + expected, flush=True)


def derived_plan(base, recipe_hash, inputs, modules, machine_id):
    require(re.fullmatch(r"[0-9a-f]{32}", machine_id), "malformed machine-id label")
    require(re.fullmatch(r"(?:docker.io/library/)?golang@sha256:[0-9a-f]{64}", base),
            "derived base must be the resolved immutable golang digest")
    require(re.fullmatch(r"[0-9a-f]{64}", recipe_hash), "invalid recipe digest")
    sums = {path: digest(value.encode()) for path, value in inputs.items() if path.endswith(".sum")}
    metadata_hash = digest(encoded(inputs))
    key = digest(encoded({"base": base, "recipe": recipe_hash, "metadata": metadata_hash, "sums": sums, "machine_id": machine_id}))
    material = base64.b64encode(encoded(inputs)).decode()
    unpack = ("import base64,json,pathlib; d=json.loads(base64.b64decode(" + repr(material) + ")); "
              "[(pathlib.Path(p).parent.mkdir(parents=True,exist_ok=True), pathlib.Path(p).write_text(v)) for p,v in d.items()]")
    dockerfile = ("FROM " + base + "\n"
                  "LABEL capstone.base=" + base + " capstone.recipe=" + recipe_hash + " capstone.metadata=" + metadata_hash + " capstone.machine-id=" + machine_id + "\n"
                  "RUN printf '%s\\n' '" + machine_id + "' > /etc/machine-id\n"
                  "RUN apt-get update && apt-get install -y --no-install-recommends jq "
                  "&& dpkg-query -W '-f=${Version}\\n' jq > /usr/local/share/capstone-jq-version "
                  "&& printf 'JQ_PACKAGE_VERSION=' && cat /usr/local/share/capstone-jq-version "
                  "&& rm -rf /var/lib/apt/lists/*\n"
                  "ENV GOMODCACHE=/opt/capstone/gomodcache GOFLAGS=-mod=readonly\n"
                  "WORKDIR /opt/capstone/metadata\n"
                  "RUN python3 -c " + shlex.quote(unpack) + "\n"
                  "RUN go mod download all" + "".join(" && (cd " + shlex.quote(directory) + " && go mod verify)" for directory in modules) + "\n")
    return {"tag": "capstone-arm64-jq:" + key, "base": base,
            "recipe": recipe_hash, "machine_id": machine_id, "dockerfile": dockerfile, "run_network": "none", "sum_hashes": sums, "metadata_sha256": metadata_hash, "goproxy": FIXED_ENV["GOPROXY"]}


def derived_image(base, recipe_hash, inputs, modules):
    metadata_hash = digest(encoded(inputs))
    listing = subprocess.run(["docker", "image", "ls", "--no-trunc", "--format", "{{.ID}}",
                              "--filter", "label=capstone.base=" + base,
                              "--filter", "label=capstone.recipe=" + recipe_hash,
                              "--filter", "label=capstone.metadata=" + metadata_hash],
                             stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False)
    require(listing.returncode == 0, "derived image lookup failed: " + listing.stderr)
    reused = False
    for image_id in sorted(set(listing.stdout.split())):
        query = subprocess.run(["docker", "image", "inspect", image_id],
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False)
        require(query.returncode == 0, "derived candidate inspection failed: " + query.stderr)
        candidates = json.loads(query.stdout)
        if len(candidates) != 1:
            continue
        candidate = candidates[0]
        labels = candidate.get("Config", {}).get("Labels", {}) or {}
        machine_id = labels.get("capstone.machine-id", "")
        if not re.fullmatch(r"[0-9a-f]{32}", machine_id):
            continue
        plan = derived_plan(base, recipe_hash, inputs, modules, machine_id)
        if (labels.get("capstone.base") == base and labels.get("capstone.recipe") == recipe_hash and
                labels.get("capstone.metadata") == metadata_hash and
                plan["tag"] in (candidate.get("RepoTags") or []) and
                candidate.get("Architecture") == "arm64" and candidate.get("Os") == "linux" and
                re.fullmatch(r"sha256:[0-9a-f]{64}", candidate.get("Id", ""))):
            reused = True
            break
    if not reused:
        machine_id = secrets.token_hex(16)  # Host-side CSPRNG; never the operator's machine identity.
        plan = derived_plan(base, recipe_hash, inputs, modules, machine_id)
        print("DERIVED_BUILD=" + json.dumps(plan, sort_keys=True), flush=True)
        result = subprocess.run(["docker", "build", "--platform", "linux/arm64", "--tag", plan["tag"], "-"],
                                input=plan["dockerfile"], text=True, check=False)
        require(result.returncode == 0, "derived image build failed; no image fallback")
        query = subprocess.run(["docker", "image", "inspect", plan["tag"]],
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False)
        require(query.returncode == 0, "derived image inspection failed")
    records = json.loads(query.stdout)
    require(len(records) == 1, "ambiguous derived image")
    image = records[0]
    labels = image.get("Config", {}).get("Labels", {}) or {}
    require(labels.get("capstone.base") == base and labels.get("capstone.recipe") == recipe_hash and labels.get("capstone.metadata") == plan["metadata_sha256"] and labels.get("capstone.machine-id") == machine_id,
            "derived image cache provenance mismatch; no fallback")
    require(image.get("Architecture") == "arm64" and image.get("Os") == "linux" and
            re.fullmatch(r"sha256:[0-9a-f]{64}", image.get("Id", "")), "invalid derived native image digest")
    # Locally built images have an immutable configuration digest (Id), not a
    # registry RepoDigest. Run by that digest, never by the mutable local tag.
    print("DERIVED_IMAGE=" + json.dumps({"tag": plan["tag"], "digest": image["Id"],
          "digest_kind": "local-image-config", "base_digest": base,
          "machine_id": machine_id, "recipe_sha256": recipe_hash, "sum_hashes": plan["sum_hashes"], "metadata_sha256": plan["metadata_sha256"], "reused": reused}, sort_keys=True), flush=True)
    return image["Id"], machine_id


def temporary_output(path):
    path = Path(path).resolve()
    bases = {Path("/tmp").resolve(), Path(tempfile.gettempdir()).resolve()}
    require(any(base in path.parents for base in bases), "payload output/check must be in an owned temporary directory")
    require(path.exists(), "temporary output/check input missing")
    return path


def main(script_path, argv):
    parser = argparse.ArgumentParser(description="Tracked-only native race recipe; no checkout mounts.")
    parser.add_argument("--worktree")
    parser.add_argument("--image-plan")
    parser.add_argument("--machine-id")
    parser.add_argument("--check-machine-id")
    parser.add_argument("--revision", default="HEAD")
    parser.add_argument("--task", default="1221")
    parser.add_argument("--payload-only", action="store_true")
    parser.add_argument("--output")
    parser.add_argument("--check-payload")
    parser.add_argument("--fixture-controls", action="store_true")
    parser.add_argument("test_args", nargs=argparse.REMAINDER)
    options = parser.parse_args(argv)
    if options.check_machine_id:
        check_machine_id(temporary_output(Path(options.check_machine_id).parent) / Path(options.check_machine_id).name, options.machine_id or "")
        return 0
    if options.image_plan:
        require(options.worktree, "--worktree is required for the selected module plan")
        inputs, modules = module_inputs(Path(options.worktree).resolve(), options.revision)
        print("IMAGE_PLAN=" + json.dumps(derived_plan(options.image_plan, digest(Path(script_path).read_bytes()), inputs, modules, options.machine_id or secrets.token_hex(16)), sort_keys=True))
        return 0
    if options.check_payload:
        check_payload(temporary_output(options.check_payload), fixture_control=options.fixture_controls)
        return 0
    require(options.worktree, "--worktree is required")
    require(re.fullmatch(r"[A-Za-z0-9_.-]{1,32}", options.task), "invalid task provenance label")
    args = options.test_args
    if args[:1] == ["--"]:
        args = args[1:]
    args = test_arguments(args)
    script_bytes = Path(script_path).read_bytes()
    script_hash = digest(script_bytes)
    with tempfile.TemporaryDirectory(prefix="arm64-input-", dir="/tmp") as private:
        out = temporary_output(options.output) if options.output else Path(private)
        require(out.is_dir(), "payload output is not a directory")
        worktree = Path(options.worktree).resolve()
        require(out != worktree and worktree not in out.parents, "payload output must be outside the checkout")
        archive, meta = build_payload(worktree, options.revision, out,
                                      options.task, script_hash)
        check_payload(archive, fixture_control=options.fixture_controls)
        if options.payload_only:
            print("PAYLOAD_ONLY=PASS", flush=True)
            return 0
        require(not options.output, "--output is only for temporary payload controls")
        require(os.uname().machine in ("arm64", "aarch64"), "native recipe requires an arm64 host, not emulation")
        print("HOST=" + json.dumps({"uname": list(os.uname()), "cpus": os.cpu_count()}), flush=True)
        self_check(script_hash, meta["toolchain"])
        entries = {entry["path"]: entry for entry in meta["manifest"]}
        require(RECIPE in entries and entries[RECIPE]["sha256"] == script_hash,
                "executing recipe must match the selected committed recipe")
        require("test/e2e/capstones/workerhardening/container_input_test.go" in entries,
                "container controls must be committed in the selected candidate")
        require(REGISTRY in entries, "capstone registry missing from selected commit")
        registry = blob(Path(options.worktree).resolve(), entries[REGISTRY]["blob"]).decode()
        missing = [arm for arm in ("A", "E") if not re.search(r't\.Run\("' + arm + r'"', registry)]
        print("BIND AT MERGE: " + (",".join(missing) if missing else "none"), flush=True)
        print("SCOPE=" + ("PARTIAL; full acceptance unavailable" if missing else "FULL required arm set"), flush=True)
        print("REQUESTED_GO_TEST_ARGS=" + shlex.join(args), flush=True)
        print("HOST_LOAD=" + subprocess.check_output(["uptime"], text=True).strip(), flush=True)
        engine_arch = subprocess.check_output(["docker", "info", "--format", "{{.Architecture}}"], text=True).strip()
        require(engine_arch in ("arm64", "aarch64"), "container engine must be native arm64, not emulation")
        print("ENGINE_ARCH=" + engine_arch, flush=True)
        subprocess.run(["docker", "pull", "--platform", "linux/arm64", meta["image_tag"]], check=True)
        inspection = json.loads(subprocess.check_output(
            ["docker", "image", "inspect", meta["image_tag"]], text=True))
        require(len(inspection) == 1, "ambiguous image inspection")
        image = inspection[0]
        refs = [ref for ref in image.get("RepoDigests", [])
                if re.fullmatch(r"(?:docker.io/library/)?golang@sha256:[0-9a-f]{64}", ref)]
        require(image.get("Architecture") == "arm64" and image.get("Os") == "linux" and len(refs) == 1,
                "missing immutable native image digest/platform")
        print("IMAGE=" + json.dumps({"tag": meta["image_tag"], "digest": refs[0],
                                    "id": image["Id"], "platform": "linux/arm64"}, sort_keys=True), flush=True)
        inputs, modules = module_inputs(worktree, meta["commit"])
        require(all(path in entries and digest(value.encode()) == entries[path]["sha256"] for path, value in inputs.items()), "module metadata must be admitted selected-commit inputs")
        run_image, machine_id = derived_image(refs[0], script_hash, inputs, modules)
        code = script_bytes.decode().split("<<'PY'\n", 1)[1].rsplit("\nPY\n", 1)[0]
        bootstrap = "import sys\n" + code
        command = ["docker", "run", "--rm", "--pull=never", "--platform", "linux/arm64", "--read-only", "--network", "none",
                   "--tmpfs", "/tmp:rw,exec,nosuid", "--workdir", "/tmp", "-i"]
        for name, value in FIXED_ENV.items():
            command += ["--env", name + "=" + value]
        python_check = ('if ! command -v python3 >/dev/null 2>&1; then '
                        'printf "NATIVE_ERROR=missing python3\\nRC=127\\n"; exit 127; fi; '
                        'exec python3 -c "$@"')
        command += [run_image, "bash", "-c", python_check, "native-recipe",
                    bootstrap, "--inner", digest(archive.read_bytes()), machine_id, *args]
        print("LAUNCH_POLICY=" + json.dumps({"platform": "linux/arm64", "read_only": True,
              "network": command[command.index("--network") + 1], "tmpfs": "/tmp:rw,exec,nosuid", "mounts": [], "environment": FIXED_ENV,
              "control_sha256": digest(bootstrap.encode()), "image": run_image, "base_digest": refs[0]}, sort_keys=True), flush=True)
        rcs = []
        print("HOST_LOAD_BEFORE=" + subprocess.check_output(["uptime"], text=True).strip(), flush=True)
        with archive.open("rb") as input_stream:
            with subprocess.Popen(command, stdin=input_stream, stdout=subprocess.PIPE,
                                  stderr=subprocess.STDOUT, text=True) as container:
                for line in container.stdout:
                    print(line, end="", flush=True)
                    if re.fullmatch(r"RC=[0-9]+\n", line):
                        rcs.append(int(line[3:]))
                status = container.wait()
        print("CONTAINER_CLIENT_STATUS=" + str(status), flush=True)
        print("HOST_LOAD_AFTER=" + subprocess.check_output(["uptime"], text=True).strip(), flush=True)
        require(rcs == [status], "missing/duplicate/disagreeing container RC evidence")
        return status


if __name__ == "__main__":
    try:
        if sys.argv[1:2] == ["--go-gate"]:
            admission(sys.argv[2:])
            os.execv("/usr/local/go/bin/go", ["go", *sys.argv[2:]])
        elif sys.argv[1:2] == ["--inner"]:
            sys.exit(inner(sys.argv[2], sys.argv[3], sys.argv[4:]))
        else:
            sys.exit(main(sys.argv[1], sys.argv[2:]))
    except (Refused, OSError, ValueError, KeyError, tarfile.TarError, subprocess.SubprocessError) as error:
        print("RECIPE_ERROR=" + str(error), file=sys.stderr, flush=True)
        sys.exit(1)
PY
