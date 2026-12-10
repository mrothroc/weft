# ADR 0024 — Stage artifact collection remains Linux/Darwin only

- **Status:** Accepted
- **Date:** 2026-10-30
- **Basis:** operator acceptance on 2026-10-30; Windows remains unsupported for running work, with no Windows epic.
- **Related:** [ADR 0023](0023-engine-artifact-write-authority.md).
- **Source snapshot:** `a96d28cc868003a83ce3db3b6c2710b3f4a9ff4e`. File:line observations below refer to this HEAD. This record retains existing behavior and introduces no runtime implementation.

## Context

weft advertises Windows release binaries (`README.md:91`), and
`Makefile:2370` includes Windows release targets. Those binaries do not support
worker or engine execution today. Managed worktree common-directory locking
refuses on non-Unix platforms (`core/executor/workspace_worktree_lock_other.go:12`;
`docs/architecture/worker-lease-lifecycle.md:445`). CLI engine launch prepares its
environment before executing (`internal/executor/cliexec/cliexec.go:183`), but
its Git namespace verification refuses outside Linux/Darwin
(`internal/executor/cliexec/launch_git_path_other.go:5`). Non-Unix execproc kills
only the direct child and has no process-group cancellation
(`core/execproc/execproc_other.go:7`). Building a Windows binary is therefore not
evidence of a supported Windows execution path.

Stage artifact preparation and collection refuse outside Linux/Darwin with
`ARTIFACT_PLATFORM_UNSUPPORTED` (`core/executor/artifact_files_other.go:11`);
workflow admission checks the same platform restriction before an artifact stage
runs (`core/worker/workflow_artifacts.go:144`). Adding a Windows collector alone
would leave the upstream execution blockers in place.

The current collector pins the workspace and artifact-parent descriptors before
execution, then walks artifact-relative components using descriptor-relative
`openat` with `O_NOFOLLOW` and `O_DIRECTORY`
(`core/executor/artifact_files_unix.go:44`). The final open uses `O_NOFOLLOW` and
`O_NONBLOCK`; `fstat` requires a regular, single-link leaf. Per-file and aggregate
size caps bound the read rather than truncating accepted output
(`core/executor/artifact_files_unix.go:160`; `core/executor/artifacts.go:15`).
After reading, the collector compares size, modification/change times, link count
and descriptor/path identity, revalidates directory identity around the read,
and freezes accepted bytes with a digest
(`core/executor/artifact_files_unix.go:179`, `:211`).

These guarantees have limits. Opening the absolute workspace root can follow
symlinks in its ancestors; `O_NOFOLLOW` on that open protects the root's final
component. Descriptor-relative opens prevent artifact-relative symlink
redirection, but do not prohibit mount traversal. Identity and stability checks
detect observed changes; they provide no atomic filesystem snapshot or proof of
continuous ancestry or quiescence against an unrestricted concurrent writer.
Artifact collection is an ingestion boundary, not engine filesystem isolation,
as ADR 0023 already requires.

## Decision

Windows remains unsupported for running work; there is no Windows epic.
Retain stage artifact collection on Linux and Darwin only, with
`ARTIFACT_PLATFORM_UNSUPPORTED` elsewhere. Preserve the strict no-follow,
single-link, bounded-read and revalidation contract rather than introducing a
weaker portable fallback. Windows has suitable native primitives, but enabling
this ingestion surface ahead of supported execution and behavioral evidence
would add maintenance without enabling the worker or engines.

### Reopening Windows support

This decision may be revisited only if the operator makes Windows worker and
engine execution a supported goal, with the common-directory locking, Git
namespace verification and process-group cancellation blockers above addressed,
**and** a Windows NTFS host
or CI runner is available for behavioral evidence. Cross-compilation and vet do
not establish filesystem behavior: `Makefile:1545` explicitly says the Windows
vet gate does not execute test binaries. `CONTRIBUTING.md:198` records that the
repository has no CI until public.

