"""Derive the split workload from the repository's full deploy gate."""
from collections import Counter
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import subprocess


EXACT = "check-build-toolchain"
CACHE_TRIM = "go-cache-trim-preflight"
SETUP = {EXACT, CACHE_TRIM, "check-supported-build-toolchain", "stage-bundled-binary"}
SUITES = ("test", "test-integration", "check-modules")
ROOT_TEST = "check-shard-root-test"
STAGED_BINARY = "internal/plugin/bundled/staged/weft-local/bin/weft-local"
TARGET = re.compile(r"[a-z][a-z0-9-]*")
PACKAGE = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_.~/-]*")
PROBE = ".PHONY: __weft_shard_query\n__weft_shard_query:\n"
FIELDS = {
    "gates", "root", "serial", "filter", "integration_tag", "integration",
    "nested", "timeout", "serial_timeout", "parallel_dispatch",
    "parallel_template", "bounded_template", "serial_template", "root_test_flags", "test_legs",
}

# The tool projects these recipes rather than running their public targets in
# the split. Fingerprint GNU Make's unexpanded bodies to refuse unsupported
# changes and keep the read-only query independent of those recipe bodies.
SUPPORTED_RECIPES = {
    "check-full": "6d67c553b77faee52564facbb814b54bd9c24a2d97de23378c108d0bf47e1622",
    "test": "8bf1d4cfb87ac5ce2361d22911ca852b1403c99da35dc4ca090e1e0090e54e77",
    "test-integration": "828a25314a8028de2f7a0c64a00f0cf1b8fb55002bcbbb579180bf1cdb2b0558",
    "check-modules": "e3d242a190fc308d28cf8d669a96a0639a2d3210eaa7ccfd823ac04bba87801a",
    ROOT_TEST: "e52dcfc74230659424df9458633233bd081a1ec8e4372b4ec843b3c582781234",
}


class Refusal(Exception):
    def __init__(self, message, status=2):
        super().__init__(message)
        self.status = status


def canonical_path(path):
    # Match canonicalPlacementPath in internal/daemon/adhoclease/issuer.go:
    # resolve the nearest existing ancestor and re-append only a missing tail.
    ancestor = Path(os.path.normpath(path))
    if not ancestor.is_absolute():
        raise Refusal(f"path must be absolute: {path}")
    missing = []
    while True:
        try:
            # Path.resolve(strict=True) raises FileNotFoundError for a missing path like
            # os.path.realpath(strict=True), which needs Python 3.10; gate hosts may run 3.9.
            resolved = ancestor.resolve(strict=True)
            return resolved.joinpath(*reversed(missing))
        except FileNotFoundError as error:
            if ancestor.parent == ancestor:
                raise Refusal(f"cannot resolve {path}: {error}") from error
            missing.append(ancestor.name)
            ancestor = ancestor.parent
        except (OSError, RuntimeError) as error:
            # Before Python 3.13 a symlink loop raises RuntimeError rather than OSError.
            raise Refusal(f"cannot resolve {path}: {error}") from error


def verify_assignments(expected, shards):
    if len(shards) != 2:
        raise Refusal("expected exactly two shard assignments", 1)
    counts = Counter(work for shard in shards for work in shard)
    for description, invalid in (
        ("unexpected", counts.keys() - expected),
        ("duplicate", {work for work, count in counts.items() if count != 1}),
        ("missing", expected - counts.keys()),
    ):
        if invalid:
            raise Refusal(f"{description} work: {', '.join(sorted(invalid))}", 1)


def canonical(document):
    return (json.dumps(document, sort_keys=True, separators=(",", ":"), allow_nan=False) + "\n").encode()


def digest(data):
    return hashlib.sha256(data).hexdigest()


def file_digest(path):
    sha = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1024 * 1024), b""):
            sha.update(block)
    return sha.hexdigest()


