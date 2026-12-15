# Scoped transport wire notes

This is the experimental wire profile used by the
[reference CLI](../../../docs/cli/README.md#105-encrypted-experimental).
The [operator guide](../../../docs/scoped-encryption.md) covers the trust
boundary, platform requirements, failure modes and a rehearsal.

## Public Git objects

Use one dedicated repository and one direct `refs/heads/` branch.
GitHub transport uses SHA-1. The local bare transport matches the inner
object format at creation and uses the independent pin width at acquisition.
A publication consists of exactly one commit with zero parents at genesis
and one parent thereafter. Encode the commit in the following order, with
LF on every line, omitting the parent line at genesis.

```text
tree <tree-id>
parent <previous-commit-id>
author Engram <transport@example.invalid> 946684800 +0000
committer Engram <transport@example.invalid> 946684800 +0000

Engram encrypted transport
```

The root tree consists of `parts/` (40000), `record` (100644) and
`signature` (100644). Parts are regular 100644 files named with zero-based
eight-digit decimal numbers. Split the exact packet at 32 MiB boundaries.
The last part is nonempty and can be shorter. Reject extra entries, missing
objects, mixed profiles, multiple parents and bytes outside this grammar.

## Canonical records

The bytes of `record` are ASCII `engram-scoped/v1`, LF, then a compact
UTF-8 JSON object without a trailing newline. Ordered field names follow.
All fields are required even when empty. Use nonnegative decimal integers
without leading zeros. Quote strings using the Go `encoding/json` compact
encoding including HTML escaping. Use raw UTF-8 except standard JSON control
and quote escapes, `\u003c`, `\u003e`, `\u0026`, `\u2028` and `\u2029`.
Reject any input that does not re-encode byte-identically.

| Field in wire order | Value |
|---|---|
| `Channel` | 16 random bytes as 32 lowercase hex digits, fixed at genesis |
| `Destination` | Lowercase SHA-256 hex of the exact approved endpoint bytes |
| `Ref` | Full branch ref |
| `Number` | One-based contiguous publication ordinal |
| `Parent` | Previous outer Git ID or the empty string |
| `Previous` | SHA-256 hex of the previous record bytes followed by its raw signature, empty at genesis |
| `Author` | Signing pair |
| `Roots` | New root signing pairs sorted by fingerprint, without duplicate keys |
| `Payload` | SHA-256 hex of the whole reassembled packet |

A signing pair is an object containing `Pair` (the fingerprint of the
canonical public declaration, including LF) and `Key` (an array of 32
decimal Ed25519 public key bytes), in that order. The signature is a raw
64-byte Ed25519 signature of the 32-byte SHA-256 digest of ASCII
`engram-scoped/v1/signature`, one zero byte, then the exact record bytes.
Apply the [strict A and R point checks](../../../tools/ed25519check/README.md).

Authenticate the independently supplied initial pair, its membership at
genesis and the independent outer ID on the chain. For each successor
use the previous root set to authorize the signer. Authenticate every
link from genesis, including a retained checkpoint and its signed digest.
A full reader additionally checks all root lists against accepted Git
trees. The service must honor conditional updates against the exact
previous ID or verified absence. After an ambiguous transfer the controller
reconciles the exact signed candidate before permitting a new attempt.

## Encrypted bodies

All lengths and counts in the packet are unsigned big-endian 32-bit
integers. Concatenate a box count and this sequence for each box.

```text
ring_byte_count | ring | data_byte_count | data
```

Each ring and data stream is a complete binary age envelope using only
`mlkem768x25519` stanzas. Authenticate to EOF before releasing plaintext.
Data has one stanza for a freshly generated scope data identity. A ring
has one stanza for each effective pair in fingerprint order. Structural
inspection can check types and counts. Only a holder of the appropriate
key can establish that a specific recipient can open a given envelope.

Box zero is the root. Other boxes are ordered by the UTF-8 bytes of
root-relative directory paths that add keys. Directory names are inside
the encrypted bodies. An empty string represents the store root. The
private JSON objects below use the same compact encoding. Byte strings
use padded standard Base64.

- Ring fields in order are `Channel`, `Scope`, `Members` (sorted effective
  pair fingerprints) and `History` (ordered chapters).
- Chapter fields are `Number` and `Sections`. History is a continuous
  suffix ending at the current publication. The root includes all
  publications. Its single section references the root box. Every other
  chapter enumerates its own box and **all** additional scopes beneath
  it in the layout of that publication, in increasing box order.
- Section fields are `Scope`, `Box` and `Secret` (the 77-byte private
  age data identity without a line ending). Never place a member's
  private identity here. Full readers verify the expected inventories
  and decrypted file bytes against each corresponding Git snapshot
  before carrying chapters forward.
- A full non-root body contains `Channel`, `Number`, `Scope` and `Files`.
  `Files` maps full relative paths to byte strings in lexical path order.
  Each entry belongs to its nearest scope. No Git objects or preparation
  programs are executed during export. A subtree reader authenticates
  the publisher's projection and cannot independently audit hidden data.
- An incremental non-root body contains `Channel`, `Number`, `Scope`,
  `Base`, `Put` and `Delete` in that order. `Base` is lowercase SHA-256
  hex over the canonical **full** non-root body of the same scope in
  the preceding publication, including that earlier number. `Put` is
  a map of new and changed files using the same encoding as `Files`.
  `Delete` is an ascending list of existing paths without duplicates or
  overlap with `Put`. Unchanged scopes carry an empty map and empty list.
  The first chapter of a scope, including each descendant of a newly
  added ancestor, requires a full body. Apply chapters by scope path,
  even when the box index changes. Discard vanished scopes at each step.
  Reject any invalid base, redundant replacement, unsafe path or missing
  prerequisite before exposing files. A reconstructed directory body
  admits 65,536 files and 64 MiB of raw paths plus contents. Subtree
  reconstruction allows 128 MiB across the selected chapter.
- The root data body uses the existing
  [bundle encoding](../bundle/data.go). The policy digest is SHA-256
  of the compact JSON encoding of `Roots`. The writer digest is SHA-256
  of the author's raw Ed25519 public key. Both use lowercase hex. The
  operation is a fresh 16-byte identifier in hex. The header includes
  inner object format, base, tip, bundle length and SHA-256. A blank
  line terminates the header. A Git v3 bundle follows, full for genesis
  and incremental against the exact preceding accepted tip thereafter.

Outer Git object IDs locate publications. An inner commit preserves the
original store history. Ed25519 keys, the initial pin and the signed
payload hashes authenticate the association. An accepted local commit
alone cannot authorize an encrypted publication.

## Local verification checkpoint

The authenticated home stores the observation pin separately from the
last verified prefix. That prefix binds the outer commit and record
digest, policy and writer binding, inner range, rule revisions, unique
operation IDs and SHA-256 inventory of all reachable objects. Each active
scope also commits to the canonical ordered history of its key chapters.
Compare every overlapping history before reusing a prefix. A new scope
must begin on an actual layout boundary. A publication attempt becomes
reusable only after exact readback. A verified incoming line can be reused
after local integration or completed installation. Retained replay,
installation and uncertain publication continue to take precedence.

A separate optional cache holds the authenticated outer Git closure,
sealed in bounded chunks for one identity, signer, binding, validation
profile, provider pin and signed observation. Reuse requires an existing
matching pin. The cached prefix is never supplied as newly received data.
Missing or invalid chunks force a full observation without changing the
floor. An incoming suffix must join the exact parent, introduce only
reachable objects and authenticate against the previous root roster.
Preparation and readback use the same old base independently. Only the
server's exact publication can complete the durable intent.
