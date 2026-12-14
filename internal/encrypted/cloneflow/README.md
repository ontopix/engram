# Complete encrypted clone experiment

This is the macOS ARM64 laboratory for
[E4](../../../docs/proposals/encrypted-transport-implementation-plan.md#e4--prove-a-complete-encrypted-clone).
Only the opt-in build includes this package. The publisher, private peers,
source fixture and installation controller exist in test files. All keys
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
go test -count=1 -tags=ed25519lab -race -v ./internal/encrypted/cloneflow
go vet -tags=ed25519lab ./internal/encrypted/...
```

Without explicit native opt-in the fixture tests skip. Check the verbose
output for both `TestE4RoundTrip` subtests and the negative suffix cases.
A test failure reports a phase or closed error category. Do not log the
journal, decrypted data, private exchange or host material.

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

## Evidence and limits

| Test | Scope |
| --- | --- |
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
Administration, ongoing synchronization and migration remain separate
work in the [implementation plan](../../../docs/proposals/encrypted-transport-implementation-plan.md).
