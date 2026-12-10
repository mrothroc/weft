"""Copy current checkout sources selected by Git into an AH source snapshot."""
import os
from pathlib import Path
import shutil
import subprocess


def copy_source_snapshot(source, repo, log):
    """Copy selected files into repo, logging deliberately excluded sources."""
    paths = subprocess.check_output(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard"], cwd=source).split(b"\0")
    for raw in set(paths) - {b""}:
        rel = Path(os.fsdecode(raw))
        if rel.parts[0] == ".claude":
            continue  # Operator hook links are not build inputs.
        p = source / rel
        if p.is_symlink():
            if not p.resolve().is_relative_to(source):
                raise SystemExit("instrument failure: external source symlink " + str(p))
        if not p.exists():
            continue
        if p.is_dir() and not p.is_symlink():
            if raw.endswith(b"/"):
                repository = subprocess.run(
                    ["git", "rev-parse", "--show-toplevel"], cwd=p,
                    capture_output=True, text=True)
                if repository.returncode == 0 and Path(repository.stdout.removesuffix("\n")).resolve() == p.resolve():
                    # Embedded repositories become contentless gitlinks at commit.
                    print("AH acquisition: skipping nested repository " + os.fsdecode(raw), file=log, flush=True)
                    continue
            raise SystemExit("instrument failure: unexpected source directory " + str(p))
        dest = repo / rel
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(p, dest, follow_symlinks=False)
