# E4 local signature adapter

Experimental [draft.2](../../../docs/proposals/encrypted-transport.md) provider
for Darwin arm64 and Linux amd64/arm64. Ordinary builds expose
`labsign.NewNative` and `wire.SodiumLabValidator` without cgo. Only the
integration tests need `-tags=ed25519lab`. There is no exported substitute
for the native validator. The package grants no CLI, network, key storage,
installation or publishing authority.

Install the [point helper](../../../tools/ed25519check/README.md) and
[age v1.4.0](../ageprovider/EXPERIMENT.md) outside Git. Supply the physical
paths and the separately approved helper digest through a trusted host.

## Acceptance domain

Every signing public key **A**, including an unused directory key, and the
first 32 bytes **R** of every 64-byte signature must pass the same pinned
[`wire.SodiumLabValidator`](../../../tools/ed25519check/README.md).
The helper uses libsodium 1.0.22 `crypto_core_ed25519_is_valid_point`.
Both points must have canonical encodings, lie on the curve, belong to the
main subgroup and have no small order. The scoped controller groups new point encodings for
validation. Go still checks every new signature against its exact record. A missing provider, changed pin, timeout or indeterminate verdict
blocks the operation. Only the test harness reads the external inputs.

A native profile shares a bounded set of successful point checks across
the calls of one command. Create a fresh profile for each audit. Repeated points still require
the current executable to pass its path, ownership, digest and native image
checks. A fresh audit starts empty. No signature, roster, proof or decision is
cached. Keep the audit context live through both passes.

Pure Go `crypto/ed25519.Verify` checks the exact message, canonical scalar
`0 <= S < L` and direct equation `[S]B = R + [k]A` without cofactor
multiplication. Both checks are required. The intersection excludes
identity R and mixed-order points even for some valid direct equations.
`TestNativeOutsideIntersection` exercises both cases, including a complete
A1 that Go alone verifies. This restriction is local to the experiment.
It changes no public bytes or base E0 verification rules.

## Scope of the existing E4 adapter

The point provider accepts encoded points independently of key discovery.
It does not read `.engram/pubkeys/`, assign roles to those keys or compute
the inherited union. The caller resolves the union. The example below
describes the existing draft.2 transport checks only.

## Calling from E4

Supply a separately pinned administrator public key, reviewed absolute
helper path, external SHA-256 digest and a per-point timeout of at most
five seconds. This example assumes a controller function returning an error.

```go
profile, err := labsign.NewNative(ctx, root, helper, pin, 3*time.Second)
if err != nil { return err }
codec, err := profile.Codec(ageProvider)
if err != nil { return err }
admin, err := profile.VerifyAdmin(ctx, binding, limits, entries)
if err != nil { return err }
// Only now open the latest ring and audit every private directory.
history, err := codec.Audit(ctx, trust, ring, policies, view, openDirectory)
if err != nil { return err }
writers := make(map[string][]wire.Writer)
for id, roster := range history.WritersByPolicy() {
    writers[id] = make([]wire.Writer, len(roster))
    for i, w := range roster {
        writers[id][i] = wire.Writer{Member: w.Member, Key: w.Key}
    }
}
signed, err := admin.VerifyWriters(ctx, writers)
if err != nil { return err }
```

- Match the controller's endpoint, ref, format, channel and root pins.
  Supply the same root in `trust.Administrator`. Pass the complete ordered
  `outergit` line from A1. `labsign.Commit(ctx, entry)` checks one entry's
  kind, exact path set, sizes, digests, parent and recomputed Git ID.
  It borrows payload bytes read-only. Conversion alone verifies no signature.
  Both walks enforce positive `wire.Limits` and the local 512-record,
  96 MiB ceilings, counting repeated payloads.
- `VerifyAdmin` checks the structure, every R and every administrator
  signature. At A1 alone stop with a pending hold. Otherwise bind the
  complete policy list to this walk and use the audited historical rosters,
  including empty ones. `VerifyWriters` checks every writer A and requires
  one matching writer per data record under the policy then in force.
  Match `signed.WriterFingerprint(recordID)` to the decrypted header.
  The controller still owes the inner audit, freshness and authorization.
- For enrollment use the returned codec unchanged for `Issue`, `Respond`
  and `Genesis` or `Audit`. Its signing provider also requires R on the
  outgoing proof and in `History.Approve` before batch consumption.
  Replacing the signing provider would leave this profile.
- After checking authority for the exact record and phase, call
  `raw, sig, err := profile.Sign(ctx, record, publicKey, recordSigner)`.
  The provider receives only a copy of the exact record. Failure returns
  neither blob. Reverify the assembled history before any handoff.
- In `evidence.Host.Verify` return
  `profile.VerifyEvidence(ctx, privatePins, signer, body, signature)`.
  The host supplies `map[evidence.Peer]ed25519.PublicKey` keyed by role
  and fingerprint. The evidence controller calls this for both incoming
  packets and local signatures before delivery. Retain independent
  `Host.Trust` checks and keep evidence keys separate.

## Incremental restrictions

In `outergit.Client.Receive` check the exact binding and retained OID in
`BeginReceive`. Create one cursor with
`profile.NewReceiver(ctx, binding, limits, floor)` using the protected
`wire.RestrictiveFloor`. For each framed entry call
`hold, err := cursor.Step(ctx, entry)`. Stop on any error. Persist every
non-nil hold synchronously before taking another step. Discard the cursor
on persistence or transport failure. At clean EOF call `cursor.Finish()`
in the receive verification callback before the separate full audit.
Keep earlier holds across all failures. Use only the side-effect-free full
audit for local construction and publication read-back.

The cursor checks R before `wire.RestrictiveVerifier.Step` and authenticates
each administrative equation against the pinned root. It never authenticates
a writer. P1 waits for structural D1. Across unaudited data, a
`PreventiveOnly` hold can only stop use pending investigation. Neither
`Step` nor `Finish` grants access, advances a checkpoint or clears a hold.

## Directed tests

Run from the root with the approved helper path and pin supplied privately
as `ENGRAM_ED25519_LAB_HELPER` and `ENGRAM_ED25519_LAB_SHA256` for the
tagged test process. Missing inputs fail the requested native run.

```sh
go test -count=1 ./internal/encrypted/labsign
go test -count=1 -race -tags=ed25519lab ./internal/encrypted/labsign
go vet -tags=ed25519lab ./internal/encrypted/labsign
```
