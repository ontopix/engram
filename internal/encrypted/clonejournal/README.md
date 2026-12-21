# E4 private acquisition journal

Local experiment for [encrypted transport](../../../docs/proposals/encrypted-transport.md)
§§3.4, 5, 7.1 and 7.3. All fixtures are generated. The package has no CLI,
network, signing, key provider, checkout or repository-writing path.
Ordinary builds target Darwin arm64 and Linux amd64/arm64.

## Host contract

Supply a `Journal` with a dedicated, pre-existing, private directory, the
independently provisioned `Pin`, a reliable Unix seconds clock and one
external `Anchor` slot per controller binding. Preserve that slot across
directory replacement, reinstall and backup restoration. Every mutation
after `Create` takes the last returned generation. A failed operation
returns no state. Read the protected journal again to diagnose the result.
A successful `Read` reports historical evidence only. Time advances and
failed scans can change the generation even on a failed operation.

The host owns the authenticated private exchanges, exact request and
response bytes, nonce consumption, role checks and referenced inventories.
Store only their SHA-256 commitments here. A digest by itself cannot prove
any of those facts. The callbacks are trusted verification boundaries.
They must reject missing proof, respect cancellation and run synchronously
inside the lock. Never pass through repository assertions as their results.

* Use the E0 `evidence.Binding` and `evidence.Checkpoint` representations.
  Destination commits to the exact approved endpoint. Checkout commits to
  the authorized local destination. Branch and Ref are full branch refs.
  Approval identifies the independent creation order or invitation.
  For an invitation supply its exact Minimum and recipient Grant.
  Authenticate the complete pin in `Create`. The minimum alone permits
  neither installation nor a successful observation.
* IDs for attempts and operations use 32 lowercase hex characters.
  Fingerprints, commitments and record IDs use 64. Use the declared
  formats independently for inner and outer Git IDs. The lab rejects
  zero identifiers and uses the private adapter's ASCII ref subset.
  Keep all snapshots and callback arguments private. Never pass secret
  material, raw URLs, paths, key handles or provider diagnostics as fields.
* The host must authenticate every reference and check current authority
  just before handoff. No journal method gives permission to dispatch,
  retry, integrate, restore grants or use a cached checkpoint as a refresh.

## Creation and read-back

1. Call `PrepareCreation` at the A1 dispatch gate against verified absence.
   Include the reviewed A1 with target and deadline, the full initial inner
   range ending at Tip, the D1 operation, epoch 1 key fingerprint and the
   sorted unique recipient fingerprints including the custodian. Scope
   commits to the immutable authority, limits, original approvals and proofs.
   Creation fixes the authorization mode, absent guard and absent parent.
2. Run `Receive` for the stabilized A1 read-back. Record the authenticated
   A1 with `Keep` and return only the exact pending head. AuthorizedAt
   documents this read-back. A1 remains a hold with no audited inner tip.
3. `PrepareRelease` fixes the sole P1/D1 pair, release attempt, authority
   scope and restricted verification instruction. `Expose` requires a
   fresh authenticated independent comparison of this exact A1 for that
   attempt. Its callback also checks the prepared files, approved recipients,
   proofs and destination. Before returning success it durably records the
   comparison and ExposedAt for **all** recipients of the pinned epoch.
   Never hand off sensitive bytes on an error. Never automatically resend
   either intent. Lost replies and negative replies cannot clear exposure.
4. Use `Receive` for the complete restricted read-back. For the first
   creation observation the caller must verify the exact instruction and
   signed audit receipt and return its digest in Receipt. Only the recorded
   pair and initial tip can satisfy this operation. Exposure survives success.

For both transfers call `RecheckDispatch` after the last blocking operation
inside the handoff callback. For A1 this includes persisting the intent.
For the pair this includes checking the destination after exposure. Use
the returned protected time to validate the exact local mandate, proof
expiry and any required verification instruction immediately. The host
retains the single-use authority. The time check cannot renew it or permit
a retry. Failure keeps the intent and any existing exposure evidence.

See [TestCreationReadbackAndExposure](journal_test.go) and the generated
inputs in [fixture_test.go](fixture_test.go).

## Receiving and installing

Enter `Receive` **before** starting the restrictive walk. Construct
`wire.NewRestrictiveVerifier` with the supplied floor, independently pinned
root, signature capability and local budgets. The creating host uses the
explicit creation floor until a complete audit succeeds. An invited host
starts at its minimum. Subsequent scans start at the last audited checkpoint.

