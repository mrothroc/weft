"""File and collect project decisions for the current Claude Code session."""

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


def encode(value):
    return json.dumps(value, ensure_ascii=False)


def invoke(*args, entry=None):
    env = os.environ.copy()
    cwd = None
    if entry is not None:
        cwd = entry["cwd"]
        if entry["db"] is None:
            env.pop("WEFT_DB", None)
        else:
            env["WEFT_DB"] = entry["db"]
    result = subprocess.run(["weft", *args], cwd=cwd, env=env, stdout=subprocess.PIPE,
                            timeout=9, check=True)
    return json.loads(result.stdout)


def decision(action, project, *, entry=None, **fields):
    args = ["decisions", action, "--contract-version=1"]
    args.extend("--" + k.replace("_", "-") + "=" + v for k, v in fields.items())
    data = invoke(*args, entry=entry)
    plugin = data["_meta"]["serving_plugin"]
    identity = [plugin["id"], plugin["origin"]]
    row = data["request"] if action == "await" else data
    if (data["contract_version"] != 1 or row["contract_version"] != 1
            or row["subject_kind"] != "project" or row["project_id"] != project
            or not row["request_id"] or not all(identity)
            or (entry is not None and identity != entry["owner"])
            or row["request_id"] != fields.get("request_id", row["request_id"])):
        raise ValueError("Unexpected decision provider or request")
    return row, identity


def save(path, entries):
    with tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False) as tmp:
        json.dump(entries, tmp)
        tmp.flush()
        os.fsync(tmp.fileno())
    os.replace(tmp.name, path)


def ask(args, path, entries):
    choices = [{"key": f"choice_{i}", "label": label}
               for i, label in enumerate(args.labels, 1)]
    choices.append({"key": "record", "label": "Other — supply a note"})
    try:
        row, owner = decision("request", args.project, project_id=args.project,
                              question=args.question, options=encode(choices))
        rid = row["request_id"]
        if row["state"] != "pending" or rid in entries:
            raise ValueError("Expected a fresh pending request")
        entries[rid] = {"owner": owner, "cwd": os.getcwd(), "db": os.getenv("WEFT_DB")}
        save(path, entries)
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
        print("Inspect the request list before retry. Do not refile blindly.", file=sys.stderr)
        raise
    print(f"Filed {rid} — Continue independent work. Run check {args.project} on return or fall back to chat.")


def deliver(row, path, entries):
    rid = row["request_id"]
    if row["state"] == "cancelled":
        detail = "cancelled — no approval. " + encode(row["cancellation"]["note"])
    elif row["state"] == "answered":
        answer = row["answer"]
        labels = {o["key"]: o["label"] for o in row["options"]}
        if (answer["request_id"] != rid or answer["decided_by"] != "human"
                or not answer["knowledge_decision_id"]):
            raise ValueError("Invalid human receipt")
        detail = "answered " + encode(dict(answer, label=labels[answer["option"]]))
    else:
        raise ValueError("Unexpected request state")
    message = f'{rid} {encode(row["question"])} {detail}'
    del entries[rid]
    save(path, entries)
    print(message, flush=True)


def collect(project, path, entries):
    pending = {}
    for rid, entry in list(entries.items()):
        try:
            row, _ = decision("await", project, entry=entry, request_id=rid, timeout_seconds="0")
        except (FileNotFoundError, NotADirectoryError) as error:
            # A missing executable is a lookup failure, not a removed worktree.
            if error.filename != entry["cwd"]:
                raise
            pending[rid] = None
            continue
        if row["state"] == "pending":
            pending[rid] = row
        else:
            deliver(row, path, entries)
    print(f"{len(pending)} pending decisions, 0 blocking")
    for rid, row in pending.items():
        if row is None:
            print(f"{rid} cannot be read from its filing directory {encode(entries[rid]['cwd'])}. "
                  "It is still pending as far as this session knows. "
                  "The operator can still answer it. Use --keep for this ID.")
        else:
            print(rid, encode(row["question"]), encode(row["options"]))
    return pending


def record(args, pending, path, entries):
    ids = args.keep + [rid for rid, _ in args.settle]
    if len(ids) != len(pending) or set(ids) != pending.keys():
        raise ValueError("Specify --keep ID or --settle ID REPLY once for each pending request")
    if args.title is not None or args.rationale is not None:
        if args.settle or not args.title or not args.rationale:
            raise ValueError("Standalone decisions need --title and --rationale and no settlements")
        print(encode(invoke("knowledge", "decide", "--project-id=" + args.project,
                            "--title=" + args.title, "--rationale=" + args.rationale,
                            "--decided-by=human")))
        return

    # Validate every disposition before the first provider write.
    answers = {}
    for rid, reply in args.settle:
        if pending[rid] is None:
            raise ValueError(f"Cannot verify {rid}. Use --keep {rid} until its directory is restored.")
        keys = {o["key"] for o in pending[rid]["options"]}
        option = reply if reply in keys else "record"
        if not reply.strip() or reply == "record" or option not in keys:
            raise ValueError("Supply the operator's exact reply or keep the request")
        answers[rid] = option, reply
    for rid, (option, reply) in answers.items():
        entry = entries[rid]
        try:
            row, _ = decision("answer", args.project, entry=entry, request_id=rid,
                              option=option, note=reply, decided_by="human")
        except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
            # A racing operator or an ambiguous response requires a fresh read.
            winner, _ = decision("await", args.project, entry=entry,
                                 request_id=rid, timeout_seconds="0")
            if winner["state"] != "pending":
                deliver(winner, path, entries)
            raise ValueError(f"Answer unconfirmed for {rid}. Review the receipt before retry.")
        if (row["state"] != "answered" or row["answer"]["option"] != option
                or row["answer"]["note"] != reply):
            raise ValueError(f"Unexpected receipt for {rid}. Run check before retry.")
        deliver(row, path, entries)


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="action", required=True)
    ask_parser = sub.add_parser("ask")
    record_parser = sub.add_parser("record")
    for command in (ask_parser, record_parser, sub.add_parser("check")):
        command.add_argument("project")
    ask_parser.add_argument("question")
    ask_parser.add_argument("labels", nargs="+")
    record_parser.add_argument("--keep", action="append", default=[])
    record_parser.add_argument("--settle", nargs=2, action="append", default=[])
    record_parser.add_argument("--title")
    record_parser.add_argument("--rationale")
    args = parser.parse_args()
    session = os.environ.get("CLAUDE_CODE_SESSION_ID", "").strip()
    if not session:
        parser.error("CLAUDE_CODE_SESSION_ID required")
    os.umask(0o077)
    root = Path.home() / ".weft" / "ask"
    root.mkdir(mode=0o700, parents=True, exist_ok=True)
    scope = [session, args.project]
    path = root / hashlib.sha256(encode(scope).encode()).hexdigest()
    with path.with_suffix(".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        entries = json.loads(path.read_bytes()) if path.exists() else {}
        if args.action == "ask":
            ask(args, path, entries)
        else:
            pending = collect(args.project, path, entries)
            if args.action == "record":
                record(args, pending, path, entries)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        sys.exit(str(error))
