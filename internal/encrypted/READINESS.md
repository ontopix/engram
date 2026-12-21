# Draft.2 laboratory evidence

The scoped CLI has [its own rehearsal](../../tools/scoped/README.md).
The following inventory refers exclusively to the earlier laboratory
protocol. Its guarantees do not automatically apply to scoped transport.

This is a map of the local experiments for the
[acceptance matrix](../../docs/proposals/encrypted-transport-implementation-plan.md#5-acceptance-matrix).
A test name identifies a reproducible check. It conveys no release approval.
The [integrated checks](cloneflow/README.md) require opt-in on macOS ARM64.
Ordinary `go test ./...` excludes those paths. Record the revision,
provider versions, execution mode and actual results when reviewing a run.

## Evidence by case

| Case | Local evidence | Scope still to verify |
| --- | --- | --- |
| A | [Provider](ageprovider/EXPERIMENT.md), [strict signature checks](labsign/README.md) and `TestPrivateEvidenceIsNotDiagnosticOutput` | Production key custody, host process isolation and other platforms. |
| B | [Access tests](access/) check approval and proof consumption. [Wire tests](wire/) check exact bytes, signatures, parent and policy. | A deployed enrollment and independent trust channel. |
| C | `TestMembershipWriterRoles` exercises rejoining, promotion, writer key change and demotion. | The promoted writer prepares a private candidate. Publication under that role needs separate evidence. |
| D | [Bundle tests](bundle/) and `TestE4RoundTrip` compare inner history, both Git formats and restored bytes. | Large ranges beyond the lab budgets. |
| E | [Provider](ageprovider/) and [bundle](bundle/) tests reject truncated input, malformed parts, foreign objects and missing prerequisites. | Peak resource limits across provider and Git processes. |
| F | `inspectOuter` checks selected markers. [Pack inventory tests](outergit/) cover rejected handoffs and object separation. | Observe all bytes and diagnostics of the actual service adapter. |
| G | [Local bare tests](localbare/) and `TestPilotSharedHistory` race two real conditional updates in one local view. | Conditional updates, ref rules and receipt behavior on the intended service. |
| H | `TestE4RoundTrip` exercises fresh installation. [Install tests](install/) cover interruption, occupied paths and approval changes. | Isolated hosts with independently provisioned trust and keys. |
| I | `TestSignedRestrictionsSurviveFailedSuffix` and [receive tests](clonejournal/receive_test.go) retain restrictions across rejection. | Exercise these failure boundaries on the remote path. |
| J | `TestRevocationRace` checks both race orders, old-key exposure and rotation. | The receiver barrier is an explicit simulation. Git rejection alone cannot provide it. |
| K | `TestPilotDivergentViews`, [checkpoint checks](clonejournal/) and [conflicting receipts](datajournal/reconcile_test.go) cover local continuity. | Compare unequal-height verified forks across independent hosts and rehearse loss of all usable keys. |
| L | `TestWriterReplayRace` covers divergence, continuation and abort. S adds simultaneous publication. | Replay uses a separately provisioned managed writer with guard and identity. |
| M | `TestEncryptedIncrementLostAcknowledgment` and [journal tests](journalstore/) exercise uncertain transfers and restart. | Power loss and recovery spanning all controller stores. |
| N | `TestGuardedIncrementPolicyOnlyChange` and equal-tip writer checks exercise policy-only updates. | Deployed host scheduling and grant changes while offline. |
| O | [Decision holds](decisionhold/) and `TestGuardedAlreadySatisfiedReplay` protect existing and new work. | Serialization and protected decisions shared across processes and machines. |
| P | [Shared view](sharedview/) checks private output, export and refresh. `TestAutomaticGateClockRegression` checks dispatch. | Product entry points, diagnostics and host authorization. |
| Q | [Binding tests](bindinggate/) exercise replaced checkouts, ambiguous routes, side worktrees and grants. | Direct Git, older clients and stripped copies need enforced host boundaries. |
| R | [Plaintext cutover](cloneflow/cutover_test.go) checks the source locks, restores the backup and switches once. [Pilot recovery](cloneflow/cutover_recovery_test.go) reaudits D2 after a second interruption before enabling another writer. | Real job and grant retirement and recovery after a machine failure. |
| S | [Pilot](../../tools/shared-pilot/encrypted.md) checks two writers, a reader, an unapproved key and incompatible sibling views. | Authorized two-machine service pilot. The local reader joins with an existing grant. |
| T | [Bounded measurements](../../tools/bench/encrypted.md) include controls for cancellation and exact exhaustion on the third bundle. | Larger independent workloads and release budgets for time, memory, disk and transfers. |
| U | `TestSupersedeInterruptedPolicyRun` follows successive rejected releases through fresh key activation. | Independent closure of all actual dispatchers and retries. |
| V | `TestRestoreJointControllerAtUnchangedTip` and `TestRestoreUnpublishedAdmissionAtUnchangedTip` compare five journals with independent receipts. | External witness, reliable restore signal and recovery when the witness is also rolled back. |
| W | `TestCustodyRecoveryActivation` and [receipt recovery](receipts/) test lost replies and retained blocking after expiry. | Continuation under renewed real authority and independent custody. |
| X | `TestReplacementExpiredRoot` reissues exact original ranges and separates initial and final evidence. A failed transfer retains the recipient inventory. | The over-1-GiB case covers metadata only. Complete a real multi-range replacement and cutover under service limits. |

## Before any release decision

1. Reconcile this inventory with all [eight review findings](../../docs/proposals/encrypted-transport-implementation-plan.md#11-security-review-gates)
   independently. Record open failures, including incomplete or skipped
   native checks. Recheck the [independent vectors](../../tools/encrypted-transport/README.md)
   against the actual selected signature profile. The lab restricts both
   public keys and signature points to a narrower domain than draft.2.
2. Run the [migration and pilot procedure](../../docs/proposals/encrypted-transport-implementation-plan.md#6-migration-and-pilot-runbook)
   with independent trust domains after explicit authorization. Preserve
   private evidence and keep ordinary access disabled during uncertainty.
3. Review [release evidence](../../docs/proposals/encrypted-transport-implementation-plan.md#7-release-evidence)
   before connecting the encrypted path to the CLI or changing the status
   of the protocol. The current CLI continues to operate on plaintext stores.