def decode(data, source):
    def object_from(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError(f"duplicate key {key}")
            result[key] = value
        return result

    def reject_constant(value):
        raise ValueError(f"invalid JSON number {value}")

    try:
        return json.loads(data, object_pairs_hook=object_from, parse_constant=reject_constant)
    except (ValueError, UnicodeError) as error:
        raise Refusal(f"cannot read {source}: {error}") from error


def query(argv, root, env, stdin=None):
    result = subprocess.run(argv, cwd=root, env=env, input=stdin,
                            capture_output=True, text=True)
    if result.returncode:
        raise Refusal(f"{shlex.join(argv)} rc={result.returncode}: {result.stderr.strip()}")
    return result.stdout


@dataclass(frozen=True)
class Rule:
    normal: tuple
    order: tuple
    phony: bool
    recipe: tuple

    def edges(self):
        return self.normal + self.order


def database(root, env, goal, overrides=()):
    # Command goal has no recipes. Override MAKECMDGOALS only in this probe, so
    # Make expands the same goal-scoped rules as in the execution environment.
    text = query(["make", "-s", "--no-print-directory", "-p", "-f", "Makefile",
                  "-f", "-", "__weft_shard_query", "MAKECMDGOALS=" + goal, *overrides],
                 root, env, PROBE)
    _, found, files = text.partition("\n# Files\n")
    files, end, _ = files.partition("\n# files hash-table stats:")
    if not found or not end:
        raise Refusal("unsupported GNU Make database format")
    rules = {}
    for entry in files.strip().split("\n\n"):
        lines = entry.splitlines()
        headers = [line for line in lines if line and not line.startswith(("#", "\t"))]
        if len(headers) != 1:
            continue
        name, colon, edges = headers[0].partition(":")
        if not colon or not TARGET.fullmatch(name):
            continue
        if name in rules or edges.startswith(":") or edges.count("|") > 1:
            raise Refusal(f"unsupported Make rule for {name}")
        normal, _, order = edges.partition("|")
        recipes = tuple(line.strip() for line in lines if line.startswith("\t") and line.strip())
        rules[name] = Rule(tuple(normal.split()), tuple(dict.fromkeys(order.split())),
                           "#  Phony target (prerequisite of .PHONY)." in lines, recipes)
    return rules


def rule_for(rules, name):
    rule = rules.get(name)
    if rule is None or not rule.phony:
        raise Refusal(f"cannot evaluate non-phony or missing Make rule {name}")
    return rule


def verify_recipe(rules, name):
    recipe = rule_for(rules, name).recipe
    if digest(canonical(recipe)) != SUPPORTED_RECIPES[name]:
        raise Refusal(f"unsupported Make recipe for {name}")


def build_graph(rules, name):
    found = {}
    visiting = set()

    def visit(target):
        if target in visiting:
            raise Refusal(f"cyclic Make prerequisite at {target}")
        if target in found:
            return
        visiting.add(target)
        rule = rule_for(rules, target)
        if not rule.recipe and not rule.edges():
            raise Refusal(f"empty Make rule {target}")
        for dependency in rule.edges():
            visit(dependency)
        visiting.remove(target)
        found[target] = rule

    visit(name)
    return found


def read_selectors(root, env, goal, overrides=()):
    text = query(["make", "-s", "--no-print-directory", "check-shard-inventory",
                  "MAKECMDGOALS=" + goal, *overrides], root, env)
    fields = {}
    for line in text.splitlines():
        key, sep, value = line.partition("=")
        if not sep or key not in FIELDS or key in fields or not value.strip():
            raise Refusal(f"unexpected Make inventory entry: {line}")
        fields[key] = value.strip()
    if fields.keys() != FIELDS:
        raise Refusal(f"incomplete Make inventory: {sorted(FIELDS - fields.keys())}")
    dispatch = (
        'all_pkgs="$$(go list $(ROOT_TEST_PATTERN))" || exit $$?; '
        r'''parallel_pkgs="$$(printf '%s\n' "$$all_pkgs" | grep -vE '$(TIMING_SENSITIVE_PKG_RE)')" || exit $$?; '''
        r'''$(if $(2),parallel_pkgs="$$(printf '%s\n' "$$parallel_pkgs" | grep -vxF$(foreach p,$(2), -e $(p)))" '''
        '|| [ $$? -eq 1 ] || exit 2; [ -n "$$parallel_pkgs" ] || exit 0; )'
        '$(call test_parallel_command,$(1),$$parallel_pkgs,$(3))'
    )
    if fields["parallel_dispatch"] != dispatch:
        raise Refusal("unsupported root test package dispatcher")
    if fields["test_legs"] != (
        '( test_status=0; ( PARALLEL ) || test_status=$?; '
        '( SERIAL ) || test_status=$?; exit "$test_status" )'
    ):
        raise Refusal("unsupported root test leg runner")
    if shlex.split(fields["root_test_flags"]) != ["-count=1"]:
        raise Refusal("unsupported root test flags: require -count=1")
    timeout = "-timeout=" + fields["timeout"]
    if shlex.split(fields["parallel_template"]) != [
        "go", "run", "./tools/cli-test-build-context", "--", "test", timeout, "FLAGS", "PACKAGES",
    ]:
        raise Refusal("unsupported parallel test command template")
    if shlex.split(fields["bounded_template"]) != [
        "sh", "tools/check-cpu-budget/run", *shlex.split(fields["parallel_template"]),
    ]:
        raise Refusal("unsupported CPU-bounded test command template")
    if shlex.split(fields["serial_template"]) != [
        "go", "run", "./tools/e2e-test", "run", "-timeout=" + fields["serial_timeout"],
        "-count=1", "-p=1", "-parallel=1", "FLAGS", "PACKAGES",
    ]:
        raise Refusal("unsupported serialized test command template")
    if not re.fullmatch(r"[A-Za-z0-9_]+", fields["integration_tag"]):
        raise Refusal("unsupported integration build tag")
    return fields


def supported_full_graph(root, env, gates):
    outer = database(root, env, "check-full")
    entry = rule_for(outer, "check-full")
    if entry.edges():
        raise Refusal(f"unsupported check-full prerequisites: {entry.edges()}")
    verify_recipe(outer, "check-full")
    rules = database(root, env, "check-full-impl")
    full = rule_for(rules, "check-full-impl")
    if full.normal != (EXACT, *gates) or full.order or full.recipe:
        raise Refusal(f"unsupported check-full-impl wiring: {full.edges()}")
    for name in SUPPORTED_RECIPES:
        if name != "check-full":
            verify_recipe(rules, name)
    graph = build_graph(rules, "check-full-impl")
    graph.pop("check-full-impl")
    for name in gates:
        if EXACT not in graph[name].order:
            raise Refusal(f"missing exact-toolchain preflight for {name}")
    return graph


def pattern_args(value):
    patterns = value.split()
    if not patterns or any(not re.fullmatch(r"\.?\.?/?[A-Za-z0-9_./~-]+", p) or
                           any(part == ".." for part in p.split("/")) for p in patterns):
        raise Refusal(f"unsupported Go package patterns: {value}")
    return patterns


def go_packages(root, env, module, patterns, flags=()):
    output = query(["go", "list", "-json", *flags, *patterns], root / module, env)
    module_root = canonical_path(root / module)
    decoder = json.JSONDecoder()
    packages = {}
    while output.strip():
        output = output.lstrip()
        record, used = decoder.raw_decode(output)
        output = output[used:]
        name = record["ImportPath"]
        package_root = canonical_path(record["Dir"])
        if (not PACKAGE.fullmatch(name) or name in packages or
                not package_root.is_relative_to(root) or not package_root.is_relative_to(module_root)):
            raise Refusal(f"unexpected or duplicate Go package {name} in {module}")
        directory = package_root.relative_to(root)
        files = {k: record[k] for k in ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles",
                                       "EmbedFiles", "TestEmbedFiles", "XTestEmbedFiles",
                                       "CFiles", "HFiles", "SFiles", "CXXFiles", "MFiles",
                                       "FFiles", "SwigFiles", "SwigCXXFiles", "SysoFiles")
                 if record.get(k)}
        # This one embed is generated by the required setup. Its filename and
        # digest are checked as local build evidence, including across finish.
        # All checked-in embed inputs remain part of the portable inventory.
        if "EmbedFiles" in files:
            embeds = [f for f in files["EmbedFiles"] if (directory / f).as_posix() != STAGED_BINARY]
            if embeds:
                files["EmbedFiles"] = embeds
            else:
                del files["EmbedFiles"]
        packages[name] = {"directory": directory.as_posix(), "files": files}
    if not packages:
        raise Refusal(f"empty Go inventory in {module}: {patterns}")
    return packages


