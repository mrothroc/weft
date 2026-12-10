# internal/procidentity — agent orientation

The host's process identity and census probe for `core/execproc`, on darwin
(`sysctl`/`kinfo`) and Linux (`/proc`). The rules, and why each one exists:
[execproc-cli-primitive.md § Observed launches and the process census](../../docs/architecture/execproc-cli-primitive.md#observed-launches-and-the-process-census).

- **Never presume a process is dead from an error code.** Omit an unreadable row only
  when an independent `kill(pid, 0)` returns ESRCH or the full topology proves the row
  foreign. Any other row fails the census with `ErrProcessUnverifiable`; keep both
  `errors.Is` matches working.
- **Only whole-table list EIO/EINTR/EAGAIN is recoverable census history.** Mark
  that boundary with `CensusSnapshotUnavailableError`, never a row/capture,
  boot, visibility or scope error. A successful post-join census must cover
  every retained identity with no other anomaly; reason records recovery and
  outage count. All other failures remain sticky. A detached/reparented child
  missed during a gap remains an accepted discovery limit, not proof of death.
- **Darwin argument EIO retries require positive coherent evidence.** Later
  readable argv may resolve EIO only with unchanged PID/birth/topology/credentials.
  Persistent live unreadability still fails within the existing finite budget;
  lifecycle and independent Gone classification remain separate.
- **No group-id-only shortcuts.** A process group id proves neither parentage nor birth.
  Its removal is why Linux `hidepid=1` hosts fail closed.
- **A visible zombie-only Linux group is accepted only with a complete `/proc`
  view.** Mountinfo must prove one full proc mount at `/proc` with `hidepid`
  absent, `0` or `off`; restricted, unreadable or ambiguous proof fails closed.
- **Only the darwin machine source is remembered across captures.** IOPlatformUUID
  cannot change while a process runs, and reading it execs `ioreg`, which under heavy
  load can outlast the fixed capture budget. `machineIdentityCache` keeps the first
  accepted value only; failures and blank answers are read again and still fail
  closed. The boot session and process view are read on every capture. Linux machine
  sources stay per capture, because they are operator-provisioned files.
- **`Census` must be safe for concurrent calls**: a census abandoned at a deadline can
  still be running when the next one starts.
- **`ProcessEvidence.Owned` and census scope carry the residual roster plus leader
  anchor, not lifetime genealogy.** A successful complete census can retire absent
  descendants; unreadable retained PIDs must never masquerade as absence. Roster
  size never establishes drain, and retained birth mismatches remain fail-closed.
- **Optional `SignalOwned` binds signals to instances:** Linux pidfd or Darwin arm64 audit token; unsupported platforms report survivors without a PID-kill fallback.
- **Test fixtures signal only groups they own.** Use the guarded helpers: pid > 1, the
  process leads its own group, and that group is not the test runner's. A cleanup that
  signals pid 0 kills the test runner's own process group.
- **Linux row logic is untagged, so its tests run on any host.** The Linux adapter files
  are tag-guarded; with no Linux machine, cross-compile and vet them
  (`GOOS=linux go vet`, `go test -c`).
