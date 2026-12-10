"""Print optional suites the default Make gate can omit."""
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys


ROOT = Path(__file__).resolve().parents[2]
REGISTRY = "tools/check-selection/suites.json"
SELECTOR = "tools/check-selection/select_suites.py"


def read_suites(root):
    entries = json.loads((root / REGISTRY).read_text(encoding="utf-8"))
    if not isinstance(entries, list) or not entries:
        raise ValueError(f"{REGISTRY}: expected a nonempty array")
    names = set()
    for index, entry in enumerate(entries):
        if not isinstance(entry, dict):
            raise ValueError(f"{REGISTRY}: entry {index} must be an object")
        name = entry.get("name")
        kind = entry.get("kind")
        paths = entry.get("paths")
        context = f"{REGISTRY}: entry {index}"
        # Make splits words on whitespace and $(call ...) arguments on commas.
        if not isinstance(name, str) or not name or any(c.isspace() or c == "," for c in name):
            raise ValueError(f"{context} key 'name': expected a nonempty name without whitespace or commas")
        if name in names:
            raise ValueError(f"{context} key 'name': duplicate {name!r}")
        if kind not in ("gate", "package", "test"):
            raise ValueError(f"{context} key 'kind': unknown kind {kind!r}")
        if kind == "gate" and not re.fullmatch(r"[a-zA-Z0-9_.-]+", name):
            raise ValueError(f"{context} key 'name': expected a literal Make target")
        if kind == "package" and not re.fullmatch(r"[a-zA-Z0-9_.~/-]+", name):
            raise ValueError(f"{context} key 'name': expected an exact import path")
        if not relative_paths(paths):
            raise ValueError(f"{context} key 'paths': expected repository-relative paths")
        if "package_dirs" in entry and not relative_paths(entry["package_dirs"]):
            raise ValueError(f"{context} key 'package_dirs': expected repository-relative directories")
        names.add(name)
    return entries


def relative_paths(paths):
    return isinstance(paths, list) and not any(
        not isinstance(path, str) or not PurePosixPath(path).parts
        or PurePosixPath(path).is_absolute() or ".." in PurePosixPath(path).parts
        or "\0" in path
        for path in paths
    )


def git(root, *args):
    result = subprocess.run(["git", "-C", str(root), *args], capture_output=True)
    if result.returncode:
        raise ValueError(f"git {' '.join(args)}: {os.fsdecode(result.stderr).strip()}")
    return result.stdout


def changed_paths(root, base_ref):
    head = git(root, "rev-parse", "--verify", "HEAD^{commit}").decode().strip()
    base = git(root, "rev-parse", "--verify", "--end-of-options", base_ref + "^{commit}").decode().strip()
    merge_base = git(root, "merge-base", head, base).decode().strip()
    diff_args = ("--name-only", "-z", "--no-renames")
    paths = set()
    for output in (
        git(root, "diff", *diff_args, merge_base, head, "--"),
        git(root, "diff", *diff_args, "--cached", head, "--"),
        git(root, "diff", *diff_args, "--"),
        git(root, "ls-files", "--others", "--exclude-standard", "-z"),
    ):
        paths.update(os.fsdecode(path) for path in output.split(b"\0") if path)
    return merge_base, paths


def matches(changed, prefix):
    prefix = PurePosixPath(prefix).as_posix()
    return changed == prefix or changed.startswith(prefix + "/")


# A Go package is its directory's own files plus its testdata, not the
# packages nested below it.
def in_package(changed, directory):
    directory = PurePosixPath(directory).as_posix()
    return PurePosixPath(changed).parent.as_posix() == directory or matches(changed, directory + "/testdata")


def triggered(entry, changes):
    return any(
        any(matches(path, prefix) for prefix in entry["paths"])
        or any(in_package(path, directory) for directory in entry.get("package_dirs", []))
        for path in changes
    )


def main(explain):
    base_ref = os.environ.get("WEFT_CHECK_BASE_REF", "origin/main")
    try:
        entries = read_suites(ROOT)
        merge_base, changes = changed_paths(ROOT, base_ref)
    except (OSError, ValueError) as error:
        print(f"check selection: {error}; running all suites", file=sys.stderr)
        return
    selection_inputs = sorted(changes.intersection(("Makefile", REGISTRY, SELECTOR)))
    if selection_inputs:
        print(f"check selection: changed {', '.join(selection_inputs)}; running all suites", file=sys.stderr)
        return

    omitted = {"gate": [], "package": [], "test": []}
    for entry in entries:
        if not triggered(entry, changes):
            omitted[entry["kind"]].append(entry["name"])
    if explain:
        print(f"check selection: merge-base {merge_base} ({base_ref})", file=sys.stderr)
    # Packages are exact import paths; Make splits them between the two root legs.
    print(f"gates={','.join(omitted['gate'])} packages={','.join(omitted['package'])} "
          f"skip={'|'.join(omitted['test'])}")


if __name__ == "__main__":
    main("--explain" in sys.argv[1:])