For each non-nil result from `Step`, synchronously call `Keep` before the
next step. Supply the consecutive checked `Link` values after the prior
hold or floor, ending at the emitted record. Obtain each commit and parent
from raw Git and the record ID, previous ID and kind from the same verified
walk. For P1 emitted while processing D1, give only the links through P1.
Carry D1 into the next segment. Reproduce earlier holds exactly on retries.
A failed `Keep` stops the walk. The journal checks both link chains, the
administrative positions and the retained coordinates. The host still
verifies the Git objects, wire semantics and signatures.

Require `Finish`, all §5 checks, authorized membership, the full raw inner
audit and final local and remote rechecks before returning an `Audit`.
Reconstruct Floor from the checked prefix including its actual inner tip.
Return the remaining data links in Tail and the exact resulting checkpoint,
audit digest and signed policy expiry. At equality the tail is empty.
For a later pending A, verify the entire existing prefix and submit its
exact pending checkpoint, digest and unexpired policy deadline. A successful
restricted scan returns `ErrPending` and no live result. Read the protected
journal to recover `Pending` for administrative reconciliation. The original
observation, installation and all holds remain unchanged. An expired A
deadline cannot unfreeze writers or authorize a new transfer. Starting a
new scan invalidates this private scan receipt while keeping every hold.

Report a denial, invalid transition or uncertain audit as a callback error.
Earlier holds remain durable, including preventive holds across unverified
data. Only successful verification through a compatible live successor can
discharge them. An authenticated conflicting hold freezes the binding.

For an invited clone, call `BeginInstall` before the installer changes
anything. The installer owns crash-safe staging, destination exclusion
and its protected identity for the attempt. After reconciliation, including
on restart, `CompleteInstall` requires inspection of the exact destination,
attempt, branch, checkout contents, index and accepted history. Return the
verified installed checkpoint. A missing or mismatched checkout leaves the
intent pending. Never blindly repeat the installation. A later observation
does not overwrite integration evidence.

A pending attempt alone cannot finish installation. The journal requires
a valid staged receipt and a recorded successful recheck after the attempt
started and before both deadlines. A matching checkout cannot replace
either. These conditions are checked before calling the inspector.

See [receive_test.go](receive_test.go) and
[TestInvitationAndRestartDuringInstallation](journal_test.go).

## Protection and limits

The controller provisions a clean absolute path with no symlink components,
owned mode 0700, on a private local volume outside both repositories.
The host also excludes extended permissions, external object stores and
future repository locations. The journal rejects Git markers in ancestors,
unexpected directory entries, linked files, wrong owner and non-private
modes. It holds a nonblocking exclusive directory lock across the operation
and rechecks the locked directory's identity before committing. It flushes
the exclusive 0600 stage and its directory before external compare-and-swap,
verifies the bytes and flushes the directory again after atomic rename.
Darwin requires `F_FULLFSYNC` and Linux requires `fsync` for both files
and directories. A failed barrier blocks success. All participants must
share the directory and anchor. The host must provide a trusted local
filesystem that honors these barriers, atomic rename and `flock`. Network
filesystems and volatile storage are outside the experiment.

The anchor covers the exact versioned image, including time, restrictions,
unresolved attempts, exposure, observation and installation. Only an
explicitly provisioned unused slot can return zero. Loss or suspected
rollback of the slot must be reported as failure. On restart an exactly
anchored stage can finish its rename. Any other unresolved stage blocks
use. An interrupted receive leaves a durable block because a restriction
may have been authenticated just before the interruption. No local reset
or reconstruction from a matching Git tip is available.

A coherent rollback of **both** the slot and the directory can be invisible.
Keep the slot outside the restore and Git trust domains. The tests model
that boundary with a separate synthetic owner. They exercise abrupt process
exit and file replacement on the local filesystem. They do not establish
power-loss durability or provide a production anchor, clock or private
exchange. Independent reinstatement and later administration, guards,
synchronization and migration are outside E4. Obligations belonging to
those systems cannot be recovered or discharged here.

The lab bounds a call to two minutes, the image to 1 MiB, the line to
65,536 positions, outstanding holds to 1,024 and the recipient inventory
to 256 members plus one custodian. The host bounds its own callback work,
storage and transport. Exhaustion stops the operation.

```sh
go test -count=1 ./internal/encrypted/clonejournal
go test -race -count=1 ./internal/encrypted/clonejournal
go vet ./internal/encrypted/clonejournal
```