def split_root(root, env, fields):
    whole = go_packages(root, env, Path("."), pattern_args(fields["root"]))
    serial = go_packages(root, env, Path("."), pattern_args(fields["serial"]))
    names = subprocess.run(["grep", "-vE", "--", fields["filter"]], cwd=root, env=env,
                           input="\n".join(whole) + "\n", text=True, capture_output=True)
    if names.returncode != 0:
        raise Refusal(f"cannot evaluate Make's parallel package filter: {names.stderr.strip()}")
    parallel = {name: whole[name] for name in names.stdout.splitlines()}
    overlap = parallel.keys() & serial.keys()
    gap = whole.keys() - (parallel.keys() | serial.keys())
    extra = serial.keys() - whole.keys()
    if overlap or gap or extra:
        raise Refusal(f"root selection overlap={sorted(overlap)} missing={sorted(gap)} "
                      f"unexpected={sorted(extra)}", 1)
    if any(whole[name] != package for name, package in serial.items()):
        raise Refusal("serialized Go inputs differ from root Go inputs")
    return parallel, serial


def build_workload(root, env):
    root = canonical_path(root)
    workspace = env.get("GOWORK")
    if workspace:
        expected_workspace = root / "go.work"
        if canonical_path(workspace) != canonical_path(expected_workspace):
            raise Refusal("split gate refuses alternate GOWORK")
        # Go matches the workspace's module paths against its physical cwd.
        env = dict(env, GOWORK=str(expected_workspace))
    fields = read_selectors(root, env, "check-full-impl")
    gates = fields["gates"].split()
    if (len(gates) != len(set(gates)) or not set(SUITES).issubset(gates) or
            any(not TARGET.fullmatch(gate) or gate in SETUP for gate in gates)):
        raise Refusal("invalid full-check target inventory")
    graph = supported_full_graph(root, env, gates)
    parallel, serial = split_root(root, env, fields)
    integration = go_packages(root, env, Path("."), pattern_args(fields["integration"]),
                              ["-tags", fields["integration_tag"]])
    mods = query(["internal/scripts/go-work-modules", "--skip-root"], root, env).splitlines()
    nested = {}
    for mod in mods:
        module = Path(mod)
        if (module.is_absolute() or module == Path(".") or ".." in module.parts or
                module in nested):
            raise Refusal(f"unsupported nested workspace module {mod}")
        physical_module = canonical_path(root / module)
        if physical_module == root or not physical_module.is_relative_to(root):
            raise Refusal(f"unsupported nested workspace module {mod}")
        nested[module] = go_packages(root, env, module, pattern_args(fields["nested"]))
    if not nested:
        raise Refusal("empty nested workspace inventory")

    # A gate that consumes the test run (its Make prerequisites include `test`)
    # cannot be projected onto the split: the timing it reads is produced by a
    # whole-tree test leg, and the split replaces that leg with the per-shard
    # root test. The split therefore omits such a gate; the plain and full
    # checks still run it. This is the same reason the `test` work itself is
    # projected through ROOT_TEST rather than assigned as an ordinary target.
    test_consumers = {name for name, rule in graph.items() if "test" in rule.normal}
    work = {"target " + name: {"target": name} for name in graph
            if name not in SETUP and name not in test_consumers}

    def record_packages(target, context, module, packages):
        ids = []
        for name, package in packages.items():
            identity = f"test {context} {module} {name}"
            files = package["files"]
            count = int(bool(files.get("TestGoFiles") or files.get("XTestGoFiles")))
            if identity in work:
                raise Refusal(f"duplicate package invocation {identity}", 1)
            work[identity] = {"target": target, "context": context, "module": str(module),
                              "package": name, "test_package_count": count, **package}
            ids.append(identity)
        return ids

    groups = {}
    for context, packages in (("parallel", parallel), ("serial", serial)):
        for identity in record_packages("test", context, Path("."), packages):
            groups[identity] = [identity]
    groups["target test-integration"] = [
        "target test-integration", *record_packages("test-integration", "integration", Path("."), integration),
    ]
    groups["target check-modules"] = ["target check-modules"]
    for module, packages in nested.items():
        groups["target check-modules"].extend(record_packages("check-modules", "nested", module, packages))
    grouped_work = {identity for ids in groups.values() for identity in ids}
    fixed = [identity for identity in work if identity not in grouped_work]
    shards = assign(gates, work, groups, fixed)
    verify_assignments(work.keys(), [s["work"] for s in shards])
    for shard in shards:
        verify_execution_graph(root, env, shard, graph, fields)
    return {
        "gates": gates,
        "graph": {name: {"normal": list(rule.normal), "order": sorted(rule.order)}
                  for name, rule in graph.items()},
        "setup": sorted(SETUP & graph.keys()),
        "work": work, "shards": shards, "timeout": fields["timeout"],
        "serial_timeout": fields["serial_timeout"],
    }


