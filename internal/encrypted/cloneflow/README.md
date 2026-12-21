# Encrypted clone, publication and shared read experiments

This is the macOS ARM64 laboratory for the [E4 encrypted clone and
subsequent E5 through E8 experiments](../../../docs/proposals/encrypted-transport-implementation-plan.md#e4--prove-a-complete-encrypted-clone).
Only the opt-in build includes this package. The test harness provides
the local authorities, private peers, source and installation controller. All keys
and repositories are generated for one run. There is no CLI or network
entry point.

## Running the experiment

Use the repository root, Apple Command Line Tools Git and a trusted local
machine. Prepare the [verified age executables](../ageprovider/EXPERIMENT.md)
and [standalone point checker](../../../tools/ed25519check/README.md)
outside Git. Use the approved physical paths and a separately recorded
checker digest. The tests require private temporary directories directly
under `/private/tmp`. No credentials or existing stores are inputs.

```sh
export ENGRAM_TEST_NATIVE_CROSS=1
export ENGRAM_TEST_AGE_DIR="${verified_dir:?verified age directory required}"
export ENGRAM_ED25519_LAB_HELPER="${helper:?reviewed checker required}"
export ENGRAM_ED25519_LAB_SHA256="${approved_sha256:?independent pin required}"
go test -p 1 -timeout 3h -count=1 -tags=ed25519lab -race -v ./internal/encrypted/cloneflow
go test -p 1 -count=1 -tags=ed25519lab -race ./internal/encrypted/bindinggate ./internal/encrypted/decisionhold ./internal/encrypted/sharedview
go vet -tags=ed25519lab ./internal/encrypted/...
```

Without explicit native opt-in the fixture tests skip. Check the verbose
output for both `TestE4RoundTrip` subtests and the negative suffix cases.
A test failure reports a phase or closed error category. Do not log the
journal, decrypted data, private exchange or host material.

For a focused check after restarting the laboratory, use the same verified
tools and pins. Each invocation generates fresh synthetic identities and
disposable repositories. A completed run does not restore any earlier
controller or confer permission to access a real store.

```sh
go test -p 1 -timeout 45m -count=1 -tags=ed25519lab -race -v \
  -run '^(TestGuarded|TestAutomaticGate|TestEncryptedIncrement)' \
  ./internal/encrypted/cloneflow
```

For a focused run of the multi-writer and restore scenarios, use
`-run '^(TestMembershipWriterRoles|TestRevocationRace|TestWriterReplayRace|TestRestore.*AtUnchangedTip)$'`.
Each test has its own disposable store. The writer lifecycle spans seven
policy changes and can take several minutes.

The [local E8 runner](../../../tools/shared-pilot/encrypted.md) selects
the migration, shared pilot, root replacement and budget cases separately.
It checks for missing or skipped tests and prints a redacted result.
For private diagnostics, substitute the desired exact test name from the
table below in the focused command. Run the [budget sample](../../../tools/bench/encrypted.md)
separately when collecting timings.

## What crosses each boundary

1. The source is a locked disposable managed repository with three commits.
   The fixture uses the minimal example, adds a binary attachment, then edits
   a note. It checks the accepted history and clean index and exports the
   exact range. It generates independent writer, reader, custodian and epoch
   identities and consumes three encrypted possession challenges.
2. [Genesis](../genesis/) prepares an authorization (A1) and reserves a
   data operation. A1 contains no control or data payload. The host records
   the exact intent before creating the ref against verified absence.
   The first read retains the A1 hold. A separate observer checks A1 against
   the private order before preparation and again at the exposure gate.
   Both final transfer callbacks recheck the protected clock and local
   mandate after the blocking preparation and endpoint checks.
3. The [private journal](../clonejournal/) records the policy and data pair
   (P1/D1), the instruction digest and possible disclosure before handoff.
   One conditional update advances directly from A1 to D1. A simulated
   failed receipt retains both holds and exposure. Recovery reads the same
   pair again. A separate verifier opens the history with the admitted
   reader's identity and signs a receipt for that exact instruction.
4. The invitation binds the member grant and minimum checkpoint. A separate
   local order supplies the expected activation receipt, physical checkout
   destination, branch, grant, operation and deadline. The receiver derives
   the scope from that order before consuming the invitation and verifies it
   again under the installation lock. The test
   removes the publisher's acquisition scratch, moves the source out of
   reach at its original path and clears the administrator and writer
   signing keys. The reader starts with fresh scratch space and a separate
   journal. Its trusted inputs include the private invitation, independent
   controller pins, its own identity and an explicitly empty retirement log.
   It receives no source repository or object cache.
5. `Reader.Receive` walks the authenticated administrative prefix through
   the retained floor, writes holds synchronously, then audits the whole
   line. It checks the exact file inventories, native A and R point policy,
   ring and directory membership, historical writer signatures, data
   envelopes and each reconstructed inner transition. The result is
   released only after the stable observation is recorded. An expected
   D1 is a postcondition. It cannot replace A1 as the ancestry anchor.
6. [Installation](../install/) stages the last verified range. Under the
   journal lock the host checks the original grant and destination and
   `Reader.Recheck` independently rereads the exact head, repeats the full
   audit and compares the digest, operation and range. A different head
   requires a new restrictive receive. The installed checkout is inspected
   before completion is recorded. It has a local branch and no remote.

## E5 pending changes

A later pending authorization requires a fresh audit of every previous
policy and data transition. The authenticated authorization is retained
before the audit. On complete verification the journal records the
pending target, deadline, digest and earlier inner tip separately, and
`Reader.Receive` returns `clonejournal.ErrPending` without a data handle.
A missing key or invalid transition leaves the hold and no new receipt.
A pending audit grants neither installation nor policy release. Policy
expiry still blocks ordinary acquisition. Custodian recovery is a separate
operation.

`TestPendingAuthorizationAuditsWithoutReleasingData` adds a signed A2
in memory to the native genesis vector and checks an invalid intermediate
transition under the same freeze. The journal package separately covers
intervening data, rejected rescans and acceptance of a verified successor.

## E5 membership changes

The membership test uses the same [administration journal](../adminjournal/)
and [immutable image store](../journalstore/) as the writer pause tests.
Its baseline carries the three spent enrollment commitments from genesis.
A2/P2 admits another reader without changing D1 or the inner tip. A3/P3
removes the reader and rotates the epoch. The next signed data record
uses the new epoch. The test checks the actual ciphertext with both epoch
identities and verifies the removed reader retains its denial markers.

The dispatch gate checks the intended parent and live authority before
the transfer. It is separate from historical signature verification.
A simulated clock advance after the conditional update allows the host
to retain the inclusion of an already accepted policy without conferring
permission to make a new transfer or end the pause. Resuming writers
first consumes a fresh comparison under the freeze. Only a second
journal update can record the decision after the protected clock check.
The host rechecks the active policy and pause on each publication.

The [supersession experiment](supersede_test.go) rejects two successive
policy transfers for the same prospective epoch. The controller accounts
for possible disclosure in both cases. It verifies an authenticated
terminal result and a later independent comparison before abandoning
each release. The activation uses a third epoch key. The test probes
the new directory and first data record with both discarded keys.

The [writer lifecycle](roles_test.go) admits a reader, removes it, rotates
again and admits a new identity in epoch three. Promotion, signing-key
replacement and demotion each have an independent authorization and
policy. The original data remains at D1. The writer prepares a private
increment under each applicable grant, including negative checks with
obsolete keys. These candidates never leave the preparer.

The [revocation race](revocation_race_test.go) captures one real encrypted
pack under the first epoch. If the upload wins, the administrator verifies
the new data before reviewing the removal. If the authorization wins, a
[signed barrier](revocation_race_receiver_test.go) prevents the outstanding
transfer from advancing the old parent. The laboratory supplies this
receiver guarantee. A Git rejection alone cannot provide it. In either
order the removed reader can open the captured upload with its old key.
It cannot open the next increment encrypted under the new key.

A subsequent ordinary rotation uses the [transfer inventory](membership_inventory_test.go).
It matches each accepted authorization to its independent inclusion
receipt, accounts for rejected releases through their closure receipts
and checks each data operation against its own publication journal.
This keeps a lost acknowledgment or an interleaved data record from
shifting the expected policy sequence. The tests omit a data receipt
or an earlier closure to check that an incomplete inventory fails.
With complete evidence, the next policy preserves the latest audited
inner tip, spent proofs and retired keys.

## E5 restricted custody

The [custody experiment](custody_test.go) clears the ordinary identities,
advances the synthetic clock past policy expiry and checks the isolated
backup under a separately authenticated recovery mandate. The offline
custodian alone cannot approve a replacement. The successor preserves the
old epoch for history and uses a new epoch for future changes. Both
controllers persist the exact instruction and [receipt](../receipts/).
A lost response can be recovered after expiry without restoring the signing
keys. The isolated test uses in-memory A2/P2 records. The separate
[activation test](custody_activation_test.go) sends both updates to the
local bare repository, records exposure and checks the incoming
custodian's receipt against the administration journal. After expiry
the receipt proves historical completion only. The channel remains
frozen and the last working backup stays available.

## E6 ordinary data and uncertain delivery

The local adapter in [increment.go](increment.go) uses continuity checks.
The host serializes the whole operation and owns the checkout, permission
and decision inventory. The test uses an isolated writer branch, an
authenticated private invitation and a separate reader. Independent
freshness requests remain disabled in this adapter.

1. [The data journal](../datajournal/) checks local authority and pending
   attempts before any observation. A writer must first establish its
   own audited floor. A prior acquisition hold, pending installation or
   inaccessible journal blocks ordinary preparation. Separately approved
   read-only reconciliation has its own gate. A fresh restrictive scan builds the
   current roster and a private projection of each authenticated position.
   Only the private reconciliation and sender paths request copies of the encrypted Git entries. The
   projection cannot escape a failed scan or an unsuccessful journal write.
2. [The preparer](../datapublish/) rechecks the exact parent and live
   writer, encrypts the audited range, verifies its own signed child and
   supplies the IDs for a durable intent. An equal inner tip still requires
   the policy check and creates no child.
3. Before releasing the envelope from the private preparer, the controller
   records possible exposure. This makes the attempt uncertain even if the
   final transport gate subsequently fails. The gate checks the assembled
   child, protected state, destination, local authorization and time again.
   A shared clock carries the maximum trusted sample through acquisition,
   envelope release and private staging. It is persisted before the
   transport starts and again before the final clock comparison.
   An administrative freeze blocks the send.
   A writer with an unsettled transfer cannot acknowledge a complete pause.
   Only the exact direct child can reach the conditional update.
4. After a lost reply the controller reopens the [disk journal](../journalstore/)
   and can reconcile with read permission and no signing capability.
   It matches the original parent, the immediate child, both predecessor
   links, range, writer and operation across the entire audited line.
   Neither an unchanged parent nor a missing acknowledgment permits a
   resend. Transfer closure for a competing child requires independent
   evidence outside this adapter.
5. The reader installs the verified increment with its own key. It checks
   another signed update, then [integrates locally](../offlinepull/) under
   an explicit hold check and a final clock check after blocking local
   verification. Each check is tied to the protected generation and the
   exact observation. The original installation receipt remains
   distinct from the latest observation. The bridge returns local
   integration evidence to the host without changing the observation.

The [writer replay cases](writer_replay_test.go) use two independently
invited writers and a deterministic order of accepted updates. Each
writer has a managed copy with its own local identity, guard and hook
registry. The second writer publishes first. The first writer replays
disjoint local work or retains a conflict for a separate decision.
While a conflict is active, neither the original branch tip nor the
private replay tip can start a publication. The host approves the action,
target, acquisition generation, replay receipt and index digest before
execution. A changed index, swapped action or substituted receipt must
leave the replay files, index, references and working draft intact.

## E7 shared reads and protected publication

The [installed reader](shared_reader_test.go) has D2 locally when the
writer publishes D3. Its [offline view](../sharedview/) reads only the
verified D2 bundle and reports its commit and tree IDs. The host supplies
the transport callback only to an explicit refresh. That call checks
the [installation permission](../bindinggate/) and the exact local route,
then verifies and records D3. The older view can no longer release bytes.
An interrupted scan without a new restriction requires another explicit
refresh. A held authorization, a pending installation or a conflict
continues to block that path.
Status distinguishes D3 observed from D2 installed. Export needs its own
approval for the exact physical destination and can never overwrite it.
Once exported, plaintext remains in the recipient's custody.

The [second writer](increment_successor_test.go) opts in before accepting
one local change. The synthetic host verifies the direct child and each
attempt binds the checkout, route, grant and accepted tip. A missing
provider stops the post-commit operation before acquisition. The accepted
commit remains local. A later host invocation checks all permissions again.
This exercise covers direct publication under a standing permission.
It does not install a background process or enable automatic replay.

The [decision journal](../decisionhold/) uses a private image directory
and a separate external slot per branch. The writer reserves protection
before accepting new work and binds the actual child under the same lock.
For already accepted work the journal records the range and request
before observing the remote. A policy change alone invalidates the base.
The publisher stops before export and signing. The range and its descendants
remain blocked for ordinary publication. Recovery can release a decision
only after verified inclusion or a separate authorized review.

Guarded and automatic grants have distinct scopes. The publication clock
includes the permission check's trusted samples before the final transfer.
The host retains the highest time even if a later check refuses the send.
Replacing a granted loose branch ref with a new file containing the same
object ID invalidates a guarded request. A [divergent replay](protected_replay_test.go)
also consults the durable hold when another writer has independently
published a byte-identical tree.

## Controller restoration with the same remote head

The [restoration rehearsal](restore_test.go) compares independent receipts
for five journals covering acquisition, administration, data transfers,
decisions and checkout grants. Both exercises keep the same Git tips.

* A rejected data transfer remains unresolved. It prevents the writer
  pause from completing. The restore must preserve evidence of the
  freeze, possible exposure, held range and withdrawn grant.
* In a separate store with no data transfer in flight, an approved
  enrollment has consumed a proof. A private fault fixture presents
  the signed authorization to the verifier and interrupts the scan.
  The earlier backup lacks both the spent proof and the restriction.

An independent audit of D1 succeeds after restoration. A missing or
inconsistent local receipt still quarantines the binding. The positive
control restores every synthetic slot, the signing capability and the
clock. Rolling the independent witness back too makes the old state look
consistent. Known restoration must disable live use independently.
The inventory comparison models a check at a quiescent boundary. It
does not provide an external witness service or a reinstatement procedure.

## Evidence and limits

| Test | Scope |
| --- | --- |
| `TestE8CutoverPlaintext` | Restore an offline backup and transfer authority once. Reject borrowed locks, incorrect writer credentials and a direct handoff without the pilot dispatcher. Reopen after a lost reply and an interrupted D2 audit in both Git format combinations. |
| `TestPilotSharedHistory` | Race two writers, reconcile the loser, publish the replayed suffix, catch up and compare three full clones. Refuse an unenrolled fourth identity. |
| `TestPilotDivergentViews` | Independently audit signed siblings. Persist a conflict during a service outage. Reopen the journal and refuse automatic use even after reconnection. |
| `TestBudgetEncryptedTransport` | Measure two epochs, membership changes and one-note updates. Check bounded import failure, cancellation and absence of historical payloads in control transfers. |
| `TestReplacementExpiredRoot` | Reissue original ranges under a restricted mandate. Require separate initial and final receipts for one or three ranges. Reopen after rejected key delivery with the recipient inventory and exposure intact. |
| `TestMembershipWriterRoles` | Reopen the original history in epoch three and exercise writer permissions, historical exclusions and equal-tip checks. |
| `TestRevocationRace` | Compare authorization-first and data-first outcomes and probe the captured and rotated ciphertexts. |
| `TestWriterReplayRace` | Replay disjoint changes, resolve a retained conflict or abort and restore both original local commits. |
| `TestRestoreJointControllerAtUnchangedTip` | Reject old images, replaced local slots and incomplete evidence after an uncertain transfer. |
| `TestRestoreUnpublishedAdmissionAtUnchangedTip` | Detect missing restrictions and spent proofs before an administrative update has been published. |
| `TestGuardedIncrementReplacedRef`, `TestGuardedIncrementReplacedAfterPreparation` | Substitute a same-name, same-tip branch before observation or handoff. Preserve the hold and reject the operation. |
| `TestAutomaticGateClockRegression` | Advance the permission clock beyond the next host sample. Preserve the maximum and the unknown disposition without sending. |
| `TestGuardedAlreadySatisfiedReplay` | Two writers produce the same tree with different commit IDs. Reject replay before object import and preserve the original index, ref and decision. |
| `TestCustodyRecoveryActivation` | Recover the exact lost receipt and retain a freeze after expiry even with a valid historical confirmation. |
| `TestSupersedeInterruptedPolicyRun` | Close two rejected releases with separate proofs, recover a lost authorization reply and check discarded keys against the new data. |
| `TestGuardedIncrementLostAcknowledgment` | Reserve before acceptance, bind the child, refuse ordinary publication, lose the reply, then release the decision once against verified inclusion. |
| `TestGuardedIncrementPolicyOnlyChange` | A new A/P pair preserves the inner tip. The old decision fails before export and still blocks an ordinary descendant. |
| `TestMembershipAdmissionAndRemoval` | Read the original history, revoke access, rotate the epoch and publish a new increment. Verify the old key fails on the new ciphertext and the new key works. |
| `TestMembershipDispatchRefusals` | Expiry at both gates, withdrawn authority and a rejected transfer preserve the pause and prior evidence. |
| `TestMembershipHistoricalReadback` | Verify inclusion after the authorization deadline without authorizing another transfer or resuming writers. |
| `TestEncryptedIncrementLostAcknowledgment` | Reopen and confirm D2 once after losing the reply. Read D2 offline, refresh to D3, export with explicit permission, revoke refresh and fast-forward locally. |
| `TestEncryptedIncrementUnknownBelowIndependentSuccessor` | A second enrolled writer reconstructs D2, opts in and publishes D3 after a provider failure. The first writer verifies D2 directly through D3 without a resend. |
| `TestEncryptedIncrementRevokedBeforeTransfer` | Pending A2 stops ordinary preflight. Missing acquisition evidence stops handoff. A durable administrative freeze stops the transfer before CAS and cannot be lifted using the unchanged parent. |
| `TestEncryptedIncrementDeliveryClockRegression` | A later journal sample below the private envelope release time stops the transfer and preserves the higher floor. |
| `TestEncryptedIncrementDeliveryExpiry` | A trusted sample at the exclusive deadline denies delivery. A restart ten seconds behind cannot erase that deadline or the possible exposure. |
| `TestEncryptedIncrementClockRegression` | Clock regression during staging stops the transfer. Reopening retains both the highest time and the unknown disposition. |
| `TestE4RoundTrip` | SHA-1 inside SHA-256 and the reverse. Compares every reachable raw object, index entry, tracked file, accepted tip, snapshot findings and transition audits. Checks a wrong identity, attempted grant change, wrong audit digest, separate installation receipt and private markers in the decompressed outer closure. |
| `TestE4RoundTrip` invitation controls | Validly signed invitations for another activation receipt, destination or branch are rejected, with identical peers, grant and checkpoint. The same bytes verify under their actual scope. |
| `TestDispatchRequiresCurrentAuthority` | Expiry after A1 preparation or the final endpoint check, and a clock regression after exposure. No unauthorized call reaches the conditional update. Prior exposure remains recorded. |
| `TestSignedRestrictionsSurviveFailedSuffix` | A different proposed data tip cannot mask A1/P1. A separate in-memory signed test vector has a valid final snapshot after an incompatible schema edit. Both failures retain restrictions and return no accepted tip. Restoring the previous journal bytes at an unchanged remote head fails against the external test slot. |
| `TestIndependentReaderAgreement` | A distinct reader refreshes its retained floor before signing an equality comparison. A different signed-record ID at the same height is refused. |
| `TestSyntheticAuthorityAndPins`, `TestNoLivePrivilegeFromPendingHold` | Missing channel, changed root, provider or destination, and missing or pending invitation floor. |
| `TestPrivateEvidenceIsNotDiagnosticOutput` | Formatting and direct JSON serialization of controller inputs and results. |

The journal is on disk. A process-local slot models a separately protected
generation. Peer provisioning, approvals, proof storage, clock, private
channel and receipt custody are synthetic. Separate clients share one
machine and one cooperating [bare repository](../localbare/). This tests
the protocol flow under those assumptions. It cannot establish independent
failure domains, service-wide freshness, surviving a rollback of all state
or power-loss durability. Marker checks cover selected known strings and
bytes only. The restored checkout is deliberately readable plaintext.

The [native lab signature profile](../labsign/) is narrower than draft.2.
The experiment inherits the provider and bundle limits, including a 64 MiB
data ceiling and a 96 MiB outer history budget. It does not qualify other
platforms, external endpoints, long-lived key management or real data.
The migration fixtures use synthetic operator authority and a protected
slot simulated in memory. Multi-machine recovery, large-history migration
and service-level measurements remain open in the
[implementation plan](../../../docs/proposals/encrypted-transport-implementation-plan.md).
