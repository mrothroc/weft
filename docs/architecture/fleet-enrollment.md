# Fleet enrollment

Self-hosted workers join a project through an SSH enrollment the coordinator
owns ([ADR 0025](../adr/0025-self-hosted-worker-fleet.md)). This document covers
the operator commands that create and change an enrollment, and what each one
guarantees. The store is `internal/daemon/poolstore` (`pool_fleet_enrollments`,
plus the fleet columns of `pool_workers`). The SSH readiness proof is
`internal/daemon/fleetssh`. The commands are `weft worker fleet` in
`internal/cli`. Their JSON shapes are in [CLI JSON output](cli-json-output.md).

## Inputs

Every command takes `--config FILE`, a strict operator-owned JSON file that
must sit outside any checkout. It names one canonical `project_root` and one
proposal per worker ID. A proposal is only a proposal. Once an enrollment is
committed, every dial reads the committed record, so editing the file cannot
move a live endpoint, pin, key, profile or scope.

`enrollment_id` is the stable identity the worker host's `weft worker ssh-peer`
profile presents in its registration. It survives rotation and re-enrollment,
so the operator sets it once on both sides.

Host keys are verified out of band. The commands accept only the public key
files the operator names. They publish the verified entries as an immutable,
content-addressed file under `<project>/.weft/fleet/pins/` and record its path
and digest. Before a dial reuses committed pins, the file is checked against
the digest. A missing or changed file refuses with `FLEET_HOST_PIN_MISSING`
and points at re-enrollment. SSH runs with an inert configuration file and
every option on the command line, so the operator's `~/.ssh/config`, agent and
default identities never take part.

## Readiness before authority

`enroll`, `rotate` and `re-enroll` each prove readiness before they change
authority. The proof dials the worker over pinned SSH, completes the fleet
handshake, and checks the worker's registration against the proposed
enrollment. The channel never registers a pool session and refuses every lease
and effect request. A failed proof changes nothing. A staged rotation
candidate is cleared, and the active key keeps working.

All three commands need a peer on the worker host. sshd runs the fixed
launcher for the enrolled key, and the launcher must start
`weft worker ssh-peer`. When sshd accepts the key but the channel ends before
any peer frame, the refusal is `FLEET_PEER_UNAVAILABLE`: the peer is missing,
or it exited before init. The refusal carries the remote exit status so the
operator can tell the two apart, and never a generic SSH failure. OpenSSH
reserves exit status 255 for its own failures, so any other status after
authentication belongs to the remote command.

## Commands

- `enroll WORKER_ID --print-ssh` renders the `known_hosts` lines and the
  restricted `authorized_keys` line, and changes nothing. Without
  `--print-ssh`, it proves readiness and commits revision 1. The store refuses
  activation unless the proof matches the proposed scope and build.
- `rotate WORKER_ID --expected-revision N --successor-key-file FILE` stages the
  successor and proves readiness with it alone. It then promotes it by
  compare-and-swap on the base revision, candidate and authority epoch.
  Promotion fences idle sessions of the old revision. Sessions holding a live
  grant drain: they renew and settle only the grants they already own and get
  no new work. The result names the old key for removal from the worker host.
  `--abort` clears a staged candidate that an interrupted rotation left behind.
- `revoke WORKER_ID --expected-revision N` works without a peer. In one
  transaction it checks the revision, advances it, marks the enrollment
  revoked and clears any candidate. It also fences every session of the
  enrollment, draining ones included, and writes its receipt (see below).
- `re-enroll WORKER_ID --expected-revision N` replaces a revoked enrollment, or
  one whose native scope changed. It keeps the enrollment ID and worker ID and
  takes freshly verified pins, key and scope. It activates a higher revision
  only after a proof under the new scope, and fences the old sessions. Use
  `rotate` to change only the key.
- `list` reads committed records, including revoked and rotating ones.

Each mutation takes the revision the operator last saw. A stale revision
refuses with `FLEET_ENROLLMENT_MISMATCH`, so two operators cannot silently
overwrite each other.

## What revocation guarantees

Revocation stops the enrollment taking or keeping lease authority. Its
sessions are refused `AcquireNext` and grant renewal with
`FLEET_ENROLLMENT_REVOKED`. A new registration under the old key is refused
even if the key is still installed at sshd. A run the revoked worker could not
take stays available to other workers. Other enrollments and the pool's global
authority epoch are untouched, so one revocation never stops the rest of the
fleet.

Grants the revoked worker already holds, their pending effects and their
holds keep their settlement rules (ADR 0025, AC2′). The worker can still
acknowledge and settle a grant it holds until it expires, and an unsettled
grant ends through the ordinary lease-loss and process-hold path. Revocation
supplies no drain evidence. Whether settlement from a revoked credential
should instead be refused is an open security design question. It trades a
revoked worker's result against turning its applied effects into unsettled
holds that an operator must recover.

A revocation and a scope change each write one receipt in `pool_operations` in
the same transaction as their fence. The receipt sits under an archived
`pool_runs` anchor for the enrollment. Retrying the same revocation replays
the receipt. Retrying with different input is refused. The revoke result lists
every client key fingerprint to remove from the worker host, including a
staged rotation candidate.

## Not covered here

A live coordinator does not yet reload enrollments or cancel open SSH channels
when one of these commands commits. A revoked session finds out on its next
lease, renewal or settlement. Production composition of the fleet coordinator
and `weft worker ssh-peer` is specified in ADR 0025.

## Tests

Real-sshd tests run on darwin and linux through `fleetsshtest`, a same-UID
OpenSSH fixture whose forced command re-executes the calling test binary as
the peer. A host that cannot run sshd fails these tests unless
`WEFT_FLEET_SSHD_SKIP` gives a reason.