def assign(gates, work, groups, fixed):
    owners = [set(fixed), set()]
    totals = [0, 0]
    costs = {key: sum(work[i].get("test_package_count", 0) for i in group) for key, group in groups.items()}
    for key in sorted(groups, key=lambda key: (-costs[key], key)):
        index = 0 if totals[0] < totals[1] else 1
        owners[index].update(groups[key])
        totals[index] += costs[key]
    shards = []
    for index, owned in enumerate(owners):
        selections = {leg: [data["package"] for key, data in work.items()
                            if key in owned and data.get("context") == leg]
                      for leg in ("parallel", "serial")}
        goals = []
        for gate in gates:
            if gate == "test":
                if any(selections.values()):
                    goals.append(ROOT_TEST)
            elif "target " + gate in owned:
                goals.append(gate)
        if not goals:
            raise Refusal(f"empty execution plan for shard {index}")
        shards.append({"id": index, "work": sorted(owned), "goals": goals,
                       "test_package_count": totals[index], **selections})
    return shards


def make_overrides(shard):
    if (any(not TARGET.fullmatch(goal) for goal in shard["goals"]) or
            any(not PACKAGE.fullmatch(pkg) or ".." in pkg.split("/")
                for leg in ("parallel", "serial") for pkg in shard[leg])):
        raise Refusal("invalid target or package in shard's Make arguments")
    return ["CHECK_SHARD_GOALS=" + " ".join(shard["goals"]),
            "CHECK_SHARD_PARALLEL=" + " ".join(shard["parallel"]),
            "CHECK_SHARD_SERIAL=" + " ".join(shard["serial"])]


