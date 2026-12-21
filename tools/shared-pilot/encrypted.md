# Encrypted transport rehearsal

The [draft.2](../../docs/proposals/encrypted-transport.md) experiment uses
a disposable, local bare repository. The plaintext lab and its GitHub
commands operate on a different kind of repository. Never point them at
an encrypted destination. This checkout has no encrypted CLI or remote
adapter.

## Local runs

Use the [native setup](../../internal/encrypted/cloneflow/README.md#running-the-experiment)
on macOS ARM64. Verify the three executables and their pins again after a
restart. Use the repository root, an installed Go toolchain with cached
dependencies and Python 3.9 or later. Run one case at a time.

```sh
python3 -B tools/shared-pilot/encrypted.py pilot
python3 -B tools/shared-pilot/encrypted.py cutover
python3 -B tools/shared-pilot/encrypted.py replacement
python3 -B tools/shared-pilot/encrypted.py budget
```

Each invocation runs the selected native Go tests with the race detector,
caching of results disabled, and no Go toolchain or module downloads.
The runner accepts only a case name. It prints a single JSON result.
An exit code of zero requires a successful process, the named tests,
the required subtests and the package result. A skipped test, missing
opt-in or incomplete output fails the run. The report excludes test
logs, paths, private receipts, host configuration and identifiers. Keep
any detailed diagnostics in the private environment. Use the focused
Go commands in the [clone lab](../../internal/encrypted/cloneflow/README.md)
and [budget notes](../bench/encrypted.md) for diagnosis and timings.

| Case | What a local pass demonstrates | Limits |
| --- | --- | --- |
| S · `pilot` | Two independent writers contend for one parent. One wins, the other reconciles signed terminal evidence, replays its change and publishes the new suffix. The first writer catches up without resending. A fresh reader recovers all five inner commits. An unapproved key fails even with a borrowed invitation. | The reader was authorized in P1 and first acquired after D3. The second view uses an independently audited sibling from the losing packet. A single physical service retains one tip. |
| R · `cutover` | A four-commit source and its tested backup include a deleted attachment. A restricted verifier checks the restored history before an exclusive switch. A lost response is recovered once. A second writer is allowed only after an independent check of the first update. | Jobs, old credentials, host isolation and external trust slots are simulated. The source remains available for independent checks. |
| X · `replacement` | An independent owner authorizes restricted recovery of an expired channel after loss of its administrator. One or three original bundles are reissued. A missing range, interrupted prefix or substituted instruction cannot authorize cutover. A rejected release retains possible exposure for all recipients, including the custodian. | The test ends at eligibility. It retains the frozen source. Above 1 GiB only manifest lengths are tested. |
| T · `budget` | Admission and rotation advance policy without uploading old bundles. Each incremental data record uses one epoch recipient. A two-record budget exhausts at D3. The protected observation stays at D1 with four retained restrictions. Three records suffice for the same history. | Two epochs, a 256 KiB attachment and three pairs of clones of the same short history. Timings are local samples. |

The tests use separate generated fixtures. They do not model a continuous
deployment. The receiver's terminal attestation depends on its exclusive
synthetic dispatcher. A failed Git update alone cannot establish closure.
The fork test compares two authenticated children of the same pinned
ancestor, records a local conflict with the service offline and checks
that reconnecting does not renew automatic permission.

### Recovering the first write after cutover

The [cutover rehearsal](../../internal/encrypted/cloneflow/cutover_resume_test.go)
switches authority with both routes paused. Only the selected writer can
start the pilot. Its credentials are checked before the service is opened.
The host records the exact attempt and possible exposure before the first
update (D2) leaves the dispatcher.

The receiver accepts D2 and the writer loses the reply. The recovery
controller has read-only access. It checks the age identity and the
original operator, acquisition and publication journals before opening
the service. A missing anchor or the wrong identity stops the reader
before the first advertisement.

| Interruption | Recovery |
| --- | --- |
| The writer lost the reply after dispatch. | Keep both writers paused. Inspect the one recorded attempt without resending it. |
| The acquisition journal contains D2 but the publication journal still says `Unknown`. | Audit D2 again. Verify the operation, both parent links, the inner range and unique inclusion before recording the receipt. |
| The publication journal has confirmed D2 but the operator has yet to record the result. | Use the exact sealed receipt locally. A new service observation is refused for that attempt. |

A separate reader verifies D2 before the second writer can publish D3.
The old plaintext route stays retired throughout recovery.

These interruptions discard controller state in the test process and
reopen local journals with their original external slots. They provide no
evidence of durability during power loss.

## Two-machine pilot checklist

This is preparation for a separate, authorized experiment. Stop before any
external action until an approved remote adapter, independent review, two
isolated hosts, a dedicated new empty test repository, an exact ref and
limited credentials are available. Do not copy the synthetic host's trust
slots or local grants between machines.

1. Record the approved endpoint and root independently on both hosts.
   Check the actual object format, conditional update semantics, branch
   restrictions, limits and recovery arrangements. Use synthetic data
   exclusively. Keep the inner repository disconnected from the service.
2. On the first host, create the initial authorization against absence.
   Obtain independent confirmation before releasing the first policy
   and data. Check the update receipt and reconstruct the full history
   on a clean environment. Keep the original backup isolated.
3. Enroll a separate writer. Have both writers publish different accepted
   changes against the same parent. Confirm one inclusion and account
   for every possible transfer before replay. If an outcome is uncertain,
   freeze and retain evidence. Never infer exclusion from a stale parent.
4. Admit a later reader and verify the full history from its own empty
   environment. Compare raw reachable objects, index entries, bytes,
   inner audits and the outer checkpoint. Confirm the fourth identity
   cannot open the keyring or acquire a checkout.
5. Remove one writer, rotate and independently verify the next change.
   Check stale-controller refusal and restricted recovery with the offline
   custodian. Model conflicting views separately without rewriting the
   service's branch. Require durable blocking even during an outage.
6. Retain the protected inventories and redacted results separately.
   Record the checks actually performed, provider versions, transfer
   outcomes, resource measurements and unresolved exposures. Pause on
   any disagreement and require independent resolution. Revoke test
   permissions when closing the pilot.

See the [migration and release gates](../../docs/proposals/encrypted-transport-implementation-plan.md#6-migration-and-pilot-runbook).
A local pass grants no permission to use a real memory or publish data.
