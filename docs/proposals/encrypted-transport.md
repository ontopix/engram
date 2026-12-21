# Encrypted transport for a shared Engram memory

| | |
| --- | --- |
| Status | Historical laboratory proposal. The reference CLI uses [scoped encryption](../scoped-encryption.md). |
| Revision | 2026-12-14 |
| Profile | `engram-encrypted-git/v1-draft.2` |
| Baseline | [Git-managed stores v1](../spec/annex-git.md) and Engram 1.0.0-rc.12 |
| Delivery | [Implementation plan, tests and rollout](encrypted-transport-implementation-plan.md) |

This document defines a candidate **optional transport**. Its validity rules
apply only to the proposed profile. It has no normative effect on the current
standard, Agent Protocol or [reference CLI](../cli/README.md). Draft encodings
are for synthetic interoperability tests pending security review.
Draft 2 changes the signed record grammar and enrollment sequence. A draft 1
chain requires separate verification and a new channel. Reject mixed chains.

For an example, see [admitting and later revoking a reader](#8-worked-history).
For implementation details, start with [trust and keys](#3-trust-and-keys),
[the wire format](#4-outer-wire-format), [verification](#5-receiving-and-verifying-a-branch),
[membership](#6-access-lifecycle) and [synchronization](#7-synchronization-and-evidence).

## 1. What changes for a user

A host works with ordinary, readable Markdown and a complete local Git
history. GitHub holds the authoritative **published** history on one branch
in a separate repository. To reconstruct that history, a new machine needs
the repository, an independently authenticated invitation and its own private
key. No permanent coordinator, online administrator or other clone is needed
for normal synchronization.

- **All or nothing.** Every published version of every logical path is
  encrypted. This includes paths, maps, schemas, records, attachments, hook
  and routine files, tree structure, inner object IDs, authors, timestamps
  and messages. There is no plaintext index for search or browsing.
- **One identity per execution environment.** Agents sharing the same
  protected environment share its read access. Separate environments can be
  enrolled and revoked independently. A new process on an existing host
  does not need its own copy of every other host's public key.
- **Full history on admission.** An administrator encrypts a small collection
  of historical keys for the approved group. Historical data and commit IDs
  stay unchanged. Subsequent writes use the current group key.
- **Explicit admission.** A public key in a commit, pull request, directory
  or account is only a request. Even someone who can replace the remote
  branch cannot create a valid authorization with repository credentials.

```text
Environment A              Shared Git service                Environment B
readable managed Git       dedicated outer repository        readable managed Git
    I0 → I1                A1 → P1 → D1 → A2 → P2 → D2           I0 → I1
      └─ audit, encrypt, sign ─┘             └─ verify, decrypt, audit ─┘

A1 authorizes P1. P1 establishes access. D1 carries I0.
A2 authorizes a change without sending keys. P2 admits B. D2 carries I0..I1.
B can reconstruct I0 from the original D1. Only D records carry memory.
```

The **inner tip** is the last audited managed commit represented by a data
record. The **outer tip** identifies the latest transport record, including
an access-only change. Local acceptance can be ahead of publication. A claim
about shared memory identifies both tips and the active access policy.
An authorization awaiting its policy suspends publication of data.

## 2. Boundaries and threats

### 2.1 Local, remote and trusted state

| Location | Contents | Trust |
| --- | --- | --- |
| Inner repository | Working draft, initial candidate in the index, accepted commits, local refs and recovery state | Plaintext on an authorized host |
| Outer repository | One append-only sequence of signed records and encrypted payloads | Untrusted storage and delivery |
| Host controller | Endpoint binding, trusted public root, checkpoint, identity handles, permissions, receipts | Protected separately from both repositories |
| Offline custody | Independent recovery identity and separately backed-up administrator signing key | Operator-controlled recovery |

Only the inner repository is a managed store. Its final candidate, one-shot
acceptance transaction and raw history retain the [Git annex](../spec/annex-git.md)
semantics. No logical file is transformed by a clean/smudge filter.
[Writable presentation](../spec/annex-git.md#23-writable-presentation)
requires byte transparency. Encryption runs after acceptance and before
publication. An outer Git checkout has no valid Engram snapshot of its own.

An encrypted deployment keeps the outer endpoint out of the inner repository's
fetch and push configuration. The outer Git process sees only validated outer
objects. It has no access to the inner object database through alternates,
shared packs, refs, hooks or inherited configuration. Plaintext export, local
backups and any external tools that can read the checkout remain host concerns.

### 2.2 Guarantees and limits

| Event | Expected outcome |
| --- | --- |
| Git host reads all stored objects | It learns traffic metadata, but cannot read the memory without decryption material. |
| A repository writer adds a recipient, replaces the root or edits an encrypted bundle | Trusted clients reject the change. There is no automatic re-encryption or fallback. |
| A reader with valid Git credentials submits data | A separate authorized writer signature is required. |
| An authorized writer submits an invalid transition | The full inner audit rejects it, even with a valid signature. |
| The host replays an older tip or gives two clones different views | A protected checkpoint detects regression or incompatible ancestry relative to that clone. Unseen forks require independent checkpoint comparison. |
| An authorized reader discloses a key or copies plaintext | Confidentiality of the exposed generations is lost. Rotation protects later publications under the conditions in §6. |

Visible information includes repository and account names, the outer branch,
network endpoints, push times and actors, sizes, frequency, number and kind
of records, opaque channel ID, policy and epoch changes, signatures and
recipient count. A public signing key associated with an identifiable
request can link that writer to public signatures. Use a private request
channel to avoid advertising that association. Use neutral repository and
branch names. Authorized readers
also see the historical membership directory. Data sent to a model, local
search indexes, screenshots, logs, swap and backups are outside this profile.

An exact-parent update serializes competing children only within a view
where the service honors the condition. A signed chain alone proves neither
exclusive publication across views nor atomic delivery of P1/D1. Keep the
observed ref update and transfer receipts separately.

The service can withhold or delete objects and block publication. A valid
signature proves approval by a key. The truth of a note, the identity of
an inner commit author and global freshness each require separate evidence.
A compromised controller or a malicious key holder can disclose what it
can read. No policy can recall copies already made.

### 2.3 Information handling

| Class | Examples | Permitted destination |
| --- | --- | --- |
| Public protocol material | Generic outer metadata, signed digests, public verification keys, deliberately shared application keys | Outer records in the closed format below, or the intended public exchange. A key alone conveys no authority. |
| Private evidence | Invitations, checkpoints, receipts, member associations, guarded bases, inner IDs, conflict details, paths, authors and messages | Authenticated private channels, protected local state and explicitly authorized local results, including exports |
| Secrets | Private identities, epoch keys, plaintext rings, pending challenges, provider credentials and signing handles | Isolated controller or key provider, with only purpose-specific private input to the component that needs it |

An invitation contains private evidence even though it carries no private key.
Keep private evidence and secrets out of public requests, generic transport
errors, progress messages, crash reports, tracing and telemetry. A local
conflict view may include paths for the operator. Its ordinary log entry
carries only a category and an opaque correlation ID. Treat a prepared
keyring ciphertext as sensitive delivery material until release under §6.1.
Encrypted memory in transit remains subject to the metadata limits in §2.2.

## 3. Trust and keys

### 3.1 Independent capabilities

| Material or permission | Holder | What it permits |
| --- | --- | --- |
| Environment encryption identity | One isolated environment | Open its authorized keyring and read the complete covered history |
| Writer signing key | One writing environment | Authenticate a data record while listed as a writer |
| Administrator signing key | Administrator, outside normal agent execution | Authenticate the access policy, including rotation and recovery changes |
| Recovery encryption identity | Offline custodian | Recover the keyring if regular identities are lost |
| Git credential | Host transport | Contact the service within the provider's permissions |
| Local authorization | Host controller | Accept locally, fetch, publish once or synchronize automatically, each at its own scope |

Signing and encryption use independent keys. No key is derived from another
role's key. Administrator status alone grants neither decryption nor data
publication. An administrator changing membership also needs access to the
current ring through an authorized environment or an explicit offline recovery
ceremony. The recovery identity alone cannot sign any publication.

One environment can serve several agents only if they may all read the
same memory and history. Separate OS accounts or isolated execution
environments are appropriate for separate trust boundaries. Agent prompts
and memory files never carry private keys.

Maintain a cumulative role history from **all** verified directories.
Compare canonical public key bytes, including across nonadjacent revisions.

- The sets of member, recovery and epoch recipients are pairwise disjoint
  over the channel lifetime. A recipient cannot switch sets in either
  direction, even following removal. A continuing member or recovery
  recipient may retain its key. A removed recipient never returns under
  that key. Re-enrollment uses a fresh identity and proof.
- Each epoch has exactly one recipient, distinct from every other epoch.
  Repeated references to an epoch preserve its key. Check each derived
  public recipient against every directory for that epoch.
- The administrator's signing key is disjoint from all writer keys.
  A writer key belongs to one member during one uninterrupted grant.
  A retired signing key never returns, including under another member.

The controller checks these rules before approval. A verifier repeats them
during the historical audit. Keep a protected retirement log for abandoned
deliveries whose keys may have escaped outside the accepted chain. If the log
is lost, apply §7.1 before admitting replacements. Public comparisons
cannot establish independent random generation, which is a key-provider
obligation.

### 3.2 Two levels of key distribution

1. **Memory.** For epoch `e`, generate a fresh random age identity
   `K[e]` for this channel. Encrypt each data package and each private policy
   directory to its public recipient. The [age v1 format](https://github.com/C2SP/C2SP/blob/main/age.md)
   creates its own fresh symmetric file key for each encryption. Writers do
   not enumerate environments for ordinary data publications.
2. **Access.** Encrypt one small keyring containing `K[1]` through `K[e]`
   to all approved environment recipients and the offline recovery recipient
   using a multi-recipient age file. The administrator signs a record binding
   the exact ciphertext of this ring and the corresponding encrypted directory.

The directory contains the public membership and writer verification keys.
The keyring contains the epoch secrets. Keeping these separate allows a new
reader to verify old directories with historical epoch keys without ever
being a recipient of an old keyring. It also avoids putting the next epoch's
secret in a file readable under the previous epoch.

### 3.3 Bootstrap

The operator supplies the administrator verification key and verifies its
fingerprint through an authenticated channel independent of the Git service.
An invitation binds the profile, random 128-bit channel ID, public outer
ref, outer object format, administrator fingerprint, intended recipient
fingerprint and a recent minimum checkpoint (§7). The operator also pins the
exact approved fetch and publication URL locally. A URL may differ across
hosts using different authenticated transports. The invitation carries no
decryption secret or automatic synchronization permission. Distribute it
privately because a full checkpoint includes an inner commit ID.

For a new channel, the creating controller generates and pins this binding
locally before the first publication. All other hosts require an authenticated
minimum checkpoint at or after their admission. A root or checkpoint supplied
only by the repository is insufficient, including on first use and after loss
of local state. A repository move requires independent operator verification
and fresh destination grants. Changing the signing root requires a new
channel and explicit re-enrollment in this draft.

### 3.4 Private controller evidence

The following exchanges take place outside Git. Their authenticated
contract is independent of the public record encoding. Use a protected
local registry or a mutually authenticated confidential exchange between
operator-approved peers. Verify the issuer against a separately provisioned
role binding. An encryption key by itself cannot authenticate the issuer.

Every exchange covers a version and purpose, issuer and intended verifier,
fresh 256-bit request nonce, channel, root fingerprint, destination binding,
operation ID, exact subject checkpoint or creation binding, issue time
and expiry. Authenticate the entire immutable message, including the
purpose-specific fields below. Retain the exact authenticated request bytes
and bind each response to their SHA-256 digest. Reject unknown versions,
ambiguous encodings, wrong purpose, stale requests and nonce reuse with
different bytes. Adapters must agree on one unambiguous representation and
authentication scheme before exchange. Failure to agree blocks the operation.

| Purpose | Issuer and required additional evidence |
| --- | --- |
| Invitation | Administrator after verification. Bind the approved recipient, role and minimum checkpoint under §3.3. |
| Independent comparison | Separately trusted observer answering a fresh challenge. Bind its retained floor, exact observed head, ancestry result, time and operation under §7.1. |
| Verification instruction | Administrator of the target channel. Bind the specific phase, designated verifier and expected result under §6.3 or §9.1. |
| Verification receipt | Named verifier. Bind the instruction digest, outcome, actual checkpoint and audit result. A repeated delivery carries the same recorded result. |
| Transfer closure | Responsible operator and independently authenticated evidence for all outstanding transfers under §7.3. |
| Migration order | Authorized source owner and target administrator. Bind both channels, the recovery mandate and ordered manifest under §9.1. |

Receipts can document past results after expiration. They confer no new
authority and cannot extend an instruction or a policy.

## 4. Outer wire format

### 4.1 Primitive encodings

This section fixes the proposed bytes so two implementations can test each
other. Cryptographic primitives come from existing formats.

- `H(x)` is SHA-256 over exact bytes, written as 64 lowercase hex characters.
  Object IDs use lowercase hex of the declared Git format, 40 for `sha1` or
  64 for `sha256`. The inner and outer formats are independent.
- Signatures use pure [Ed25519, RFC 8032 §5.1](https://www.rfc-editor.org/rfc/rfc8032#section-5.1),
  32-byte public keys and 64-byte signatures. Use the uncofactored equality
  `[S]B = R + [k]A` from [§5.1.7](https://www.rfc-editor.org/rfc/rfc8032#section-5.1.7).
  Require `0 <= S < L`, valid canonical curve encodings of A and R, and
  reject small-order public keys. Check public keys independently at trust
  admission, even if they have signed nothing yet. A provider unable to
  establish these properties returns a capability failure.
  Public signing keys in text are
  lowercase hex. Their fingerprints are `H(raw public key)`.
- Encrypted files use binary age v1 with the native hybrid
  `mlkem768x25519` recipient type for environments, recovery and epochs.
  This follows [age's guidance for long-lived files](https://github.com/FiloSottile/age#post-quantum-keys).
  Ed25519 signatures remain classical. There is no post-quantum authenticity
  claim. No armor, password, SSH, plugin or mixed modes. Recipient strings
  use canonical lowercase age encoding, secret identities the canonical
  uppercase encoding. An encryption fingerprint is `H(ASCII(recipient))`.
  Independently check every raw stanza, its canonical framing, type and
  total count. A successful decryption or a summary that omits unknown
  stanzas is insufficient. Check the entire authenticated
  stream, including its final chunk, before using any plaintext.
- All profile text below is ASCII with one space between tokens, one LF
  after each line including the last, no blank lines unless specified,
  no optional whitespace or extra fields. Unsigned decimal integers have
  no leading zeros except `0` and fit in 63 bits. Angle brackets denote
  substitutions. `-` denotes an expressly absent value. A literal first
  line separates each format from every other one.

### 4.2 One record per Git commit

The public ref is one exact `refs/heads/*`. Each commit contains **only
its own record**. Earlier payloads are reached through the single parent
chain. Genesis has no parent. Raw commit bytes have the following form,
omitting the parent line only at genesis.

```text
tree <outer-tree-oid>
parent <outer-parent-oid>
author Engram <transport@example.invalid> 946684800 +0000
committer Engram <transport@example.invalid> 946684800 +0000

Engram encrypted transport
```

Here `<transport@example.invalid>` is literal. Tree entries use canonical
Git ordering, mode `100644` for blobs and `40000` for subtrees. Exactly
three layouts are valid.

| Kind | Files in the tree |
| --- | --- |
| `authorize` | `record`, `signature` only |
| `policy` | `record`, `signature`, `access.age`, `keys.age` |
| `data` | `record`, `signature`, `parts/00000000` through `parts/NNNNNNNN` |

The `record` blob has the following exact order. The `file` line occurs
once per payload blob in ascending bytewise path order. Neither `record`
nor `signature` appears in that list.

```text
engram-encrypted-git/v1-draft.2
channel <32-hex>
ref <lowercase-hex-of-full-UTF-8-ref>
outer <sha1-or-sha256>
sequence <n>
parent <outer-parent-oid-or-dash>
previous <parent-record-id-or-dash>
kind <authorize-or-policy-or-data>
revision <r>
epoch <e>
policy <policy-record-id-or-dash>
target <policy-files-digest-or-dash>
deadline <unix-seconds-UTC-or-dash>
files <count>
file <path> <byte-length> <H(blob)>
```

`signature` is the raw signature of the entire `record` blob, including its
last LF. The **record ID** is `H(record || signature)` with byte concatenation.
A record authenticates its parent's Git ID and record ID. It never includes
its own Git ID. Sequence starts at 1 and increases by exactly one. Only the
first record has `-` for `parent` and `previous`. The `policy` link always
identifies the most recent policy **before** the record, or `-` before P1.
Verify the raw commit, exact file set, lengths, digests, linkage and signature.
No merge, extra header, symlink, executable or other ref participates.

### 4.3 Authorization and policy records

Only the pinned administrator signs `authorize` (A) and `policy` (P).
An A record commits to a particular proposed P without carrying a keyring.
The controller constructs both proposed ciphertexts locally from the same
reviewed decision. Set `target` to `H` of the concatenation of the exact
two ASCII lines below, including both final LFs. The activating P must carry
those same payload lines byte for byte. Superseded targets cannot activate.

```text
file access.age <byte-length> <H(access.age)>
file keys.age <byte-length> <H(keys.age)>
```

For a framing-only test use ASCII `abc` and `xyz` as the respective dummy
blobs, without LF. The expected target is
`8d1edccc50170f8792ad17a816f498642a8e20ea66e24cbe42ba0829d6cacfc7`.
Both blobs must fail actual encrypted-file validation.

A carries `files 0`, no file lines, and a finite `deadline` for starting
release. Both fields `target` and `deadline` are `-` in P and data records.
A carries the current revision and epoch, both zero before P1. It preserves
the active policy and inner tip. P binds its immediate A parent by both IDs,
matches its target and advances the revision by one. P1 sets epoch 1.
Later policies preserve the epoch or advance it by one under §6. Verify
the target against the signed file lines and the actual ciphertext blobs.

| Previous state | Permitted next record | Result |
| --- | --- | --- |
| Empty destination | A1 by explicit creation | Pending genesis, without keys or inner tip |
| A1 | P1 followed by the first full data record D1 in a single conditional branch update | Initial published history. A tip ending at P1 is invalid. |
| D or a later P | A or D | A freezes new data. D requires the current writer authorization. |
| Pending A after genesis | Matching P | Apply the signed change without changing the inner tip. |
| Pending A after genesis | Replacement A under §6.1 | Invalidate the earlier target. The eventual P requires a fresh epoch. |

Every P has exactly one immediately preceding A. No other transition is
valid. A history ending in A is a pending administrative state. It cannot
serve as a live decision base. An expired deadline never implicitly cancels
A. Check it at dispatch, since Git timestamps cannot establish the time of
a historical release. The activation and exposure rules are in §6.1.

`keys.age` encrypts this plaintext to one recipient per member plus exactly
one recovery recipient, with one stanza each. The `key` line occurs once
for every epoch from 1 to `e` in numeric order.

```text
engram-keyring/v1-draft.2
channel <32-hex>
revision <r>
epoch <e>
key <epoch-number> <age-secret-identity>
```

`access.age` encrypts this directory solely to `K[e]`. The last line occurs
`count` times, sorted by encryption fingerprint.

```text
engram-access/v1-draft.2
channel <32-hex>
revision <r>
epoch <e>
recipient <epoch-public-recipient>
expires <unix-seconds-UTC>
recovery <offline-public-recipient>
members <count>
member <public-recipient> <reader-or-writer> <writer-public-key-or-dash>
```

A reader has `-` for its writer key. A writer has exactly one such key.
Genesis includes a writer. Later policies may suspend all writers. Reject
duplicate recipients or writer keys, role/key mismatches and violations of
the cumulative key separation rules in §3.1. Every directory matches its
signed record. The signing controller and the verifier check these rules
for the whole channel, including policies predating the reader's enrollment.

The signing controller takes the recipient set exclusively from the
approved directory. It verifies the constructed files before signing.
A reader checks its own membership, the stanza counts and the signed
digests. Anonymous age stanzas cannot prove to a reader that every other
recipient is correct. The administrator and the enrollment software are
trusted for that mapping. No other writer can replace either ciphertext
while keeping a valid policy signature.

### 4.4 Data records

Revision and epoch equal the active policy's. The raw signature verifies
under exactly one writer key in that policy. Verify against the bounded
writer set before decrypting data. The writer encrypts one stream to the
single current epoch recipient. Its plaintext is the following header,
one blank line, then exactly the declared number of Git bundle bytes.

```text
engram-data/v1-draft.2
channel <32-hex>
policy <active-policy-record-id>
writer <signing-fingerprint>
operation <32-hex>
inner <sha1-or-sha256>
base <previous-inner-tip-or-dash>
tip <new-inner-tip>
bundle <byte-length> <H(bundle)>
```

All duplicated values agree with the signed context. The writer fingerprint
matches the verifying key. The 128-bit random operation ID identifies a
single publication attempt and is unique in the chain. Retain the exact
attempt across an uncertain result (§7.3).

Split the **ciphertext** into consecutive 32 MiB blobs with eight-digit
zero-padded decimal names starting at `00000000`. Only the last may be
shorter and it is nonempty. Reassemble in order and authenticate to EOF.
Parts are never independently decrypted, accepted or retried as new records.

The [Git bundle v3](https://git-scm.com/docs/gitformat-bundle) uses exactly
one `object-format` capability matching `inner`, one advertised ref
`refs/heads/engram` at `tip` and no other capability or ref.

- The first bundle carries the complete reachable closure from the single
  inner root to `tip`. It has no prerequisite and `base` is `-`.
- Each later bundle has the preceding data tip as its only prerequisite
  and `base`. The new tip strictly extends it in the same object format.
  A policy change alone never changes this base. The prerequisite comment
  has no meaning and stays inside the encryption boundary.
- The allowed new objects are exactly those reachable from `tip` minus
  those already reachable from `base`. Resolve [thin pack deltas](https://git-scm.com/docs/git-bundle)
  only against that validated base closure. Reject unrelated objects,
  missing dependencies, replacement objects, shallow ancestry, extra input
  and any reliance on a network object provider. Compare the reconstructed
  closure and raw identities, including against any local object with the
  same ID, before promotion.

The synthetic ref names a transport range. It never selects a checkout
branch on the receiver. Neither an unaccepted draft nor auxiliary refs,
stashes, reflogs, local credentials or dangling objects belong in a bundle.

### 4.5 Bounds and error handling

The draft admits at most 256 members, 4,096 epochs, a 1,024-byte public
ref, a 64 KiB record, a 4 KiB data header, 2 MiB per encrypted control
file and 32 parts per data record. This caps each encrypted data package,
including the initial full history, at 1 GiB. Subsequent records can grow
the total history beyond that size. MiB means 1,048,576 bytes. Check counters
and lengths before allocation, including sums and offsets. Genesis that
cannot fit fails preflight. Each package is indivisible.
[Root replacement](#91-replacing-the-root-after-the-history-grows) can
reissue an existing series of verified packages under a fresh channel.

Controllers also enforce explicit local limits on total fetch, decompressed
object sizes and count, CPU, time, disk and chain length. They stream into
private quarantine under those budgets. Exhaustion or an unsupported
profile is a capability failure. Malformed input, invalid trust and failed
authentication never yield partial success. An operator can provision more
capacity and retry a local budget failure. No failure selects an older
profile, shorter history or plaintext transport.

## 5. Receiving and verifying a branch

The order matters for a newly admitted environment. It can open the latest
ring even though its key was absent from earlier rings.

1. Resolve the protected destination and trust binding. Fetch the exact
   outer branch into isolation, with no checkout, hooks, external filters,
   extra refs or inner alternates. Bound all parsing. Stabilize the advertised
   tip and check ancestry against the independent checkpoint.
2. Walk the raw outer chain, check structure, counters, parent IDs, record
   IDs, file digests, authorization targets, state transitions and policy
   references. Verify **every administrator signature** with the pinned key
   before opening a ring. A data record remains untrusted pending its writer
   check. At A1 alone, record the verified pending head and stop. At a later
   pending A, verify the existing prefix and record a freeze under §7.1.
   Only administrative reconciliation may proceed at such a tip.
3. Decrypt the latest `keys.age` with the environment identity. Check channel,
   revision, epoch and the complete ordered key set. Open each historical
   `access.age` with its corresponding epoch key. Validate transitions and
   the current membership and expiry. Normal access requires the local
   recipient to appear in the latest member list. An explicit recovery
   session instead checks the designated recovery recipient. Historical
   access is checked as it was granted at the time. There is no need to
   decrypt old `keys.age` files.
4. For every data record, verify its signature under the policy active at
   that sequence. Open the complete ciphertext with that epoch's identity.
   Check the header, bundle, operation ID and continuity with the preceding
   data record. Import objects in private quarantine with no accepted ref.
5. Apply the [complete managed history audit](../spec/annex-git.md#3-accepted-history)
   to the reconstructed lineage, including root, all snapshots, every
   transition and raw projection. The authenticated outer chain cannot
   waive an inner finding. Reuse an audited prefix only under the Git
   annex's evidence rules. Historical hooks never run.
6. Recheck destination, remote tip, local state and checkpoint. Persist
   verified evidence durably before claiming observation. Require a live
   state under §7.1 for normal use. Observation alone
   leaves the accepted ref, index and working draft untouched. Integration
   uses [Git annex §7](../spec/annex-git.md#7-synchronizer-profile) and
   [Appendix B](../spec/annex-git.md#appendix-b--atomicity-and-recovery-profile-normative).
   Record completion separately after reconciliation.

A verifier cannot skip a policy or data record because a later tree looks
valid. A missing key, missing history, unknown profile, invalid signature,
expired current policy, indeterminate audit or changed destination blocks
live use. Discard untrusted staged results. Separately persist restrictive
evidence as soon as the pinned administrator signature, binding, links to
the retained floor and structural checks establish a new A or policy.
Keep that hold even if a later record, ring, writer signature or inner audit
fails. Evidence with an unverified intervening data segment can only stop
use pending investigation. Never promote it to a verified checkpoint,
inner tip, permission or successful observation. Reject unauthenticated
input without using it to replace a trusted floor.

A failed refresh never becomes
a successful answer from cache. A local maintenance read of previously
accepted bytes remains possible, clearly identified as local.

## 6. Access lifecycle

### 6.1 Request and approval

1. The new environment generates its encryption identity and, if requested,
   its separate writer key. It sends only the public keys, requested role
   and channel ID. The request can travel through a separate repository
   discussion or another channel. The encrypted branch has no request inbox.
2. An administrator independently verifies the intended operator and each
   supplied fingerprint. To prove possession, encrypt a fresh challenge
   with a single-use 256-bit nonce to the recipient. Bind it to the channel,
   current policy ID, role, applicable key fingerprints and a short deadline.
   The controller checks that context and returns a domain-separated digest
   of the complete challenge. A prospective writer also signs the response.
   Never offer an arbitrary decryption or signing service.
3. The administrator reviews the exact membership delta and **all past and
   current data** it discloses. Consume the proof, check the unchanged
   reviewed parent, open the ring, construct the new ciphertexts in private
   staging and perform the two phases below. Approval never runs in the
   background.
4. Send a private invitation only after verifying the activated policy and
   its new checkpoint. The recipient verifies the history per §5. Git
   access, hook trust and local synchronization permissions remain separate.

Every policy change follows this protocol, including creation, replacement
of recovery custody and renewal. The usual grant adds one authorization
and one policy record, with no rewritten history. Key distribution scales
with recipients and epochs. Auditing can still require the whole history.
Future-only sharing would require a separately scoped memory.

#### Phase 1. Confirm authorization

Pause participating writers and settle in-flight updates before changes
to decryption access. Journal the reviewed parent, exact target, recipients,
deadline and authorization scope. Publish only A by exact-parent conditional
update. Build the first transfer in an outer context that has **never
contained the proposed ciphertexts**, even as unreachable objects. Transfer
no proposed ring, directory or data. This includes genesis.

Read back the exact A at the requested destination, verify its parent and
signed target, and durably pin it as pending. Require the independent check
in §7.1 for key release. A timeout, mismatch, expired authority or rejection
prevents release. If a race precedes acceptance, review the new state from
scratch. After an uncertain attempt reconcile A first. A key found in Git
cannot trigger either phase.

#### Phase 2. Release and confirm the policy

Recheck the exact pending A, recipient set, proof receipt where required,
target, deadline, binding, unexpired proposed policy and authority to release.

1. Before handing any artifact to transport, durably mark the intended
   recipients and epochs **possibly exposed**. Stop on persistence failure.
2. Sign and conditionally publish only the matching P against A. At genesis
   include D1 in the same ref update. Treat material leaving the trusted
   controller as delivered for confidentiality purposes, including a handoff
   to an untrusted staging area. A [Git receiver](https://git-scm.com/docs/gitprotocol-pack)
   can receive objects before validating a ref update.
3. Verify inclusion and the complete result under §§5 and 7.3. Record
   confirmation independently of exposure. A missing invitation, rejected
   update or lost response cannot undo exposure. Hold the writer pause
   through reconciliation. An authorized recipient must verify the new
   ring before the controller resumes a change of custody (§6.3).

#### Abandonment and supersession

If A was never accepted and no key material left custody, no grant took
effect. Once A is pending, it cannot be removed by rewinding the branch.
When the outcome is uncertain, block new publications until an independent
comparison resolves the authoritative line and all outstanding transfers.
Keep the exposure record across crashes, rejection and abandonment.

- If P is present, complete verification or revoke by a new A and P.
- If the established branch still ends at A and release is abandoned, the
  administrator may supersede it with a new A after independent review.
  Apply the transfer closure test in §7.3 first. Compare against **every**
  target in the pending run of A records. Reject any repeat, including
  nonadjacent reuse. Each successor invalidates all earlier targets. The
  final P advances exactly one epoch from the last accepted policy even
  if the membership stays unchanged. Until P verifies, data stays frozen.
  Exclude abandoned applicants and retire every possibly released new
  key by its role, canonical public fingerprint and proposed epoch number.
  Multiple candidates for the same future epoch can have different keys.
  Generate an independent replacement distinct from all of them. Preserve
  the accepted historical keys needed to read the old data.
- If genesis stalls at A1, abandon that destination and its keys. Start
  with a fresh channel, endpoint and fresh material after resolving the
  outcome. If an initial ring and data could have escaped, account for the
  historical disclosure even without an accepted initial tip.

The public chain proves target uniqueness and the accepted epoch change.
The controller's protected record supplies evidence of abandoned keys
absent from Git. Lost evidence invokes §7.1. Never resume under a key
potentially disclosed to an excluded recipient.
Rotation protects future data only. If old writers cannot be quiesced or
competing views cannot be reconciled, keep publication blocked (§7.1).

#### Proof of possession

The proof uses the text rules in §4.1. Encrypt this exact challenge to the
requested recipient. It is valid once, for at most 600 seconds. The
administrator retains a pending local copy until use or expiry.

```text
engram-enrollment/v1-draft.2
channel <32-hex>
policy <active-policy-record-id-or-dash>
role <reader-or-writer-or-recovery>
recipient <encryption-fingerprint>
writer <signing-fingerprint-or-dash>
expires <unix-seconds-UTC>
nonce <64-random-hex>
```

Use `-` for the policy only before genesis and for the writer fingerprint
of a reader or custodian. Check possession for each new recipient, including
the offline custodian, and each new writer key. The applicant checks the
request against its own pending enrollment.
The response is the ASCII line `engram-proof/v1-draft.2 <H(challenge)>`
with final LF. For writers, append a raw Ed25519 signature over that line.
The administrator reconstructs the expected line from the pending challenge,
verifies any required signature and consumes the nonce atomically. Reject
unexpected fields or bytes. Proof establishes possession only. Independent
verification still binds the key to its intended operator.

### 6.2 Changes and revocation

| Policy change | Epoch | Consequence |
| --- | --- | --- |
| Add a reader or writer | Same | Rewrap the historical ring for the new set. |
| Promote a reader, demote a writer or replace only a writer signing key | Same | Apply the new writer set to subsequent records. Previous signatures remain verifiable. |
| Renew expiry without changing membership | Same | Publish a freshly signed revision. Prior guarded decisions expire with their exact base. |
| Remove or replace any decryption recipient, including recovery | Next | Generate a fresh epoch and wrap the complete ring only for the remaining approved set. |
| Rotate proactively | Next | Retain approved members and begin new data encryption with fresh material. |

For a lost environment, remove its signing authority and its decryption
recipient together. Remove provider permissions and automatic grants too.
Compare set differences including the custodian. Removal of **any** decryption
recipient requires a new epoch, regardless of the resulting member count.
Rotation under §6.1 also takes precedence over same-epoch changes. Every
later data record uses the then-current epoch. An old writer cannot extend
the new chain under an obsolete policy.

A strict cutover pauses writers, accounts for outstanding uploads and
disables stale credentials before rotation. Resume only after fresh
verification of the new checkpoint. A conditional ref update protects the
accepted branch. Bytes from an upload already in flight, including a rejected
update, may have reached the service under the old key. A malicious service
can also hide a newer policy from a disconnected writer. Deployments that
need stronger freshness require an independent current checkpoint before
upload. Git alone cannot guarantee instantaneous global revocation.

### 6.3 Recovery and compromise

Keep the recovery identity offline and the administrator signing backup
under separate custody. Test both on synthetic data before onboarding. Use
the following restricted procedure when ordinary access is unavailable,
the policy has expired or all existing recipients will be replaced.

1. **Freeze and anchor.** Suspend normal publication and automatic grants.
   Require a trusted administrator and an independent exact checkpoint
   under §7.1. Identify unresolved transfers and reconcile them before
   proposing a replacement. Preserve a verified offline copy of the old
   chain, ring and a working means of opening it under separate custody.
2. **Inspect only.** An explicitly authorized, isolated recovery session
   can fetch that exact lineage, open the last ring with an existing
   recipient or the designated custodian, and run §5. It may bypass only
   the current expiry check for this audit. Preserve all signature, role,
   checkpoint, historical and raw validation checks. It cannot grant live
   status, run hooks, export plaintext, publish data or enable ordinary sync.
3. **Prepare the handover.** After a successful audit the administrator
   may authorize just one renewal or replacement with a future expiry
   against that exact state. This is the only publication exception for an
   expired policy. Prove possession of new keys and rotate after any loss
   or removal. Use both phases of §6.1. Select a verifier who can open the
   new ring. For complete replacement this can be the incoming custodian.
4. **Read back independently.** Before release, give that verifier a private,
   authenticated, single-use verification instruction binding its identity,
   the channel, pinned root, endpoint, exact A, expected P and resulting
   outer tip, previous audited inner tip and deadline. It contains no ring
   or epoch secret. It permits read-back of that candidate only, without
   requiring an ordinary invitation or granting membership by itself.
   The verifier checks the accepted bytes, opens the new ring with its own
   identity, checks the complete history against the old verified tip and
   confirms the exact new checkpoint through the authenticated channel.
   The former recipient need never open the new ring.
5. **Resume or stop.** Record the verifier's receipt and new protected floor
   before issuing ordinary invitations or releasing the freeze. Lost
   acknowledgments use §7.3. Reissue an expired verification instruction
   only after independent reconciliation. If no eligible verifier can
   confirm the result, preserve the old backup and exposure state and
   remain blocked. Never discard the last recoverable copy.

For a new channel the creating administrator uses the same restricted
verification mechanism against the reviewed initial inner tip and the
expected P1/D1 pair. There is no old policy to renew. A migration requires
another, independently scoped instruction for the final state (§9.1).

#### Lost verification response

Reserve the instruction ID and digest durably before verification. Commit
its consumption and the authenticated receipt together before sending the
response. A duplicate request for those exact bytes retrieves the same
receipt, including after both controllers restart. It cannot run another
handover or create a new authorization. The recipient of the receipt
persists its acceptance once and rejects conflicting results for the same
instruction. A reserved instruction without a recoverable result remains
unresolved. Independently reconcile it, invalidate the old instruction and
obtain explicit authority for any replacement with a fresh nonce.

If the new policy expires before reconciliation completes, keep the
receipt as historical evidence only. Resolve dispatch and exposure first,
then use the restricted audit and renewal procedure with the holder of
the new ring. Require a new verified, unexpired policy before resuming.
If verification is impossible, retain the freeze, exposure and last
recoverable copy. The presence of P cannot complete a handover by itself.

#### Loss of authority or decryption material

- If all identities capable of opening any usable copy of an epoch secret
  are lost, its ciphertext cannot be recovered. An intact plaintext clone
  may seed a separately verified new channel. It cannot prove the contents
  of missing remote revisions.
- If the administrator signing key is lost without backup, existing copies
  can still be read with their decryption material. Policy changes require
  a new channel under §9.1. On suspected compromise, freeze publication,
  independently select a trusted checkpoint, audit the recovered history, replace
  compromised identities and establish a new channel and signing root.
  A root proposed by the old branch is insufficient.

## 7. Synchronization and evidence

### 7.1 Freshness and rollback

Keep a monotonic history of the latest verified state per trust binding,
separate from both Git repositories and the advisory observation cache.
A checkpoint includes channel, outer ref and format, root fingerprint,
sequence, outer commit and record IDs, active policy ID, revision, epoch,
inner format and inner tip. Bind it locally to the approved endpoint. Track
observation time and completed integration separately.

Persist the last verified checkpoint, any later pending A, denial markers,
trusted time floor, retirement and exposure state, protected decisions and
unresolved intents together or through a recoverable journal. A pending A
also pins its exact target and deadline. At A1 the active policy and inner
tip are absent. A pending or denied head never becomes an eligible live
base. Serialize updates across concurrent users of the same binding.

- **Continuity.** Ordinary reads and writes accept only equality or a
  fully verified extension through every retained floor. Reject lower
  sequences, incompatible ancestry at any height, changed bindings and
  disappearance of an established branch. Report the exact observed view
  and time. A successful refresh proves continuity relative to that host.
- **Independent comparison.** Require this for releasing a keyring,
  superseding an authorization, reinstatement, recovery, sensitive
  revocation, migration and any decision marked high impact by the host.
  Obtain a fresh authenticated checkpoint from a separately protected
  operator record or trusted controller outside the affected restore and
  Git trust domains. Bind evidence to this operation, destination and
  expected head with a nonce and deadline. The independent party checks
  its own retained floor and confirms the same head. At A1 it verifies
  the independently approved creation binding and exact A1. Git's response
  alone, another URL to the same service or a restored local copy cannot
  supply this assurance. No permanent coordinator is required.

Compare **ancestry**, never just sequence numbers. On compatible but unequal
views, verify the extension and obtain matching fresh evidence for the
intended operation. On conflicting lines, freeze publication, retain both
checkpoints and require independent resolution. No automated replay or
choice of the longest branch resolves such a conflict. Report which check
succeeded. Even agreement between two observers cannot prove freshness
against all hidden views. Never downgrade a required comparison.

#### Restored or denied state

Protection depends on retaining the latest trusted state. Compare an
external monotonic generation or separately protected receipt covering the
whole controller state when available. A missing, older or inconsistent
generation, lost storage, reinstall or known restore blocks live operations.
A coherent rollback of everything including the clock and denial markers
can be undetectable on a host without an external anchor. Such platforms
must disclose the limitation and make disabling live use and automatic
grants the first step of their restore procedure.

Restoring trust has two independent requirements.

1. Authenticate the remote line against a separately retained checkpoint
   and verify all missing history. Invalidate restored permission grants.
2. Recover the local obligations for this binding from a protected journal
   outside the restored failure domain, or independently reconcile each
   obligation using authenticated receipts. Cover in-flight releases and
   exposure, retired keys, consumed proofs, guard reservations and held
   ranges, freezes, denials, revoked grants and pending handovers. Require
   continuity through the latest generation. An external counter or digest
   alone can reveal missing state but cannot reconstruct those obligations.

Equal remote tips cannot discharge either a lost local intent or a guard.
If completeness cannot be proved, preserve the applicable block. Consider
unaccounted releases possibly exposed, invalidate outstanding challenges
and permissions, and quarantine uncertain local work from publication and
replay. If the affected range cannot be bounded, hold the entire binding.
A new checkout cannot clear a hold by copying that work. Only after explicit
reconciliation and durable installation of the recovered state can the host
authorize affected operations again. A platform without automatic rollback
detection offers a controlled administrative restore only.

Record a newer, correctly linked, administrator-signed policy even when
the environment cannot open its ring. This is a separate denial marker.
Block older policies for live use. Clear it only after verifying that
policy or a successor with eligible credentials, or through independent
recovery.

A live policy expires when trusted host time reaches its signed expiry.
A missing reliable clock or detected clock regression blocks live use.
Expiry does not invalidate historical signatures retrospectively. The
administrator may inspect and renew an expired policy only under §6.3.
Offline local reading and explicit recovery are distinct from a successful
refresh. As with the
[rollback and freeze checks in TUF](https://theupdateframework.github.io/specification/latest/),
an old but unexpired view can still hide updates the host has never seen.
This profile establishes no independent trusted time of publication.

### 7.2 Publishing data

1. Check local authority, the exact encrypted destination and operation
   lock. Stop for active or interrupted replay, pending pull transition,
   recovery journal, pending authorization, unresolved publication, lost
   trust or a guard covering the outgoing range that the caller did not
   supply. For a guarded request, establish or verify the durable hold
   under §7.4 before step 2. Local acceptance has no network dependency.
2. Observe and validate the outer branch under §5. Verify the current
   role and key. For an ordinary synchronizing operation, integrate or
   replay divergence under [Git annex §7.2](../spec/annex-git.md#72-divergent-replay)
   before publication. A send-only operation stops on divergence. A
   guarded decision instead follows §7.4.
3. Audit the entire outgoing inner history. If the inner tips are equal,
   there is no data record. A policy-only advance still changes the
   checkpoint and can invalidate access. Otherwise check strict descent,
   package the exact range, encrypt, sign and verify the assembled result
   locally. Persist an intent naming the expected parent and proposed child.
4. Immediately before transfer, recheck local state, credentials, policy
   validity, binding and the observed outer tip. Publish exactly one
   direct child by [conditional ref update](https://git-scm.com/docs/git-push)
   against that exact outer ID. Never reset, force through a mismatch,
   mirror, create another ref or send inner objects. Only explicit creation
   publishes A1 against absence in a verified empty repository. Only the
   matching P1/D1 pair may then advance that exact A1 in one update.
5. Read back and verify the accepted line and receipt. Confirm only an
   exact match or verified inclusion. An ordinary race requires a new
   observation and fresh authorization checks. Bound retries, rebuild for
   the new parent and epoch, and never retry a revoked or guarded operation
   as an ordinary publication.

Authorization and policy publications use the same isolation, durable intent,
exact-parent condition and reconciliation with the additional checks in §6.1.
Only D records advance the inner tip. A writer cannot convert a data
operation into a policy change.

### 7.3 Interrupted publication

Write the protected intent before dispatch and preserve it across crashes.
Refuse transfer if the controller cannot persist and verify every field.

| Field group | Required evidence |
| --- | --- |
| Identity | Local attempt ID, channel, pinned binding, candidate IDs, expected parent checkpoint or explicit genesis absence, local branch and audited inner range |
| Authority | Mode (ordinary, guarded, authorization, release, recovery or migration), original permission and limits, required freshness check, expiry and relevant keys |
| Preconditions | Exact guarded base or explicit absence, policy ID and epoch, expected head and signed target, operation ID for data, migration step if applicable |
| Disposition | Dispatch phase, exposure by recipient, epoch number and key fingerprint, inclusion evidence, independent confirmations required and still outstanding |

Mode and preconditions are immutable. Distinguish progress of the ref update
from possible delivery of sensitive bytes. Write the exposure marker before
the transfer boundary. Keep prepared material private and record only
references to protected artifacts. Never put secrets in a receipt.

| Evidence after interruption | Permitted action |
| --- | --- |
| Exact candidate included in the audited line | Confirm once after all required verification, including handover if applicable. Retain exposure history. |
| Controller proves no dispatch occurred | Close the attempt without claiming publication. Recheck the original authority for any new action. |
| Verified competing child of the exact parent | The candidate lost on that line. Only ordinary data may start another bounded attempt. For policy material apply §6.1. |
| Parent unchanged after possible dispatch, contradictory evidence, missing permissions or duplicate operation ID with different content | Keep the attempt unresolved. Permit authorized observation only. |

An unchanged ref, timeout, provider rejection or missing receipt alone cannot
establish non-delivery. After possible dispatch require verified inclusion
or independent reconciliation of the authoritative line and closure of
outstanding transfers before resolving uncertainty. A competing child
establishes exclusion only on its own line. Conflicting views require §7.1.
If the outcome cannot be established, remain blocked. Never automatically
resend a guarded decision, authorization or release. A new administrative
attempt requires explicit review under §6.1.

#### Transfer closure before supersession

Require a private reconciliation receipt for each unresolved attempt.
Bind the attempt, A and intended P IDs, transfer handles, operator, time,
original scope, independent comparison result and dispositions of all
writers. Fence all dispatchers and retries for that attempt. Require durable
evidence of no handoff, or authenticated terminal results accounting for
every handoff plus an independently confirmed authoritative line after
the last terminal result. Where terminal results are unavailable, an
independently verified barrier that prevents **every** outstanding update
from subsequently taking effect is required. Local process exit, elapsed
time or two observers still seeing A do not establish that barrier.

A confirmed P follows the inclusion path. Only an explicit administrator
decision against the reconciled, still-pending A may start supersession
under §6.1. Closure never clears exposure. With no trustworthy closure
evidence keep this channel frozen. Recovery to a separate destination
requires the independent procedure under §9.1.

Recovery may inspect local state without networking. A remote observation
requires separate permission. Never repeat local acceptance or external
routine effects.

### 7.4 Shared decisions

A protected decision uses a verified inner read at one precise outer
checkpoint. Its opaque precondition binds the profile, approved destination,
channel, administrator root, outer and inner formats and tips, record and
policy IDs, revision, epoch and required freshness level. It carries no
authority. In a protected workflow, durably reserve the binding, branch,
accepted base and decision ID **before** local acceptance can expose a
candidate to ordinary or automatic publication. Under the operation lock,
bind the held range to the actual accepted tip before releasing the lock.
A crash between reservation and binding holds the whole uncertain range.
Keep this local step network-silent.

For a one-shot guard on previously accepted work, acquire the operation
lock and check for earlier attempts. If any remain unresolved, stop before
network access and require separate reconciliation. A new guard cannot
protect a transfer already in progress. Under the same lock validate the
local binding and durably bind the decision ID, expected base, branch and
exact accepted range through the captured tip **before the first network
operation**, including observation of the remote. If persistence fails,
do not contact the remote. The hold survives interruption and precondition
failure, even when no publication intent has been written yet. A new A or
policy invalidates the decision even when the Markdown is identical.

Check holds before computing or applying any [divergent replay](../spec/annex-git.md#72-divergent-replay),
including pull, sync, continuation and automatic paths. Refuse an operation
that would reconstruct, drop, skip as already satisfied or otherwise
transform held commits. A replay can change identity and ancestry. Do not
try to rediscover protection by comparing new commit IDs. Reconcile the
old intent first and require a new explicit decision before authorizing
a transformation. Preserve the hold through recovery or abort.

Compare the binding before network access and the exact observed base before
publication and at the conditional update. A mismatch stops the decision
without pull, replay, retry or a new publication. A fresh observation may
advance local evidence. It never substitutes a new decision. An ordinary
sync permission cannot override the guard. Block ordinary and automatic
publication of that range or its descendants across restart, including
after a failed precondition. Release the hold only on verified inclusion
or an explicit new decision after reconciling the old attempt and reviewing
fresh evidence. An explicit snapshot export creates plaintext on the
destination host.

## 8. Worked history

North and South are environments. R is the offline recovery recipient.
The administrator signs A and P records. North signs the D records.

| Sequence | Signed action | Who can open the active ring | Inner tip |
| --- | --- | --- | --- |
| 1 · A1 | Authorize genesis with North as writer | Nobody | Pending |
| 2 · P1 | Establish epoch 1 in the same ref update as D1 | North, R | Pending |
| 3 · D1 | Publish all history through I5 | North, R | I5 |
| 4 · A2 | Authorize adding South. No ring is transferred. | North, R | I5, frozen |
| 5 · P2 | Admit South as reader under epoch 1 | North, South, R | I5 |
| 6 · D2 | Publish I6 under epoch 1 | North, South, R | I6 |
| 7 · A3 | Authorize removal of South | North, South, R | I6, frozen |
| 8 · P3 | Remove South and rotate to epoch 2 | North, R | I6 |
| 9 · D3 | Publish I7 under epoch 2 | North, R | I7 |

At sequence 5, South opens P2 and uses its epoch 1 key to verify P1 and
read D1. No previous data record changes. A decision from sequence 3 became
stale at sequence 4 even though the inner tip stayed at I5. At sequence 8,
South may retain I6 and epoch 1. That material cannot open D3. A later
admission wraps epochs 1 and 2, making I0 through I7 available to the new
member.

**Failure variant.** If A2 loses a race, South receives no ring. If A2
succeeds but P2 leaves custody and loses its acknowledgment, the latest
confirmed ring can still name only North and R while South may know epoch 1.
No D2 may follow A2. Reconcile P2, then either verify the intended grant or
complete a replacement authorization and rotation before resuming.

If a Git collaborator adds a public key to a new file, the outer tree is
invalid. Replacing `keys.age` also changes its signed digest. Inventing a
parallel root conflicts with the trusted invitation. None of these actions
changes the recipients used by North.

## 9. Adoption and compatibility

Existing plaintext stores and their wire behavior stay unchanged. Encryption
is a deliberate channel creation and migration, never a property inferred
from store content, a failed fetch or a remote setting. An encrypted binding
rejects ordinary transport, even with an explicit destination. Unrecognized
clients cannot recover the inner history by cloning the outer tree. A host
with direct access to local bytes can still publish them outside this
protocol. Restrict its egress and Git credentials accordingly.

Cut over to a fresh, empty repository after verifying an exact encrypted
round trip and independent recovery. Retire the old endpoint, grants,
automation and credentials. Do not mix the two histories, dual-publish or
fall back after a failure. Encrypting a new copy cannot remove past plaintext
from [existing clones, forks or service caches](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository).
Treat prior exposure and credential rotation as a separate incident decision.

### 9.1 Replacing the root after the history grows

The 1 GiB bound applies to each encrypted package. A channel can outgrow a
single full bundle. Preserve a replacement route by retaining the verified
original bundle boundaries and bytes in the authenticated chain or a
complete protected backup. Check that the chain is recoverable before
retiring any copy. Do not rely on reconstructing the same pack by running
a new compression pass.

#### Source authority

Normal migration needs the source owner's explicit authority, a legitimate
decryption holder and a separately pinned destination administrator.
When the source policy is expired or its signing authority is lost or
suspect, use an independently established recovery mandate from the source
owner outside the affected administration and restore domains. Verify the
mandate and last trusted checkpoint independently. Neither repository write
access, the new administrator nor possession of a ring can authorize that
exception alone. Without credible ownership evidence or decryption access,
stop with the source preserved.

The mandate permits only a restricted audit of the selected source prefix
and sealed transfer of its verified ranges to the named new channel.
It can waive current source expiry for that purpose. Keep all historical
checks. It permits no general plaintext export, source update or revival
of previous permissions. Account for uncertain later work and any release
exposure separately. No outstanding transfer can be carried into the new
destination. The old channel stays frozen even if its own closure cannot
be established. The destination uses fresh, independent authority.

#### Ordered transfer and cutover

1. Freeze writers and select an independently verified final source
   checkpoint. On compromise, use the last independently trusted lineage
   and account for any excluded work. Require the complete audited chain
   and a means of opening every data record. Record a private ordered
   manifest of the source checkpoint, inner format, bases, tips, exact
   bundle lengths and digests, ending at the agreed inner tip. Include
   a monotonically numbered entry per original record of data, its source
   record ID, the total range count and both channel bindings. Validate
   adjacency and authenticate the exact ordered manifest bytes under §3.4.
   Retain their digest on both sides.
2. Preflight replacement under a new administrator, channel, destination
   and independent keys. Take D1's **original full bundle** and every
   subsequent **original incremental bundle** in order. Preserve only the
   verified inner bytes. Replace the channel, policy, writer, operation ID,
   signatures and encryption for each record. These header substitutions
   have fixed widths. The single native age recipient and unchanged
   plaintext length preserve each package's size under this profile.
   Check actual output lengths, service budgets and all object closures
   before cutover. No previously exposed epoch key enters the new ring.
3. Establish A1 then P1/D1 on the empty destination with a minimal trusted
   migration roster. Verify that pair with an initial-only instruction
   binding the first range and its tip. Its receipt permits continuation
   of this migration only. Append the remaining data records under
   the new policy using exact-parent updates and durable per-range intents.
   Keep the source frozen and authoritative. Keep the destination isolated,
   with ordinary invitations, writes and automatic grants disabled. On a
   lost response verify the last included range under §7.3 before resuming.
4. Issue a distinct final verification instruction with a new nonce binding
   the source checkpoint, complete manifest digest and count, expected
   destination checkpoint and final inner tip. Require a final receipt
   with the same scope even for a single range. An independent authorized
   verifier reconstructs the destination from scratch. Compare every range
   and digest with the protected manifest, every reachable inner object,
   the final inner tip and the complete audit.
   Only after durable confirmation of the complete result and a fresh
   independent comparison may operators switch authority, issue invitations
   pinned at or above the **final** checkpoint, and retire the old endpoint.
   Partial prefixes never qualify for cutover. On failure keep both copies
   and the freeze.

Use this route before member, epoch or control-file limits could prevent a
required rotation. If no valid rotation fits, keep writes frozen and move
to a new channel. Actual loss of source objects, keys or sufficient service
capacity can still prevent recovery. Report that condition explicitly.
An initial plaintext import without an existing verified range manifest
still requires a full first package that fits. Never truncate history.

The [delivery plan](encrypted-transport-implementation-plan.md) defines the
interoperability, operational and security evidence needed before this draft
can be considered for adoption.