If the decision is reopened, implement and verify a native backend preserving
the collector contract.
[NtCreateFile](https://learn.microsoft.com/en-us/windows/win32/api/winternl/nf-winternl-ntcreatefile)
supports per-component opens relative to a held `RootDirectory` handle;
[OBJ_DONT_REPARSE](https://learn.microsoft.com/en-us/windows/win32/api/ntdef/ns-ntdef-_object_attributes)
rejects parsing that encounters a reparse point. Require directory handles for
parents, retain them through collection, and reject any
`FILE_ATTRIBUTE_REPARSE_POINT` using
[GetFileInformationByHandleEx](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-getfileinformationbyhandleex)
with
[FileAttributeTagInfo](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_attribute_tag_info).
Reject all reparse tags, including junctions and mounted folders, rather than
checking only symbolic-link tags.

Reparse rejection does not reject
[hard links](https://learn.microsoft.com/en-us/windows/win32/fileio/hard-links-and-junctions).
Require link count one, compare held and reopened volume/file identities before
and after reading, and preserve bounded reads and stability revalidation.
[Handle information](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/ns-fileapi-by_handle_file_information)
exposes link counts; use
[FileIdInfo](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_id_info)
for volume/file ID comparisons, refusing when required evidence is unavailable.
These observations still do not establish historical provenance or an atomic
snapshot.

Keep the colon rejection in `core/process/definition_artifacts.go:28` to exclude
explicit [alternate data streams](https://learn.microsoft.com/en-us/windows/win32/fileio/file-streams).
Handle reserved device names, trailing dots/spaces, case aliases and short-name
aliases explicitly. String uniqueness alone cannot prevent declarations from
identifying the same object; reject identity collisions. The existing tilde
rejection does not cover every possible short-name alias, as Microsoft's
[naming rules](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file)
explain.

Windows tests must exercise normal collection, fresh slots, missing/empty/invalid
content and size boundaries; leaf and intermediate symlinks; junctions and mount
points; hard links; case and short-name aliases; reserved names and streams;
root/parent/leaf replacement; changes during reads; and failed-stage recovery.
Run behavioral tests on the Windows host, including adversarial swaps and
refusal controls, rather than treating successful vet as acceptance evidence.

## Consequences

The existing refusal remains explicit and preserves ADR 0023's ingestion
contract. Windows collector work is not planned. The native approach and reopening
criteria above describe what revisiting this decision would require; Windows is
not technically incapable of safe collection.
Other unsupported platforms continue to refuse and need equivalent platform
evidence before expansion.

There is an honest product gap: Windows binaries are advertised while workers,
managed workspaces and engine launch are unavailable there. The README must
qualify binary availability, and the stage-artifact contract must link this
decision. This record changes documentation only; it neither enables Windows
execution nor supplies new verification evidence for it.

## Alternatives

**Implement the native Windows backend now.** Handle-relative `NtCreateFile`
with reparse rejection is feasible, but leaves the execution blockers unresolved
and needs a Windows host for meaningful acceptance tests. It remains outside the
supported scope unless the operator revisits this decision under the reopening
criteria.

**Use CreateFileW with FILE_FLAG_OPEN_REPARSE_POINT and a string-path walk.**
[CreateFileW](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-createfilew)
can open the final reparse object itself. That flag does not establish an
all-components no-follow contract; reopening accumulated absolute paths can race
ancestor replacement. Restrictive sharing and mutation controls would require
their own proof. Prefer held-parent native relative opens.

**Replace both platform paths with Go 1.24 os.Root.** The
[Root contract](https://github.com/golang/go/blob/go1.24.0/src/os/root.go#L30)
is traversal-resistant, not strict no-follow: it permits symbolic links within
the root and does not prohibit filesystem-boundary traversal. On Windows,
[root_windows.go](https://github.com/golang/go/blob/go1.24.0/src/os/root_windows.go#L127)
uses no-follow native opens, then reads permitted links for resolution through
[doInRoot](https://github.com/golang/go/blob/go1.24.0/src/os/root_openat.go#L81);
the [native helper](https://github.com/golang/go/blob/go1.24.0/src/internal/syscall/windows/at_windows.go#L62)
sets `OBJ_DONT_REPARSE`. The public API does not expose strict rejection of every
link. Using it as the collector replacement would weaken Unix symlink rejection
and drop the collector's identity, single-link and stability checks unless those
were separately retained. Preliminary `Lstat` checks followed by opens would
reintroduce check/use races. It is not an equivalent shared implementation.
