#!/usr/bin/env -S python3 -I
"""File and collect project decisions for the current Claude Code session."""

import argparse
from contextlib import contextmanager
import fcntl
import hashlib
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time


INTERVAL = 300
TIMEOUT_MARGIN = 300
RUN_LIMIT = 43200 - TIMEOUT_MARGIN
WINDOW = 24 * 60 * 60
LOCK_WAIT = 5.0
LOCK_RETRY = 0.05
STOP = sys.argv[1:] == ["check", "--stop"]


class LockTimeout(TimeoutError):
    pass


def encode(value):
    return json.dumps(value, ensure_ascii=False)


def invoke(*args, entry=None, timeout=9):
    env = os.environ.copy()
    cwd = None
    if entry is not None:
        cwd = entry["cwd"]
        if entry["db"] is None:
            env.pop("WEFT_DB", None)
        else:
            env["WEFT_DB"] = entry["db"]
    result = subprocess.run(["weft", *args], cwd=cwd, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL if STOP else None, timeout=timeout, check=True)
    return json.loads(result.stdout)


def decision(action, project, *, entry=None, timeout=9, **fields):
    args = ["decisions", action, "--contract-version=1"]
    args.extend("--" + k.replace("_", "-") + "=" + v for k, v in fields.items())
    data = invoke(*args, entry=entry, timeout=timeout)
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


def ask(args, commit, entries):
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
        commit()
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError):
        print("Inspect the request list before retry. Do not refile blindly.", file=sys.stderr)
        raise
    print(f"Filed {rid} — Continue independent work. With the Stop watcher installed, "
          "I'll check at the end of each turn and keep watching for up to 24 hours "
          f"while this session stays open. Run check {args.project} on return or fall back to chat.")


def receipt(row):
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
    return f'{rid} {encode(row["question"])} {detail}'


def deliver(row, commit, entries):
    message = receipt(row)
    rid = row["request_id"]
    del entries[rid]
    commit()
    print(message, flush=True)


def collect(project, commit, entries):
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
            deliver(row, commit, entries)
    print(f"{len(pending)} pending decisions, 0 blocking")
    for rid, row in pending.items():
        if row is None:
            print(f"{rid} cannot be read from its filing directory {encode(entries[rid]['cwd'])}. "
                  "It is still pending as far as this session knows. "
                  "The operator can still answer it. Use --keep for this ID.")
        else:
            print(rid, encode(row["question"]), encode(row["options"]))
    return pending


def record(args, pending, commit, entries):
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
                deliver(winner, commit, entries)
            raise ValueError(f"Answer unconfirmed for {rid}. Review the receipt before retry.")
        if (row["state"] != "answered" or row["answer"]["option"] != option
                or row["answer"]["note"] != reply):
            raise ValueError(f"Unexpected receipt for {rid}. Run check before retry.")
        deliver(row, commit, entries)


def session_path(root, session):
    return root / hashlib.sha256(encode(session).encode()).hexdigest()


@contextmanager
def locked(path):
    deadline = time.monotonic() + LOCK_WAIT
    with path.with_suffix(".lock").open("a") as lock:
        while True:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    raise LockTimeout("Record is busy; try again.") from None
                time.sleep(LOCK_RETRY)
        yield json.loads(path.read_bytes()) if path.exists() else {}


def poll(path, parent, window, immediate, end):
    # Snapshot under the manual command lock, then release it during provider I/O.
    with locked(path) as projects:
        now = time.time()
        changed = False
        for entries in projects.values():
            for entry in entries.values():
                if "deadline" not in entry:
                    entry["deadline"] = now + window
                    changed = True
        if changed:
            save(path, projects)

    results = []
    for project, entries in projects.items():
        for rid, entry in entries.items():
            if entry.get("expired") and not immediate:
                continue
            if os.getppid() != parent:
                return None
            row, _ = decision("await", project, entry=entry, request_id=rid, timeout_seconds="0",
                              timeout=min(9, end - time.monotonic()))
            message = None if row["state"] == "pending" else receipt(row)
            results.append((project, rid, entry, message))

    # A failed lookup above leaves the entire batch unclaimed.
    messages, expired, deadlines = [], [], []
    with locked(path) as current:
        if os.getppid() != parent:
            return None
        for project, rid, entry, message in results:
            entries = current[project]
            if entries.get(rid) != entry:
                continue  # A manual command already consumed this receipt.
            if message:
                del entries[rid]
                messages.append(message)
            elif entry.get("expired"):
                continue
            elif time.time() >= entry["deadline"]:
                entries[rid]["expired"] = True
                expired.append(f"{rid} — Run check {project} or ask in chat "
                               f"and use record {project} to settle by ID.")
            else:
                deadlines.append(entry["deadline"])
        if expired:
            messages.append(f"Watch ended for {len(expired)} pending decisions, 0 blocking")
            messages.extend(expired)
        if messages:
            save(path, current)
            print("\n".join(messages), file=sys.stderr)
            sys.exit(2)
    return deadlines


