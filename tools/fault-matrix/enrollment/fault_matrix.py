#!/usr/bin/env python3
"""Run one fault mutation per owned Go invocation and retain reviewer evidence."""

import argparse
import difflib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from dataclasses import asdict, dataclass


REPO = Path(__file__).resolve().parents[3]


@dataclass(frozen=True)
class Case:
    id: str
    recipe: str
    file: str
    before: str
    after: str
    test: str
    witness: str
    role: str
    realm: str
    child_panic: str = ""


CASES = {}


def add(id, recipe, file, before, after, test, witness, role, realm="local", child_panic=""):
    if id in CASES:
        raise ValueError(f"duplicate mutant {id}")
    CASES[id] = Case(id, recipe, file, before, after, test, witness, role, realm, child_panic)


def run_pattern(test):
    return "/".join("^" + re.escape(part) + "$" for part in test.split("/"))


def execute(case, directory, applied):
    phase = "mutant" if applied else "restored"
    request = directory / f"{phase}.request.json"
    request.write_text(json.dumps({
        "ID": case.id, "Recipe": case.recipe, "File": case.file,
        "Before": case.before, "After": case.after, "Apply": applied,
    }) + "\n")
    env = dict(os.environ, WEFT_TEST_ENROLLMENT_MUTATION=str(request))
    env.pop("WEFT_CLIARTIFACT_PROOF_METRICS", None)
    env.pop("WEFT_ENROLLMENT_OVERLAY_DUMP_DIR", None)
    if case.id.startswith("recorder-"):
        env["GO_WEFT_ENROLL_NATURAL_RECORDER"] = "1"
    command = ["go", "run", "./tools/cli-test-build-context", "--", "test",
               "-count=1", "-json", "-run", run_pattern(case.test), "./internal/cli/processtest"]
    raw = directory / f"{phase}.json"
    with raw.open("xb") as stream:
        rc = subprocess.run(command, cwd=REPO, env=env, stdout=stream,
                            stderr=subprocess.STDOUT, check=False).returncode
    events = []
    for line in raw.read_text(errors="replace").splitlines():
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            continue
    receipts = []
    for event in events:
        marker = "ENROLLMENT_MUTATION "
        output = event.get("Output", "")
        if marker in output:
            receipts.append(json.loads(output.split(marker, 1)[1]))
    selected = [event for event in events if event.get("Test") == case.test]
    verdict = [event["Action"] for event in selected if event["Action"] in ("pass", "fail", "skip")]
    output = "".join(event.get("Output", "") for event in events
                     if event.get("Test") == case.test or
                     event.get("Test", "").startswith(case.test + "/"))
    known_infrastructure = ("PROCESS_DRAIN_UNCONFIRMED", "PROCESS_CENSUS", "panic: test timed out")
    receipt = receipts[0] if len(receipts) == 1 else None
    proof_ok = receipt and receipt["ID"] == case.id and receipt["Recipe"] == case.recipe and (
        receipt["Applied"] == applied) and bool(receipt["RecipeSHA"]) and (
        (receipt["Original"] != receipt["Effective"]) == applied)
    observed = "unproven"
    if proof_ok and verdict == ["pass"] and rc == 0:
        observed = "green"
    if proof_ok and verdict == ["fail"] and rc != 0:
        if any(word in output for word in known_infrastructure):
            observed = "infrastructure"
        else:
            # A diagnostic such as "did not panic:" is not a panic. Child
            # panics appear quoted in the assertion; permit only a declared
            # protocol panic, and never an outer test panic.
            outer_panic = re.search(r"(?m)^panic:", output)
            child_panics = re.findall(r'(?:stderr="|\\n|^\s+)panic: ([^\n"\\]+)', output, re.M)
            expected_panic = (all(p == case.child_panic or p.startswith(case.child_panic+" [")
                                  for p in child_panics) and bool(child_panics)
                              if case.child_panic else not child_panics)
            if case.witness in output and not outer_panic and expected_panic:
                observed = "red"
    return {"argv": command, "exit": rc, "observed": observed, "receipt": receipt}


def main():
    read_cases()
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--list", action="store_true", help="print the full matrix as JSON")
    mode.add_argument("--all", action="store_true", help="run every entry, including entries that need an unsandboxed host")
    parser.add_argument("--output", type=Path, help="new private evidence directory outside the checkout")
    parser.add_argument("ids", nargs="*", choices=None, metavar="ID")
    args = parser.parse_args()
    if (args.all or args.list) and args.ids:
        parser.error("explicit IDs cannot be combined with --all or --list")
    if args.list:
        print(json.dumps([asdict(case) for case in CASES.values()], indent=2))
        return 0
    selected = list(CASES) if args.all else args.ids
    if not args.output or not selected or any(id not in CASES for id in selected):
        parser.error("supply --output and either --all or one or more known IDs (see --list)")
    if len(set(selected)) != len(selected):
        parser.error("duplicate mutant IDs")
    output = args.output.resolve()
    if output.is_relative_to(REPO) or ".weft" in output.parts:
        parser.error("evidence must be outside the checkout and .weft")
    output.mkdir(mode=0o700)
    proved_count = 0
    for id in selected:
        case = CASES[id]
        directory = output / id
        directory.mkdir(mode=0o700)
        (directory / "one-edit.diff").write_text("".join(difflib.unified_diff(
            (case.before + "\n").splitlines(keepends=True),
            (case.after + "\n").splitlines(keepends=True), case.file, case.file)))
        mutant = execute(case, directory, True)
        restored = execute(case, directory, False)
        one_edit = bool(mutant["receipt"] and restored["receipt"] and
                        mutant["receipt"]["Original"] == restored["receipt"]["Original"])
        proved = one_edit and mutant["observed"] == "red" and restored["observed"] == "green"
        result = {"case": asdict(case), "mutant": mutant, "restored": restored,
                  "same_original_digest": one_edit, "proved": proved}
        (directory / "result.json").write_text(json.dumps(result, indent=2) + "\n")
        print(f"{id}: mutant={mutant['observed']} restored={restored['observed']} (proved={proved})", flush=True)
        proved_count += proved
    print(f"{proved_count}/{len(selected)} proved (requires attested mutant red and restored green)", flush=True)
    return 0 if proved_count == len(selected) else 1


def read_cases():
    # Keep the executable table adjacent to this driver. Each row is one
    # generated-source edit, including cases for the same hook in two roles.
    sys.dont_write_bytecode = True
    from fault_matrix_cases import register
    register(add)


if __name__ == "__main__":
    sys.exit(main())
