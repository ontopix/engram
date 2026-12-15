# E4 local genesis builder

Synthetic experiment for [encrypted transport](../../../docs/proposals/encrypted-transport.md)
§§4, 6.1 and 7.1. The builder constructs one A1 and, under a separate
mandate, its exact P1/D1 pair. It has no CLI, endpoint access, journal I/O,
receiver or checkout. Use only generated identities and disposable data.

## Controller contract

Keep the handles, proofs, callbacks, journal fields and prepared ciphertexts
inside the trusted controller. Supply a protected, nondecreasing Unix seconds
clock, hold the source lock, enforce host budgets and authenticate all private
inputs. All callbacks are synchronous and must honor cancellation. A digest
or returned structure alone cannot authenticate an independent decision.

1. Pin the full `evidence.Binding`, including the administrator fingerprint,
   endpoint commitment and independent inner and outer formats. Supply a
   [native profile](../labsign/README.md) from `labsign.NewNative` and the
   reviewed `*ageprovider.Provider`. Use that same profile's codec for the
   genesis approvals, proofs and ring. Keep the retirement inventory and
   source approval independently. `Input.Scope` commits to the source range
   and digest, grants, proofs, limits and exact controller context.
2. Call `pending, err := genesis.Build(ctx, in)` with the full audited
   `Bundle.Export`, the public epoch recipient, the approved writer key,
   the administrator key and a dedicated `SignAuthorization`. Supply a
   32-character lowercase hex attempt, a 64-character scope digest, the
   authorization deadline and the creation mandate expiry. The builder
   reserves the D1 operation against that exact export, consumes one
   `Approval.Stage`, rechecks the directory and epoch, and encrypts the
   two controls privately. Only the exact A1 reaches a signer.
3. Obtain `a, c := pending.Authorization()`. The controller owns
   `c.Operation`, sorted `c.Recipients` including recovery, and
   `c.EpochFingerprint`. Journal the complete `clonejournal.Creation` at
   the final A1 gate. Recheck authority and verified absence. Only the
   payload-free envelope `a` belongs in the isolated A1 publisher. Record
   the exact authenticated pending A1 read-back before proceeding.
4. Call `pair, err := pending.Prepare(ctx, release)` with a distinct
   attempt, release scope, expiry and separate policy and data signers.
   `Release.Confirm` receives a copy of the original creation. Authenticate
   a fresh independent comparison for this release attempt and exact A1.
   Recheck the pending hold, destination, source, authority, proofs,
   recipients and target. Return the checked `clonejournal.Comparison` only
   on approval to prepare. The signers must authorize the exact role, kind
   and record bytes. The builder binds D1 to the actual signed P1, seals
   the reserved export to the epoch and verifies the entire signed line
   against the complete approved writer roster.
5. Obtain `r := pair.Metadata()`. The P1 commit and record IDs are
   `r.PolicyCommit` and `r.Result.Policy`. D1 uses `r.Result.Commit` and
   `r.Result.Record`. Bind the restricted verification instruction to
   the exact result, fill in `r.Instruction` and call `PrepareRelease`.
6. Call `envs, err := pair.Deliver(ctx, authorize)`. The callback receives
   the original creation and release metadata with an empty instruction.
   Check the completed instruction independently, revalidate the exact
   pair and current mandate, and return the successful state from
   [journal exposure](../clonejournal/README.md). The independently
   authenticated comparison must still be valid. A renewed comparison
   at exposure must cover the same attempt and A1 and be at least as
   recent. Only success returns both envelopes in P1, D1 order. Recheck
   the actual destination, authority, deadlines and expected A1 again
   at the final send gate. Publish only as a single conditional update.

Copies of either handle share one attempt, including on failure. Losing
an acknowledgment or failing after exposure never permits another handoff.
Leave the controller's durable exposure and reconciliation obligations intact.
No result establishes remote acceptance, activation or freshness on its own.

## Bounds and directed checks

Each phase has a two-minute ceiling. Provider and bundle limits also apply.
Preflight reserves 24 KiB above the full bundle for the private header and
single-recipient age framing within the 64 MiB lab ceiling. The wire budget
includes actual control ciphertexts and reserves 2 KiB plus the encoded ref
per signed record. Tight budgets can therefore reject a borderline input.
The actual emitted bytes undergo separate length, digest, signature, Git ID
and chain checks. There is no alternate signing domain or encryption mode.

Ordinary builds target Darwin arm64 and Linux amd64/arm64. Execution
requires native signing and age capabilities for the target platform.
The `ed25519lab` tests require the reviewed helper, pin and native age directory
in the test process via `ENGRAM_ED25519_LAB_HELPER`,
`ENGRAM_ED25519_LAB_SHA256` and `ENGRAM_TEST_AGE_DIR`. The native test
generates a local Git source, enrollment proofs and keys, exercises the
journal with a synthetic anchor and comparison, and verifies the recovered
bundle and operation.

```sh
go test -p 1 -count=1 ./internal/encrypted/genesis ./internal/encrypted/bundle
go test -p 1 -race -count=1 -tags=ed25519lab ./internal/encrypted/genesis
go test -p 1 -race -count=1 -run '^TestReserveGenesis$' ./internal/encrypted/bundle
go vet -tags=ed25519lab ./internal/encrypted/genesis ./internal/encrypted/bundle
```