def wait_until(wake, flag, parent):
    while time.monotonic() < wake and not flag.exists():
        if os.getppid() != parent:
            return False
        time.sleep(min(1, max(0, wake - time.monotonic())))
    return True


def watch():
    started = time.monotonic()
    parent = os.getppid()
    event = json.load(sys.stdin)
    session = event["session_id"]
    if (parent == 1 or not isinstance(session, str) or not session.strip()
            or not event["cwd"] or not isinstance(event["stop_hook_active"], bool)):
        return
    path = session_path(Path.home() / ".weft" / "ask", session.strip())
    if not path.exists():
        return
    interval, window, limit = INTERVAL, WINDOW, RUN_LIMIT
    # Only isolated tests can opt into short waits instead of five minutes per poll.
    if os.getenv("WEFT_ASK_TEST") == "1":
        interval = float(os.getenv("WEFT_ASK_TEST_INTERVAL", interval))
        window = float(os.getenv("WEFT_ASK_TEST_WINDOW", window))
        limit = float(os.getenv("WEFT_ASK_TEST_RUN_LIMIT", limit))
        if not (0 < interval <= INTERVAL and 0 < window <= WINDOW and 0 < limit <= RUN_LIMIT):
            return
    flag = path.with_suffix(".refresh")
    with path.with_suffix(".watch").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            # An answer during active work gets an immediate read at the next
            # Stop, even when a prior Stop still owns the sleeping watcher.
            flag.touch()
            return
        end = started + limit
        immediate = True
        while os.getppid() == parent:
            try:
                flag.unlink()
                immediate = True
            except FileNotFoundError:
                pass
            try:
                live = poll(path, parent, window, immediate, end)
            except LockTimeout:
                # Another process holds the record lock; skip this cycle and
                # keep watching instead of ending the watcher.
                if os.getppid() != parent:
                    return
                wake = time.monotonic() + min(interval, max(0, end - time.monotonic()))
                if not wait_until(wake, flag, parent):
                    return
                immediate = False
                continue
            if not live:
                return
            # Allow one bounded lookup per live ID before the run ends.
            remaining = end - time.monotonic() - min(9 * len(live), limit / 4)
            if remaining <= 0:
                noun = "question is" if len(live) == 1 else "questions are"
                print(f"{len(live)} {noun} still waiting for the operator. "
                      "Nothing needs doing. Watching continues.", file=sys.stderr)
                sys.exit(2)
            wake = time.monotonic() + min(interval, remaining, min(live) - time.time())
            if not wait_until(wake, flag, parent):
                return
            immediate = False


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
    path = session_path(root, session)
    with locked(path) as projects:
        # Older filenames hash both IDs. Import on first explicit project access.
        legacy = root / hashlib.sha256(encode([session, args.project]).encode()).hexdigest()
        if legacy.exists():
            if args.project not in projects:
                projects[args.project] = json.loads(legacy.read_bytes())
                save(path, projects)
            legacy.unlink()
        entries = projects.setdefault(args.project, {})

        def commit():
            save(path, projects)

        if args.action == "ask":
            ask(args, commit, entries)
        else:
            pending = collect(args.project, commit, entries)
            if args.action == "record":
                record(args, pending, commit, entries)


if __name__ == "__main__":
    if STOP:
        signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
        try:
            watch()
        except (OSError, ValueError, TypeError, KeyError, AttributeError, subprocess.SubprocessError):
            pass  # Failed reads retain the requests for a future Stop.
        sys.exit(0)
    try:
        main()
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        sys.exit(str(error))
