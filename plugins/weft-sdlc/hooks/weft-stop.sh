#!/bin/sh
# Reserve exit 2 for committed reminders, even if Python itself fails to start.
exec 3<&0
python=$1
shift
scope=
if [ "$1" = --check ]; then scope=$2; shift 2; fi
message=$("$python" -I -X utf8 - "$scope" "$@" 2>/dev/null <<'PY'
import fcntl, hashlib, json, os, re, shlex, signal, subprocess, sys, tempfile, time
from pathlib import Path

TIMEOUT = 4
deadline = time.monotonic() + TIMEOUT
guidance = "For the operator. You must not answer these questions. Ask now or finish work first."
field = r'"(?:[^"\\\x00-\x1f]|\\.)*"'
row = re.compile(fr'- ({field}) \[(?:(blocking) · project ({field}) · (?:run|task) ({field})|project ({field}))\] ({field})')

def weft(*args):
    proc = subprocess.Popen(sys.argv[2:] + list(args), stdin=subprocess.DEVNULL,
                            stdout=subprocess.PIPE, start_new_session=True)
    try:
        data, _ = proc.communicate(timeout=deadline - time.monotonic())
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        finally:
            proc.wait()
        raise
    if proc.returncode:
        raise ValueError()
    return data.decode()

def pending():
    text = weft("decisions", "list", "--view", "requests", "--state", "pending", "--summary")
    header, advice, *lines, end = text.split("\n")
    rows = {}
    blocking = 0
    for line in lines:
        key, block, project, ref, other, question = row.fullmatch(line).groups()
        key = json.loads(key)
        if not key or key in rows or not json.loads(project or other) or not json.loads(question):
            raise ValueError()
        if block:
            if blocking != len(rows) or not json.loads(ref):
                raise ValueError()
            blocking += 1
        rows[key] = line
    if end or advice != guidance or header != f"{len(rows)} pending decisions, {blocking} blocking":
        raise ValueError()
    return header, rows

def deliver(session, header, rows):
    directory = Path.home() / ".local/state/weft/claude"
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    path = directory / hashlib.sha256(session.encode()).hexdigest()
    with path.with_suffix(".lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            ids = json.loads(path.read_bytes())
        except FileNotFoundError:
            ids = []
        if not isinstance(ids, list) or not all(isinstance(i, str) for i in ids):
            return
        seen = set(ids)
        fresh = [line for key, line in rows.items() if key not in seen]
        if not fresh:
            return
        count = len(rows) - len(fresh)
        note = [f"Already shown in this session: {count}."] if count else []
        message = "\n".join([header, guidance] + note + fresh)
        tmp = tempfile.NamedTemporaryFile(dir=directory, mode="w", delete=False)
        try:
            with tmp:
                json.dump(sorted(seen.union(rows)), tmp)
                tmp.flush()
                os.fsync(tmp.fileno())
            os.replace(tmp.name, path)
            fd = os.open(directory, os.O_RDONLY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
        finally:
            Path(tmp.name).unlink(missing_ok=True)
        print(message)

def main(scope):
    if not scope:
        event = json.load(os.fdopen(3))
        session = event["session_id"]
        if (event["hook_event_name"] != "Stop" or event["stop_hook_active"] is not False
                or not isinstance(session, str) or not session or not os.path.isabs(event["cwd"])):
            return
        os.chdir(event["cwd"])
    workspace = json.loads(weft("workspace", "resolve", "--output", "json")).get("workspace")
    if not workspace:
        if scope:
            db = shlex.quote(sys.argv[4]) if len(sys.argv) == 5 else ""
            store = f" --db {db}" if db else ""
            install = f" --install-db {db}" if db else ""
            print(f'''Reminders will not work here. Set name and project_id, skip completed steps and assign each project.
weft workspace create "$name"{store}
weft workspace assign "$name" "$project_id"{store}
weft workspace bind "$name"
weft install --client claude-code --scope {scope}{install}''')
        return
    header, rows = pending()
    if scope:
        print(f"{workspace}: {header}")
    elif rows:
        deliver(session, header, rows)

main(sys.argv[1])
PY
) || exit 0
[ -n "$message" ] || exit 0
if [ -n "$scope" ]; then printf '%s\n' "$message"; exit 0; fi
printf '%s\n' "$message" >&2 || exit 0
exit 2
