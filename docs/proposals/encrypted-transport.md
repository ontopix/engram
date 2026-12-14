# Encrypted transport for a shared Engram memory

| | |
| --- | --- |
| Status | Proposed specification for review. Unimplemented. |
| Revision | 2026-12-14 |
| Profile | `engram-encrypted-git/v1-draft.1` |
| Baseline | [Git-managed stores v1](../spec/annex-git.md) and Engram 1.0.0-rc.12 |
| Delivery | [Implementation plan, tests and rollout](encrypted-transport-implementation-plan.md) |

This document defines a candidate **optional transport**. Its validity rules
apply only to the proposed profile. It has no normative effect on the current
standard, Agent Protocol or [reference CLI](../cli/README.md). Draft encodings
are for synthetic interoperability tests pending security review.

For an example, see [admitting and later revoking B](#8-worked-history).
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
Environment A                 Shared Git service               Environment B
readable managed Git          dedicated outer repository       readable managed Git
      I0 → I1                  P1 → D1 → P2 → D2                    I0 → I1
          └── audit, encrypt, sign ──┘  └── verify, decrypt, audit ───┘

P1 establishes access. D1 carries I0. P2 admits B. D2 carries I0..I1.
B can reconstruct I0 from the original D1. P2 contains no memory bundle.
```

The **inner tip** is the last audited managed commit represented by a data
record. The **outer tip** identifies the latest transport record, including
an access-only change. Local acceptance can be ahead of publication. A claim
about shared memory identifies both tips and the active access policy.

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
recipient count. Use neutral repository and branch names. Authorized readers
also see the historical membership directory. Data sent to a model, local
search indexes, screenshots, logs, swap and backups are outside this profile.

The service can withhold or delete objects and block publication. A valid
signature proves approval by a key. The truth of a note, the identity of
an inner commit author and global freshness each require separate evidence.
A compromised controller or a malicious key holder can disclose what it
can read. No policy can recall copies already made.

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

## 4. Outer wire format

### 4.1 Primitive encodings

This section fixes the proposed bytes so two implementations can test each
other. Cryptographic primitives come from existing formats.

- `H(x)` is SHA-256 over exact bytes, written as 64 lowercase hex characters.
  Object IDs use lowercase hex of the declared Git format, 40 for `sha1` or
  64 for `sha256`. The inner and outer formats are independent.
- Signatures use pure [Ed25519, RFC 8032 §5.1](https://www.rfc-editor.org/rfc/rfc8032#section-5.1),
  32-byte public keys and 64-byte signatures. Reject invalid or noncanonical
  encodings and small-order public keys. Public signing keys in text are
  lowercase hex. Their fingerprints are `H(raw public key)`.
- Encrypted files use binary age v1 with the native hybrid
  `mlkem768x25519` recipient type for environments, recovery and epochs.
  This follows [age's guidance for long-lived files](https://github.com/FiloSottile/age#post-quantum-keys).
  Ed25519 signatures remain classical. There is no post-quantum authenticity
  claim. No armor, password, SSH, plugin or mixed modes. Recipient strings
  use canonical lowercase age encoding, secret identities the canonical
  uppercase encoding. An encryption fingerprint is `H(ASCII(recipient))`.
  Reject unexpected stanza types and counts. Check the entire authenticated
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
two layouts are valid.

| Kind | Files in the tree |
| --- | --- |
| `policy` | `record`, `signature`, `access.age`, `keys.age` |
| `data` | `record`, `signature`, `parts/00000000` through `parts/NNNNNNNN` |

The `record` blob has the following exact order. The `file` line occurs
once per payload blob in ascending bytewise path order. Neither `record`
nor `signature` appears in that list.

```text
engram-encrypted-git/v1-draft.1
channel <32-hex>
ref <lowercase-hex-of-full-UTF-8-ref>
outer <sha1-or-sha256>
sequence <n>
parent <outer-parent-oid-or-dash>
previous <parent-record-id-or-dash>
kind <policy-or-data>
revision <r>
epoch <e>
policy <policy-record-id-or-dash>
files <count>
file <path> <byte-length> <H(blob)>
```

`signature` is the raw signature of the entire `record` blob, including its
last LF. The **record ID** is `H(record || signature)` with byte concatenation.
A record authenticates its parent's Git ID and record ID. It never includes
its own Git ID. A policy record references the preceding policy ID. A data
record references the active policy ID. Only genesis uses `-` for the three
absent links. Verify the raw outer commit, exact file set, lengths, digests,
linkage and signature. A Git object ID alone is insufficient.

The sequence starts at 1 and increments by one on every record. Genesis is
policy revision 1, epoch 1. Its immediate child is a full data record. Both
are published together in one conditional ref creation. A policy-only
genesis is not a usable branch. Later records follow §§4.3–4.4. No merge,
supplemental file, extra header, symlink, executable, tag or hidden ref
participates in the protocol.

### 4.3 Policy records

Only the pinned administrator signs a policy. Revision advances by exactly
one. Epoch stays fixed or increases by one under §6. The administrator
constructs both ciphertexts from the same reviewed membership decision.

`keys.age` encrypts this plaintext to one recipient per member plus exactly
one recovery recipient, with one stanza each. The `key` line occurs once
for every epoch from 1 to `e` in numeric order.

```text
engram-keyring/v1-draft.1
channel <32-hex>
revision <r>
epoch <e>
key <epoch-number> <age-secret-identity>
```

`access.age` encrypts this directory solely to `K[e]`. The last line occurs
`count` times, sorted by encryption fingerprint.

```text
engram-access/v1-draft.1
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
duplicate recipients or writer keys, role/key mismatches, reuse of the
administrator key for writing and reuse of a recovery or epoch identity
as a member. Every directory matches its signed record. Derive and compare
the public recipient for every epoch against the directory that introduced
it. A repeated epoch keeps that recipient. A new epoch uses an independent
key that has never been used in this channel.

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
engram-data/v1-draft.1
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
cannot fit fails preflight. The draft does not split a single publication
across independently accepted remote updates.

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
   IDs, file digests and policy references. Verify **every administrator
   signature** with the pinned key before opening the latest ring. A data
   record remains untrusted pending its writer check.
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
   verified evidence durably before claiming observation. Observation alone
   leaves the accepted ref, index and working draft untouched. Integration
   uses [Git annex §7](../spec/annex-git.md#7-synchronizer-profile) and
   [Appendix B](../spec/annex-git.md#appendix-b--atomicity-and-recovery-profile-normative).
   Record completion separately after reconciliation.

A verifier cannot skip a policy or data record because a later tree looks
valid. A missing key, missing history, unknown profile, invalid signature,
expired current policy, indeterminate audit or changed destination blocks
live use. Discard untrusted staged results. A failed refresh never becomes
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
   current policy ID, role, both key fingerprints and a short deadline.
   The controller checks that context and returns a domain-separated digest
   of the complete challenge. A prospective writer also signs the response.
   Never offer an arbitrary decryption or signing service.
3. The administrator reviews the exact membership delta and the grant of
   **all past and current data**. Check proof, expiry and the unchanged
   reviewed parent. Open the existing ring, add the approved recipient,
   regenerate the two policy files and sign the next policy record.
   Conditionally append that record only. If the branch moved, review
   again against the new state. No background job approves requests.
4. After read-back verification, supply the invitation with the new
   checkpoint. The recipient verifies the history per §5. Git access,
   hook trust and local automatic publication permissions remain separate.

Reading a newly discovered key from Git during synchronization is never an
approval step. A grant adds one small policy commit. Key distribution scales
with recipients and epochs. Auditing the branch can still require reading
the entire history. The first clone downloads, decrypts and audits that
history. A grant limited to future information
would require a separately scoped memory with a reviewed new root.

The proof uses the text rules in §4.1. Encrypt this exact challenge to the
requested recipient. It is valid once, for at most 600 seconds. The
administrator retains a pending local copy until use or expiry.

```text
engram-enrollment/v1-draft.1
channel <32-hex>
policy <active-policy-record-id>
role <reader-or-writer>
recipient <encryption-fingerprint>
writer <signing-fingerprint-or-dash>
expires <unix-seconds-UTC>
nonce <64-random-hex>
```

The applicant checks the request against its own pending enrollment.
The response is the ASCII line `engram-proof/v1-draft.1 <H(challenge)>`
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
Any net removal of a decryption recipient requires an epoch change, even
when another recipient is added in the same update. Every later accepted
data record uses the new epoch. An old writer cannot extend the new chain
under an obsolete policy.

A strict cutover pauses writers, accounts for outstanding uploads and
disables stale credentials before rotation. Resume only after fresh
verification of the new checkpoint. A conditional ref update protects the
accepted branch. Bytes from an upload already in flight, including a rejected
update, may have reached the service under the old key. A malicious service
can also hide a newer policy from a disconnected writer. Deployments that
need stronger freshness require an independent current checkpoint before
upload. Git alone cannot guarantee instantaneous global revocation.

### 6.3 Recovery and compromise

- Keep the recovery identity offline and the administrator signing backup
  under separate custody. Test both on synthetic data before onboarding.
  Recovery opens the existing ring on an isolated host, verifies the full
  chain, then uses administrator approval to enroll a replacement. Rotate
  after loss. Never restore by adding a key to the remote by hand.
- If all identities capable of opening any usable copy of an epoch secret
  are lost, its ciphertext cannot be recovered. An intact plaintext clone
  may seed a separately verified new channel. It cannot prove the contents
  of missing remote revisions.
- If the administrator signing key is lost without backup, existing copies
  can still be read with their decryption material. Policy changes require
  a new channel. On suspected compromise, freeze publication, independently
  select a last trusted checkpoint, audit the recovered history, replace
  compromised identities and establish a new channel and signing root.
  A root proposed by the old branch is insufficient.

## 7. Synchronization and evidence

### 7.1 Freshness and rollback

Persist a protected high-water mark per trust binding, outside both Git
repositories and outside the ordinary observation cache. A checkpoint
includes channel, outer ref and format, root fingerprint, sequence, outer
commit ID, record ID, active policy ID, revision, epoch, inner format and
inner tip. Bind it locally to the approved endpoint. The observation time
and last completed integration are separate evidence.

A subsequent observation is acceptable only if equal or a fully verified
extension through that **exact** checkpoint. Reject a smaller sequence,
a different record at the same sequence, a higher sequence on a different
line, an absent established branch or a changed binding. Serialize concurrent
updates and never lower the floor when a slower operation finishes. Missing
or damaged expected state requires independently authenticated re-pinning.
A copied clone or restored backup is not an independent checkpoint.

Record evidence of a newer, correctly linked, administrator-signed policy
even when the local environment cannot open its ring. Block the older
policy for live operations. This is a separate denial marker, never a claim
of a verified inner tip. Clear it only after verifying that policy or a
successor, or through independent recovery.

A live policy expires when trusted host time reaches its signed expiry.
A missing reliable clock or detected clock regression blocks live use.
Expiry does not invalidate historical signatures retrospectively. The
administrator may inspect and renew an expired policy against an independently
confirmed head after auditing the history. Offline local reading and explicit
recovery are distinct from a successful refresh. As with the
[rollback and freeze checks in TUF](https://theupdateframework.github.io/specification/latest/),
an old but unexpired view can still hide updates the host has never seen.
This profile establishes no independent trusted time of publication.

### 7.2 Publishing data

1. Check local authority, the exact encrypted destination and operation
   lock. Stop for active or interrupted replay, pending pull transition,
   recovery journal or an unresolved publication. Local acceptance has
   no network dependency.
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
   can publish the two-record genesis against absence in an empty repository.
5. Read back and verify the accepted line and receipt. Confirm only an
   exact match or verified inclusion. An ordinary race requires a new
   observation and fresh authorization checks. Bound retries, rebuild for
   the new parent and epoch, and never retry a revoked or guarded operation
   as an ordinary publication.

Policy publications use the same isolation, durable intent, exact-parent
condition and reconciliation. They require a separate administrator decision
and leave the inner tip unchanged. Ordinary writers cannot silently convert a
data operation into a policy operation.

### 7.3 Interrupted publication

Persist the intent before any transfer. It identifies the binding, kind,
parent checkpoint, exact next outer ID and record ID, policy and inner tip,
and the data operation ID if present. Keep the candidate ciphertext and
receipt private to the controller until the outcome is resolved.

| Verified result after a lost response | Action |
| --- | --- |
| The exact candidate is present at the tip or in its ancestry | Confirm it once and record the latest observation. |
| The service definitively rejected the update and the line advanced elsewhere | Handle a normal race, retaining the accepted local work. |
| The parent is still current and the first attempt is known to have ended without effect | Recheck every precondition before resending the identical candidate. |
| Outcome unknown, inconsistent evidence, loss of access or reused operation ID with different content | Keep the intent unresolved and block further publication. Reconcile independently. |

A timeout is never proof of rejection. Recovery can inspect local state
without networking. A fresh remote observation requires separate permission.
No recovery path repeats a local acceptance or an external routine effect.

### 7.4 Shared decisions

A protected decision uses a verified inner read at one precise outer
checkpoint. Its opaque precondition binds the profile, approved destination,
channel, administrator root, outer and inner formats and tips, record and
policy IDs, revision and epoch. It carries no authority. A policy-only change
invalidates this precondition even if the Markdown is identical.

Compare the binding before network access and the exact observed base before
publication and at the conditional update. A mismatch stops the decision
without pull, replay, retry or a new publication. A fresh observation may
advance local evidence. It never substitutes a new decision. An ordinary
sync permission cannot override the guard. An explicit snapshot export
creates plaintext on the destination host.

## 8. Worked history

A and B are environments. R is the offline recovery recipient. A separate
administrator signs every P record, and A signs the D records below.

| Outer sequence | Signed action | Who can open the latest ring | Inner tip |
| --- | --- | --- | --- |
| 1 · P1 | Establish epoch 1 and A as writer | A, R | Pending genesis |
| 2 · D1 | Publish all history through I5 | A, R | I5 |
| 3 · P2 | Admit B as reader, same epoch | A, B, R | I5 |
| 4 · D2 | Publish I6 under epoch 1 | A, B, R | I6 |
| 5 · P3 | Remove B and rotate to epoch 2 | A, R | I6 |
| 6 · D3 | Publish I7 under epoch 2 | A, R | I7 |

At sequence 3, B opens P2 and uses its epoch 1 key to verify P1 and read
D1. No prior data record changes. A decision made at sequence 2 is stale
even though both observations name I5. At sequence 5, B may still have I6
and epoch 1. B cannot open D3 with that material. Admitting C at sequence 7
wraps epochs 1 and 2 for A, C and R. C can then reconstruct I0 through I7.

If a Git collaborator adds a public key to a new file, the outer tree is
invalid. Replacing `keys.age` also changes its signed digest. Inventing a
parallel root conflicts with the trusted invitation. None of these actions
changes the recipients used by A.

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

The [delivery plan](encrypted-transport-implementation-plan.md) defines the
interoperability, operational and security evidence needed before this draft
can be considered for adoption.
