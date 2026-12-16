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
| `Destination` | Lowercase SHA-256 hex of the repository identifier defined below |
| `Ref` | Full branch ref |
| `Number` | One-based contiguous publication ordinal |
| `Parent` | Previous outer Git ID or the empty string |
| `Previous` | SHA-256 hex of the previous record bytes followed by its raw signature, empty at genesis |
| `Author` | Signing pair |
| `Roots` | New root signing pairs sorted by fingerprint, without duplicate keys |
| `Payload` | SHA-256 hex of the whole reassembled packet |

For a local bare destination hash the exact approved absolute path bytes.
For GitHub hash the ASCII bytes of `git@github.com:OWNER/REPO.git` for
both SSH and HTTPS. Replace only the exact `https://github.com/` prefix
after [destination validation](../githubgit/README.md). Preserve the
owner, repository name, case and suffix. This keeps the original SSH
signature domain and allows peers to authenticate the same publications
using different transports. Each home seals the actual transport URL.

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

An optional trailer after the last box contains zero or more triples
of a four-byte box index, four-byte length and encrypted archive bytes.
Indices strictly increase and refer to existing boxes. Each archive
admits 28 through 2,097,280 bytes. Reject trailing fragments. The
signature covers the packet including the complete trailer. A publication
without archives uses the earlier framing unchanged.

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
  pair fingerprints), `History` (ordered active chapters) and optional
  `Earlier` (a link to a prior window, omitted when absent).
- Chapter fields are `Number` and `Sections`. Expanded history is a
  continuous suffix ending at the current publication. The root includes all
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

## Key history windows

Each scope has its own sequence. A writer forwards the current active
window and adds one chapter. When this would exceed 32 chapters or
1 MiB of serialized chapters, it archives the previous active window
once in the new publication. A scope always carries at least its current
chapter. Existing unpaged grants remain readable. Upgrade all readers
before enabling this writer because earlier readers reject the trailer.

An archive contains a compact JSON object with fields `History` and,
if present, `Earlier` in that order. Its key is 32 fresh random bytes.
The new grant carries a link with fields `Number` (the publication
carrying this archive and the first chapter of the new window), `Box`
(its index there) and `Key` (standard Base64). Encrypt the archive with
AES-256-GCM using a random 12-byte nonce prepended to the ciphertext and
a 16-byte tag. Additional authenticated data concatenates ASCII
`engram/keyvault/1/journal`, one zero byte, ASCII
`engram-scoped/v1/previous-window/` and the lowercase SHA-256 hex of
the compact JSON array `[channel,scope,number,box]`.

Each link must lead strictly backwards. Verify the carrier, channel,
scope, box index and uninterrupted chapter numbers before using the
keys. A removed scope cannot inherit an old grant when reintroduced.
Every preceding window required for a cold read must open before
acceptance. For a sealed prefix, compare the active window through the
receipt ordinal, including its link. The pre-window commitment is the
hash of the bare chapters array. Subsequent commitments hash the window
object. New keys are never sent through old links.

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

The disposable outer cache contains just the authenticated tip, including
its parent link, sealed in bounded chunks for one identity, signer, binding,
validation profile, provider pin and signed observation. The tip is eligible
only at an existing matching pin. An incoming suffix must join that parent
and authenticate against the preceding roster. A missing cache or an
incompatible inner receipt requires a cold observation. Export and fresh
clone use a full observation, including for historical revisions.

Excessive fetches are split into bounded pages. The controller reads the
pages backwards following exact Git parent IDs. Each page must supply
complete trees and no unrelated objects. Ciphertext may be mapped from
private, unlinked scratch files. The controller authenticates the line
forwards, checks the independent floor and compares the live ref again.
No partial page is a checkpoint. Publication still requires one direct
child, a durable intent before transfer, a conditional update and exact
readback from the service.

## Local verification workspace

The scoped CLI opens a private workspace for each cycle, including local
queue checks. Each bundle retains the object, expansion, inflation and
delivery limits of the scoped codec. A missing or ambiguous object in a
new packet cannot be supplied by the workspace. Thin deltas can borrow
only explicitly named bases from the authenticated predecessor. Snapshot
validation retains the separate projection budget on every transition.

The host lends unlinked, read-only mappings for raw Git data after the
first 8 MiB of unique bytes. A segment normally holds at most 8 MiB.
A single larger object gets its own segment within the object limit.
The mapping is compared with the source before use. The process closes
all mappings at the end of the cycle. All raw Git material, including
earlier versions, is sensitive. Use a protected local volume for scratch.

The index charges one slot per distinct OID. Its estimate uses 1 KiB per
slot with allowances of one eighth of reported memory and one sixteenth
of free scratch space, preserving the original in-memory object budget
as a floor. The actual scratch allowance is shared with encrypted outer
pages. Mapped bytes can still be resident. Index metadata, child processes
and temporary allocations require additional memory. Resource exhaustion
stops processing. Run the [history rehearsal](../../../tools/scoped/README.md)
before deployment at a new scale.

After authenticating a sealed local receipt, the same synchronous cycle
may reuse the verified bytes only for an exact match of the database
image. This optimization covers simple compressed layouts of at most
64 MiB with at most 1,024 enumerated entries. It hashes the file names,
lengths and bytes, including Git configuration, indexes and loose objects.
Unknown layouts fall back to object reads. Pack/index verification also
checks raw file identities and bytes on reuse. A new command always
needs its own evidence. The workspace cannot authorize a checkout, clear
an intent, promote a pin or otherwise change the trust decision.