def verify_execution_graph(root, env, shard, full, selectors):
    overrides = make_overrides(shard)
    if read_selectors(root, env, "check-shard-impl", overrides) != selectors:
        raise Refusal("private Make selectors differ from the full check")
    rules = database(root, env, "check-shard-impl", overrides)
    entry = rule_for(rules, "check-shard-impl")
    if entry.normal != (EXACT, *shard["goals"]) or entry.order or entry.recipe:
        raise Refusal("private Make goal does not select its entitled target list")
    closure = build_graph(rules, "check-shard-impl")
    closure.pop("check-shard-impl")
    wants = {work.removeprefix("target ") for work in shard["work"] if work.startswith("target ")}
    actual = closure.keys() - SETUP - {ROOT_TEST}
    wants -= {"test"}
    if actual != wants:
        raise Refusal(f"private Make closure does not match shard {shard['id']}: "
                      f"unexpected={sorted(actual - wants)} missing={sorted(wants - actual)}")
    for name, rule in closure.items():
        original = full["test" if name == ROOT_TEST else name]
        if (rule.normal != original.normal or set(rule.order) != set(original.order) or
                (name != ROOT_TEST and rule.recipe != original.recipe)):
            raise Refusal(f"unsupported private prerequisites or recipe for {name}")
    if ROOT_TEST in closure:
        verify_recipe(rules, ROOT_TEST)
