# Synthetic E4 checkout installation

Local experiment for [ET §§5 and 7.1](../../../docs/proposals/encrypted-transport.md).
Ordinary builds target Darwin arm64 and Linux amd64/arm64. Installation
requires the platform checkout implementation to verify physical identities,
lock staging and perform an exclusive move. A path alone cannot identify
the approved checkout or resolve an interrupted move.
Only generated data, a trusted system Git and a private host are in scope.
This package has no CLI, transport, key provider or automatic retry.

## Controller integration

Provision separate private directories for the [journal](../clonejournal/)
and the [checkout](../checkout/). Use an absent absolute destination with
a canonical, controller-owned 0700 parent outside both repositories. Before
journal creation, compute the local pin with the same path the operator
approved. The commitment includes the parent's device, inode and birth time.
Pin the full branch separately. Keep the commitment to the approved
endpoint in `Pin.Destination`.

```go
id, err := checkout.DestinationID(destination)
if err != nil {
    return err
}
pin.Checkout = id
pin.Branch = "refs/heads/team/accepted"
```

The host authenticates the complete invitation pin, provisions the external
anchor and runs `Journal.Create` and `Journal.Receive`. It must use
[labsign.NewNative](../labsign/) for the lab signature domain. Require
all admission, signature, authenticated decryption, lineage, freshness and
grant checks before calling `Install`. Keep the last received `*bundle.Verified`
even if a newer policy leaves the inner tip unchanged. The host must bind
the exact range and operation from the authenticated data header to that
observation. A Git tip alone cannot make this association.

Here `observed` is the state returned by a successful `Receive`. The host
supplies `attempt`, a fresh nonzero 32-character lowercase hex ID, and
`expires`, an exclusive Unix seconds deadline for this checkout. The policy
expiry also applies. Compare `approvedOperation` and `approvedRange` from
the protected audit to `received.OperationID()` and `received.Range()`.
The bridge requires exact equality. The two `host` methods below illustrate
the callbacks supplied by the coordinator.

```go
approval := install.Approval{
    Pin: pin, Observed: observed.Observed, Destination: destination,
    Attempt: attempt, Operation: approvedOperation, Range: approvedRange,
    Expires: expires,
}
recheck := func(ctx context.Context) (install.Approval, error) {
    // Host functions. Reopen protected permissions and revalidate the
    // approved endpoint, full pin, recipient, role, branch, path, attempt,
    // operation, final range and observation, including its audit digest.
    current, err := host.CurrentApproval(ctx, attempt)
    if err != nil {
        return install.Approval{}, err
    }
    // Stabilize the exact approved outer ref. Verify the complete
    // checkpoint under the required freshness level and lab profile.
    head, err := host.RecheckCheckpoint(ctx, pin, observed.Observed.Head)
    if err != nil {
        return install.Approval{}, err
    }
    if head != current.Observed.Head {
        return install.Approval{}, install.ErrRecheck
    }
    return current, nil
}
installed, err := install.Install(ctx, journal, observed.Generation, received, approval, recheck)
if err != nil {
    return err // retain the attempt and inspect protected state
}
// installed.Installation.CompletedAt records local integration only.
```

`Recheck` is mandatory, synchronous and called under the directory lock.
Honor its context. Do not reenter the journal or echo cached inputs as
fresh evidence. The entire returned approval must match by value. Keep
the original observation time and digest. Supply the newly checked head.
The host owns the truth of this check, including the signature capability,
and keeps permissions and local paths stable through the move. A local
lock cannot freeze a remote service. Keep the journal as the common
serialization point for every participant in this binding.

## Installation and recovery

`BeginInstall` reserves the observed generation. `StageInstall` holds the
journal lock through `checkout.Stage`, anchoring its receipt and exact range,
the host recheck, a separate authorization marker and one `Prepared.Install`.
Each step reopens the protected image and external seal and checks trusted
time. The checkout rehashes the locked sibling, verifies the original
parent and uses an exclusive rename. `Abort` runs with a fresh cleanup budget
and can only remove an unchanged private sibling.

`CompleteInstall` takes the lock again. While the intent is pending the
journal refuses new receptions and other installations. Both ordinary
completion and restart use the same local inspection. Before invoking Git,
`checkout.VerifyInstalled` matches every physical identity, byte and mode
against the protected receipt and requires the sibling to be absent.
It checks the complete history, object inventory, exact index, branch,
local configuration without remotes and managed audit, syncs the parent
and matches the receipt again. Even a copy or index refresh can invalidate
this evidence. Keep consumers away from the destination until completion.

On any failure read the journal with a fresh bounded context. Errors return
zero state. Use `errors.Is` for `install.ErrUncertain`, `checkout.ErrCleanup`,
the other typed checkout, journal and bridge errors and context errors.
A visible directory can coexist with an error. Never remove the destination
or replay `Install`. A completed matching intent is historical evidence.
For an authorized pending attempt supply the original private approval.

```go
state, err := journal.Read(ctx)
if err != nil {
    return err
}
i := state.Installation
if i.Attempt != approval.Attempt || i.AuthorizedAt == 0 || i.CompletedAt != 0 {
    return clonejournal.ErrBlocked
}
reconciled, err := install.Reconcile(ctx, journal, state.Generation, approval)
if err != nil {
    return err
}
// reconciled.Installation records the original attempt.
```

`Reconcile` needs no bundle, never moves staging and grants no live authority.
It requires the original binding, range, operation, authorized receipt and
unexpired deadlines. A missing, busy, altered, expired or unapproved checkout
leaves the intent unresolved. There is no reset. A crash before receipt
persistence can leave untracked plaintext. A known abandoned sibling can
only be discarded separately with the protected receipt and `checkout.Discard`.
Never sweep by prefix. Deletion offers no physical erasure guarantee.

## Limits and evidence

`Install` and `Reconcile` each have a two-minute context. Individual checkout
calls use the fixed inventory budgets and one-minute contexts. Cleanup can
take a separate minute after cancellation. The pre-move steps reserve
one second for fractional time because `Journal.Now` returns whole seconds.
A missing or regressing clock blocks installation. Host callbacks must honor cancellation. The host supplies
resource isolation, ACL protection, a trustworthy clock and a separately
protected anchor. Same-user filesystem races and coherent rollback of
both anchor and journal are outside this model. Process-exit tests do
not establish power-loss durability.

The [tests](install_test.go) use generated SHA-1 and SHA-256 histories and
an in-memory recording provider. The [restart test](restart_test.go)
terminates a subprocess on each side of the move. Cryptographic and
end-to-end transport verification remain with the E4 controller.

```sh
go test -p 1 -count=1 ./internal/encrypted/install
go test -p 1 -count=1 -race ./internal/encrypted/install
go vet ./internal/encrypted/install
```
