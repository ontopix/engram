# E0 private controller evidence

Synthetic experiment for [draft 2](../../../docs/proposals/encrypted-transport.md)
§§3.4, 6.3, 7.1, 7.3 and 9.1. Run from the repository root.

```sh
go test -count=1 ./internal/encrypted/evidence
go test -race -count=1 ./internal/encrypted/evidence
go vet ./internal/encrypted/evidence
```

The two test controllers exchange byte slices in process. Each holds its own
ephemeral Ed25519 key, public pins, reviewed plans, clock and temporary
journal. Test labels hashed with SHA-256 stand for opaque bindings, objects,
inventories, approvals and completed audits. Lengths describe imaginary
bundles. No real memory, keys from disk, accounts, repositories, network
connections or encryption tools participate. The private channel itself is
assumed confidential. These signed bytes expose private evidence to anyone
who can read them. Keep them out of Git, logs and public artifacts.

## Adapter agreement

Each party supplies the exact expected `Plan` from its protected context.
`Host.Trust` must check the local role, independently pinned remote role,
destination, original operation scope and required external evidence.
The test host uses a private allowlist. It never learns a key or approves a
plan from incoming bytes. Host failures yield only typed error categories.

| Purpose | Request and reply |
| --- | --- |
| Invitation | Administrator to member, binding an approved recipient fingerprint, reader or writer role and minimum activated checkpoint. |
| Independent comparison | Operator challenge to observer. The signed answer binds the exact head, retained floor, ancestry result and observation time. At A1 the creation binding replaces a prior floor. |
| Verification instruction | Administrator to designated verifier for creation, handover, initial migration or final migration. The exact A with target and deadline is separate from the expected P and resulting checkpoint. |
| Verification receipt | Verifier to administrator. Only a completed successful audit of the exact subject yields a receipt. A failed or uncertain audit stays unresolved. |
| Transfer closure | Operator to administrator. The attempt, A, intended P, scope, handoff and writer inventories, fence, terminal evidence or barrier and later independent comparison are bound. The host must authenticate every referenced proof. |
| Migration order | Source owner to destination administrator with a precomputed A1 creation binding. Approval requires a separately signed answer covering the owner's exact request. |

A packet is the exact compact Go `encoding/json.Marshal` of `frame` in
declaration order followed by one raw 64-byte Go Ed25519 signature of that
body. The signed version is
`engram-private-evidence/e0-1/engram-encrypted-git/v1-draft.2/ed25519`.
Zero-valued fields tagged `omitzero` must be absent. All others must be
present. Receivers require byte equality after re-encoding. Packets are
limited to 16 KiB including the signature. Refs use a restricted ASCII
subset of `refs/heads/` up to 1,024 bytes. Times are positive Unix seconds,
with an exclusive expiry. IDs use nonzero lowercase hex, 128 bits for the
exchange, operation, attempt and channel, 256 bits for fingerprints, digests
and fresh random request nonces. Inner and outer object IDs independently
follow the declared SHA-1 or SHA-256 width.

Replies reverse both peers, echo the nonce and plan, and include SHA-256
of the **entire signed request**. Only verification changes purpose on reply.
`TestPrivateEncodingVector` pins the ordered body hashes with inert identity
labels. The exchange tests generate new keys and nonces on every run.

Each peer must reproduce `BindManifest` from the exact protected inventory.
It hashes the versioned JSON of both bindings, source checkpoint, count and
ordered original ranges. The E0 budget is 1–256 ranges of up to 1 GiB each.
The host must also verify the actual package sizes and bytes. The two
migration phases share the operation, source, mandate and manifest. They
require separate IDs, nonces and receipts even for a single range. The
initial phase binds the first range and tip. The final phase requires the
complete count and final tip. The host must enforce phase ordering.

## Failure boundaries

`Controller.Issue` stores the signed request before delivery. `Receive`
reserves its ID, nonce, digest and bytes before invoking the restricted check.
`Store.Complete` atomically consumes the reservation with the signed result
before any reply leaves the verifier. `Record` checks the original transcript
and persists acceptance idempotently. A conflicting result cannot overwrite
it. A reservation without a recoverable receipt blocks retry pending
independent reconciliation and explicit replacement authority.

An identical completed instruction can retrieve the same authenticated
receipt after either expiry. This works without a signing capability or
another audit. Recording it only documents a past result. No API releases
keys, grants permission, resumes an expired policy, clears exposure, lifts a
freeze or switches authority. Authorization and delivery remain separate.

Tests reopen private temporary journals after rebuilding the controllers.
They retain the ephemeral key providers in memory and inject failures before
and after atomic file replacement. This models process restart under one
owner per file. Power-loss durability, cross-process exclusion, rollback
protection, reliable time and independent failure domains require a reviewed
host implementation. No production store or host is supplied.

The host still owes cumulative key-role separation, external authority and
proof validation, complete ancestry and inner audits, independent comparison,
transfer reconciliation, migration preflight and cutover checks. Missing
evidence must block the operation. Go signature checks here cover only the
synthetic adapter. Transport Ed25519 admission and verification, age support,
key custody, confidential delivery and E0 security review remain open.
