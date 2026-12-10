# Cross-language settlement digest vectors

`digest_vectors.json` contains 36 positive vectors and 14 rejection vectors. The expected digests were captured from the public Go helpers by `TestDispatchSettlementDigestVectors`; that test also runs `conformancetest.RunCanonicalJSON` against the moved package's existing golden corpus. The initial input corpus came from a Python draft; Python output is not the certification source. Regenerate the input corpus independently if desired, but retain Go-computed expectations and inspect any changed bytes as a contract change.

Each positive vector includes original UTF-8 input hex, canonical JSON, canonical UTF-8 hex, byte length, algorithm and lowercase expected digest. SHA-256 consumes the decoded canonical hex bytes without a BOM, newline, terminator, length prefix or whitespace suffix. Use the hex to avoid accidental Unicode or escape changes in a text editor.

| Helper | Exact preimage | Vectors |
| --- | --- | --- |
| `DispatchRequestDigest` | Complete strictly validated JSON object, retaining unknown members | R01–R19 |
| `DispatchLifecycleCommandDigest` | `{"version":1,"binding":B,"command":L}` after typed argument validation | L01–L05 |
| `DispatchAcceptanceDigest` | `{"version":1,"binding":B,"kind":"acceptance","request_digest":R}` | A01–A02 |
| `DispatchSettlementCommandDigest` | `{"version":1,"binding":B,"command":S}` after typed argument validation | S01–S10 |

There is no independent whole-receipt digest. Binding input digests are opaque frozen host facts, not hashes a provider recomputes from the binding. Effect ID, current handle and expected namespace are excluded from the settlement command preimage, but must still pass separate authorization, uniqueness and fencing checks before even receipt replay. Changing the epoch therefore preserves the command digest, not permission to use an old handle.

## Canonical encoding and optional fields

The authoritative profile is the public `daemonproto` package documentation. It is the existing Go JSON profile, **not RFC 8785/JCS**:

1. Strictly validate exactly one non-null UTF-8 object, including duplicate/case-fold-collision, size and depth checks. Invalid input produces an error and no digest.
2. Decode numbers with `UseNumber`; preserve number lexemes. `1`, `1.0`, `1e+00`, `1E+02` and `-0` do not undergo numeric normalization.
3. Recursively sort object keys by decoded UTF-8 byte order. Preserve array order. Emit compact JSON without trailing whitespace.
4. Decode string escapes, then use Go's standard JSON escaping. Escape HTML characters `<`, `>` and `&`, and U+2028/U+2029, using lowercase Unicode escapes; do not escape slash. Other Unicode scalars use UTF-8. Do not normalize Unicode, paths, IDs, timestamps or string whitespace.
5. Raw object digests retain absent versus null versus explicit empty members. Typed helper envelopes first marshal their declared DTOs: an `omitempty` member can be absent. The existing lifecycle envelope decoder permits omission of such a member and rejects explicit null. All new settlement DTO fields are required/non-null, including explicit empty context strings and empty arrays/maps. Empty `task_id` explicitly requests the complete authorized pending inventory.
6. SHA-256 hash the resulting bytes; encode the 32 bytes as 64 lowercase hexadecimal characters.

For typed helper vectors, `input_utf8_hex` is the constructed digest envelope, not a full wire Apply request. The Go test decodes its arguments and invokes the helper; reordered S02 input intentionally constructs the same envelope as S01.

## Baseline chain

| Meaning | Vector | Go-computed digest |
| --- | --- | --- |
| Projected immutable request fixture | R17-enqueue-admission-facts | `d1b74f10f38c33fc1cb6ce1c62e46a2a3ae8251066dd7304bd609353326fad3e` |
| Acceptance for baseline binding and R17 | A01-redispatch-acceptance | `eefc1bb3756c6d64ab5d5907fe7996c717cd8471449566057a27abff26084b75` |
| Resolution with exact A01 reference | S01-base | `c27385436ff1d7f003d5a075ff828bdc6100d700114f31288b86ccd7b508a78c` |

R17 is a digest preimage fixture; it does not claim to satisfy every host enqueue DTO field or provider policy. The linked `fixtures` object supplies B and S. Receipt timestamps and the resulting revision are selected once by the provider and are not digest inputs.

R01 covers `{}`; R02/R03 distinguish null/absence/empty containers. R04/R05 pin recursive ordering. R06–R09 pin numeric spelling; R10/R11 pin Unicode escape equivalence and Go escaping. R12/R13 distinguish composed/decomposed Unicode. R14 distinguishes UTF-8 key sorting from UTF-16 sorting; R15/R16 retain array order. R17–R19 distinguish omitted/empty/nonempty predecessor. L03/L04 omit cleanup reason/actor; N14 rejects their invalid typed presence. L05/A02 cover explicit empty escalation ID in existing initial-enqueue shapes. S03 covers Unicode/HTML/newline/separator strings; S04–S09 change every command/binding dependency; S10 and N09 pin the inclusive 4096 UTF-8 byte answer limit.

N01–N06 are malformed JSON/root shapes; N07–N13 are invalid settlement commands; N14 is an invalid lifecycle cleanup command. They have no digest. Descriptive `rule` labels in this inherited input corpus are explanatory, not a new wire enum. Pin the typed `INVALID_PARAMS` / `strict_json_upgrade_required` class at ingress, not those prose labels. The Go rejection test executes all 14 rows.

## Reproduction

From the repository's `core/` directory, run the pinned Go toolchain with:

```text
unset WEFT_RUNTIME_DIR
python3 ../tools/check-runtime-isolation/check.py go test -count=1 -v ./plugin/daemonproto -run TestDispatchSettlementDigestVectors
```

Each subtest emits `GO_DIGEST <vector-id> <digest>` after invoking its actual public helper, comparing the golden value and checking the supplied canonical preimage through `DispatchRequestDigest`. There are 36 such lines. Replacing expected values requires explicit review of the helper behavior and canonical bytes; do not make an assertion green by silently accepting its output.

A non-Go implementation should first compare its canonical bytes for each `input_utf8_hex`, then compare SHA-256. Hashing the supplied canonical bytes alone verifies SHA handling, not canonicalization. Match the baseline chain references as strings. Unpaired-surrogate escape policy is inherited from the existing strict validator/Go implementation; this scalar corpus does not add a new normalization policy or claim exhaustive surrogate coverage.
