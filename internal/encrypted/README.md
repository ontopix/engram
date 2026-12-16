# Encrypted transport

The experimental reference CLI uses the [scoped controller](controller/),
[public declarations](../pubkeys/) and [GitHub SSH and HTTPS adapter](githubgit/).
See the [operator guide](../../docs/scoped-encryption.md) and
[local rehearsal](../../tools/scoped/README.md). Every environment
uses the same key-pair format without a role field. The independent
laboratory protocol below has a different wire format.

## Draft.2 laboratory

This directory implements experiments for the
[draft.2 proposal](../../docs/proposals/encrypted-transport.md).
The [implementation plan](../../docs/proposals/encrypted-transport-implementation-plan.md)
defines the acceptance cases. Only generated test data belongs here.
The reference CLI rejects a mixed history.

## Reproduce a run

Start with the [native integration instructions](cloneflow/README.md).
The complete path uses macOS ARM64, system Git, pinned age executables
and a separately verified Ed25519 point checker. Some tests skip without
the explicit native opt-in. Check the names and results of the requested
tests before interpreting a successful package exit.

After a reboot, recover the source from the local Git commit. Verify the
tool paths and digests again before using the laboratory. A missing test
executable can be provisioned again. A missing trust anchor for an existing
controller requires independent recovery. Recreating an empty slot or
observing the same Git head cannot establish that all prior decisions,
exposures and restrictions have been accounted for.

## Where to look

| Question | Code and evidence |
| --- | --- |
| What does the outer repository contain? | [Signed records](wire/), [isolated Git objects](outergit/), [local bare transport](localbare/README.md) and [independent vectors](../../tools/encrypted-transport/README.md). |
| Who can read or sign? | [Hybrid age identities](ageprovider/EXPERIMENT.md), [signature profile](labsign/README.md) and [audited access history](access/EXPERIMENT.md). |
| How is readable history restored? | [Bundles](bundle/), [first publication](genesis/README.md), [acquisition journal](clonejournal/README.md) and [installation](install/README.md). |
| What survives a failed change of access? | [Policy preparation](policychange/), [administrative journal](adminjournal/), [private evidence](evidence/README.md) and [receipt recovery](receipts/). |
| What happens after a lost reply? | [Increment preparation](datapublish/), [data journal](datajournal/), [disk storage](journalstore/README.md) and [local integration](offlinepull/). |
| What limits the actions of each environment? | [Checkout permissions](bindinggate/), [decision holds](decisionhold/) and [private reads and exports](sharedview/). |
| How are migrations and concurrent writers exercised? | [Local pilot and migration rehearsals](../../tools/shared-pilot/encrypted.md) and [bounded measurements](../../tools/bench/encrypted.md). |

## Scope of the evidence

The [case-by-case inventory](READINESS.md) maps A–X to the experiments
and identifies the evidence still needed for a release decision.

The [integrated tests](cloneflow/README.md) use separate identities,
checkouts and journals on one cooperating host. The remote is a local
bare repository. The tests model a protected clock, private approvals,
independent comparison and external generation slots. Local files and
authorized exports contain readable data.

The evidence applies only to the tested profile and resource limits.
Real key custody, independent failure domains, the two-machine pilot,
large-history migration and release approval remain separate gates.
See the [release evidence checklist](../../docs/proposals/encrypted-transport-implementation-plan.md#7-release-evidence).
