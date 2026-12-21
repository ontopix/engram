# Private policy checks for engram-encrypted-git/v1-draft.2

Synthetic E1 experiment only. E0 remains open. This package has no default
providers, repository, network, durable store, release or activation entry
point. Tests use synthetic fixtures for age, key validation and storage, and
real Ed25519 operations with deterministic test keys for proofs.

## Required inputs

- Pin the controller binding, signing root and clock independently. Verify
  the outer chain, all administrator signatures, file digests, authorization
  targets and every supersession before opening the latest ring. Supply a
  complete ordered list of policy records, including the actual stanza counts.
  The outer verifier owns the association of each data record with its exact
  active policy. Convert every `WritersByPolicy` entry to the outer
  verifier's writer type, preserving explicit empty lists. Each pair holds
  the member recipient fingerprint and the raw Ed25519 public key. Keep
  this mapping private. A historical result grants no live access.
- The two methods of `Age` match the native provider interface inspected at
  `9c1cbec`. No provider code is imported here. Use single-control encryption
  for a challenge or directory and keyring encryption for the exact approved
  recipient set. Enforce binary mode, native stanzas, full authentication,
  final chunk and ciphertext limits in that adapter. An anonymous stanza
  count cannot authenticate the other recipients' identities. Supply a
  reviewed canonical Ed25519 key validator separately.
- Feed `ParseRing` only authenticated plaintext. Clear caller-owned buffers
  after parsing and destroy the ring after use. `Audit` borrows the ring,
  clears each temporary identity and takes ownership of each returned
  directory buffer. Bind the view to the actual opener. Keep the same ring
  alive through the data audit. A separately parsed ring needs a new audit.
- For `OpenData`, supply a trusted `LookupData` restricted to the exact
  authorized segment of the verified outer walk. Match the requested data
  record ID to its signed channel, revision, epoch and active policy ID.
  Obtain the unique **signing** fingerprint from signature verification
  for that record ID. Reject a missing result. The opening callback receives
  only a temporary copy of that policy's epoch identity. Never retain it
  or a directory callback's input. Check the complete stream and header
  inside private quarantine. No callback may grant publication permission.
- In addition to profile limits, this experiment caps a walk at 65,536
  policies and 128 MiB of directory text, the retirement snapshot at
  65,536 entries and the derived recipient list at 128 MiB. The host must
  bound total work, time and memory, including native helpers. Missing
  capacity blocks the operation without shortening the audit.

## Durable controller boundary

1. Serialize changes for the protected binding outside both repositories.
   `ProofStore.Reserve` must durably reserve a unique nonce ID and exact
   challenge before dispatch. Index by the digest of the challenge. Keep
   pending bytes secret. Check trusted time again inside the atomic batch
   consume, spend every digest exactly once, clear pending copies and retain
   replay protection. Survive crashes, concurrent processes, restores and
   ambiguous acknowledgments. Never resurrect spent proofs after failure,
   abandonment or supersession. An in-memory test ledger cannot do this.
2. Obtain an explicit administrator review of the exact parent, operator,
   fingerprints, full-history disclosure and proposed directory. Keep the
   controller lock and recheck the protected base. Journal the decision and
   consumption receipt with the intent or fail closed on interruption.
   `Approve` authorizes one private `Stage` attempt. Reconcile any failure
   before another review. The in-process guards cannot replace a durable
   single-use mandate or rollback protection.
3. Journal the fresh keys from `OnAbandon` before handoff. On abandonment
   retain every discarded key's **role, proposed epoch and canonical public
   fingerprint**. Distinguish member, recovery, epoch and
   writer signing keys. Deny a retired fingerprint in every role and epoch.
   A single future epoch can have many abandoned keys.
   Never retire a continuing historical key just
   because it was in an exposed ring. Pass the complete protected snapshot
   back through `Trust.Retired` on every new audit. Nil blocks the operation.
   An empty slice attests to a known empty log. Rebuild the audit after
   any change to the protected state.
4. Keep both ciphertexts private. Phase one transfers only A from isolated
   storage. Require exact read-back, independent comparison, pending pin,
   unchanged recipients, proof receipts, deadlines, target and authority.
   Before phase two durably mark all recipients and covered epochs possibly
   exposed, separately from acceptance. Only then may the transport layer
   release the matching P. Keep the freeze until confirmed inclusion and
   complete verification. Resolve uncertainty before supersession. Enforce
   distinct targets and abandon a stalled genesis at the controller.
5. A recovery view requires an independently anchored frozen inspection,
   preserved backup and separate administrator mandate. Only the current
   expiry check is waived. For handover or genesis, bind the selected opener
   to a private, single-use read-back instruction and require its verified
   receipt and updated floor before resuming. No invitation, sync grant or
   activation follows from a successful private audit or approval alone.

The host journal, restoration evidence, outer verification, key custody,
provider integration and independent review remain outstanding. Cases U and
W here cover private prerequisites only, without simulating Git outcomes.
