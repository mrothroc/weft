#!/usr/bin/env python3
"""Wrap-tolerant inventory of both invocation forms in every served doc source."""
import argparse
import pathlib
import re
import subprocess

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--ref", help="read source bodies at a Git revision")
args = parser.parse_args()
patterns = {
    "MCP": r"\b(?:weft\s+)?[a-z][a-z0-9_-]*\s+action\s*=\s*[a-z][a-z0-9_-]*",
    "CLI": r"\bweft\s+[a-z][a-z0-9_-]*\s+[a-z][a-z0-9_-]*(?:\s+\\)?\s+--[a-z][a-z0-9-]*",
    "markup": r"\{\{invoke\s",
}
for kind, example in {"MCP": "tasks\n action=create project_id=X", "CLI": "weft docs get\n --topic X"}.items():
    assert re.search(patterns[kind], example), f"dead {kind} pattern"
    print(f"positive control {kind}: {example!r}: MATCH")
print("path | MCP | CLI | markup")
totals = [0, 0, 0]
for root in ("sdlc-contract/docs", "plugins/weft-local/docs", "internal/mcp/docs"):
    for path in sorted(pathlib.Path(root).glob("*.md")):
        body = subprocess.check_output(["git", "show", f"{args.ref}:{path}"], text=True) if args.ref else path.read_text()
        counts = [len(re.findall(pattern, body)) for pattern in patterns.values()]
        totals = [a + b for a, b in zip(totals, counts)]
        print(f"{path} | " + " | ".join(map(str, counts)))
print("TOTAL | " + " | ".join(map(str, totals)))
