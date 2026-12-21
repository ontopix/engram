# Implementation plan for encrypted Git transport

| | |
| --- | --- |
| Status | Historical laboratory plan. The reference CLI uses [scoped encryption](../scoped-encryption.md). |
| Revision | 2026-12-14 |
| Baseline | `9b6ab23` · 1.0.0-rc.12 |
| Target | `engram-encrypted-git/v1-draft.2` · replaces the experimental design reviewed at `13bb1c1` |
| Design authority for this work | [Proposed transport specification](encrypted-transport.md) |
| Current authorities | [Core](../spec/README.md), [Git annex](../spec/annex-git.md), [CLI contract](../cli/README.md) |

Jump to the [operator experience](#3-proposed-operator-experience),
[delivery sequence](#4-delivery-sequence), [acceptance matrix](#5-acceptance-matrix),
[migration runbook](#6-migration-and-pilot-runbook) or [release evidence](#7-release-evidence).

## 1. Target and scope

Deliver one optional way to share **the complete history of one memory**
through a dedicated GitHub repository. Each execution environment keeps a
readable managed clone. GitHub stores the encrypted publication log. A new
authorized environment can rebuild its clone without any existing host being
online. Ordinary synchronization requires no administrator.

The first useful demonstration is an offline round trip of a synthetic
store. The first release also needs independent enrollment, revocation,
recovery, concurrent writers, guarded decisions and a verified migration
path. An encrypted backup without synchronization does not meet that bar.

| Product decision | Engineering proposal to validate before release |
| --- | --- |
| Encrypt everything published, keep local Markdown readable | Separate inner Git and outer Git with encrypted version 3 bundles |
| One identity per environment | Native hybrid age recipients and distinct Ed25519 signing keys |
| Share one memory, including history, without rewriting it on admission | Epoch keys in a small multi-recipient ring |
| Repository write access cannot approve a new reader | Pinned administrator, independent fingerprint check, signed policy chain |
| Retain GitHub as the authoritative shared store | Exact-parent conditional updates, independently anchored checkpoints and receipts |

Excluded from this delivery are per-directory sharing, future-only grants,
server-side plaintext indexing, multiple administrators with a voting
threshold, distributed routine execution and generic encryption of unrelated
Git repositories. Local disk protection and permissions on model inputs
remain deployment responsibilities.

### 1.1 Security review gates

The findings below are design inputs from the independent review of draft 1.
The proposed changes still require implementation, testing and independent
review. Each row links to the rule and the [acceptance cases](#5-acceptance-matrix)
that determine whether it holds.

| Finding | Required design change | Cases |
| --- | --- | --- |
| F1 · Failed admission | [Confirm a signed commitment before releasing keys](encrypted-transport.md#61-request-and-approval). Track possible exposure independently of acceptance. | B, F, J, M, N, U |
| F2 · Coherent rollback | [Anchor the whole controller state](encrypted-transport.md#71-freshness-and-rollback) or require independent reinstatement after restore. | H, K, Q, V |
| F3 · Incompatible views | [Distinguish local continuity from independent comparison](encrypted-transport.md#71-freshness-and-rollback). Stop on forks. | G, K, S, V |
| F4 · Historical reuse | [Enforce lifetime separation of key roles](encrypted-transport.md#31-independent-capabilities) during signing and verification. | A, B, C, J |
| F5 · Recovery deadlock | [Allow a restricted audit and verified handover](encrypted-transport.md#63-recovery-and-compromise) even without a continuing member. | H, J, K, M, W |
| F6 · Lost guard | [Preserve mode, authority and decision base](encrypted-transport.md#73-interrupted-publication) across all crash boundaries. | M, N, O, P |
| F7 · Emergency migration | [Replace the root using the original verified ranges](encrypted-transport.md#91-replacing-the-root-after-the-history-grows). | J, K, R, T, X |
| F8 · Private evidence | [Classify outputs by audience](encrypted-transport.md#23-information-handling) and keep invitations and conflict detail private. | A, F, H, P |

## 2. Boundaries in the reference implementation

### 2.1 Preserve existing behavior

- Keep [managed acceptance](../../internal/managedwrite/), raw inner reads,
  schemas, the Agent Protocol, hooks and replay semantics unchanged.
  A local commit completes offline. A separately authorized post-commit
  synchronization may fail without undoing that commit.
- Preserve the existing plaintext paths and rc.12 goldens. Require a deliberate
  encrypted binding. Do not select a mode by probing the remote, interpreting
  store content, testing whether a secret exists or retrying after an error.
- Keep the system Git executable. The [current dependency list](../../go.mod)
  is constrained. Start with standard-library Ed25519 and SHA-256 plus a
  reviewed, version-pinned native [age toolchain](https://github.com/FiloSottile/age)
  for encrypted mode only. No custom cipher, protocol reimplementation,
  implicit download or new Go module in the first experiment. Gate the choice
  on safe key handling, exact stanza support and cross-platform tests.
  If that boundary fails, resolve the dependency policy in design review
  before shipping. Keep plaintext installations usable without age.

### 2.2 Split local trust, transport and synchronization

The package names below indicate intended ownership. Add small internal
interfaces at the existing acquisition, observation and publication seams.
Keep one implementation of the inner audit, replay, operation locks and
local recovery.

| Area | Starting point | Change |
| --- | --- | --- |
| Destination selection | [remoteselect](../../internal/remoteselect/select.go), [transport](../../internal/transport/location.go), [syncgrant](../../internal/syncgrant/registry.go) | Resolve a controller-owned encrypted alias to the pinned URL and ref before invoking any Git network operation. Bind mode, channel, root, checkout and local branch. Reject split or rewritten destinations. |
| Host state | [syncstate](../../internal/syncstate/), [fsatomic](../../internal/fsatomic/), [lease](../../internal/commands/lease.go) | Separate advisory observations from protected checkpoints, freezes, guards, retirement history, key handles and release intents. Version and journal these outside both repositories. Include restoration evidence. |
| Key provider and codec | New internal encrypted transport packages | Isolate identity generation, proof, signing, strict wire parsing, encryption and verification from repository selection. Do not expose a generic agent-accessible signing or decryption endpoint. |
| Outer Git | [networkgit](../../internal/networkgit/context.go), [push](../../internal/syncflow/push.go) | Add an independent context with its own object format, object directory and config. Share only reviewed process and credential handling. |
| Inner objects | [gitraw](../../internal/gitraw/), [managedread](../../internal/managedread/), [incoming audit](../../internal/pullflow/audit.go) | Export the exact audited closure, decode in private quarantine, validate prerequisites and reuse the complete raw lineage audit before promotion. |
| Acquisition | [clone](../../internal/acquire/clone.go), [projectsetup](../../internal/projectsetup/) | Stage, verify and install a clean clone without overwriting an existing path. Require a trusted binding for reuse. |
| Synchronization | [pullflow](../../internal/pullflow/network.go), [syncflow](../../internal/syncflow/push.go), [clonesync](../../internal/clonesync/sync.go) | Pass a typed observation with separate outer and inner IDs. Integrate the validated inner tip. Compare and publish against the outer tip. |
| Shared evidence | [shared read](../../internal/pullflow/shared.go), [command result](../../internal/commands/shared.go) | Return a profile-specific guarded base, policy version, separate tips, verification state and redacted receipts. Keep offline and refreshed observations distinct. |
| CLI and permissions | [parser](../../internal/cli/parser.go), [network audit](../../internal/cli/network_boundary_test.go), [interface gates](../../internal/cli/interface_gates_test.go) | Update grammar, authority checks, help, contract and goldens together. Keep network verbs confined to reviewed entry points. |

**Critical isolation detail.** The current `networkgit.New` deliberately
uses the inner repository's object directory as an alternate. Its use for
ordinary plaintext synchronization is valid. Reusing it for the outer
connection could make plaintext objects reachable from the transfer process.
The new constructor accepts no inner Git directory. Before dispatch, verify
that the objects reachable from the outgoing tip are exactly permitted outer
objects. Disable alternates, object laziness, URL rewrites, templates, hooks,
config includes and ambient Git tracing. Do not pass inner paths, key
descriptors or key-provider configuration to Git.

Treat untrusted network input and private bundle handling as different process
boundaries. Route ciphertext across one boundary and verified inner object
references across the other. Keep plaintext quarantine outside both worktrees,
private to the host and subject to cleanup after crashes. Deleting temporary
files offers no guarantee of physical erasure.

## 3. Proposed operator experience

These are design sketches for review. **None of the new forms below is
available in rc.12.** The final grammar belongs in the CLI contract when
the corresponding implementation lands. Aliases such as `vault` are
controller bindings and do not install a Git remote in the plaintext clone.

| Proposed action | Network and authority |
| --- | --- |
| `engram identity init` or `engram identity show` | Local only. Generate or inspect this environment's public identity. Existing keys are never replaced silently. |
| `engram access init` | Local administrator ceremony. Bind a clean accepted store to a new channel, select the writer, recovery recipient and expiry, and prepare genesis. Require a verified independent recovery backup. |
| `engram push vault main --create-encrypted` | Create only the signed A1 commitment on the approved empty ref. Confirm it independently before the separate release. |
| `engram access request --role reader` | Local only. Export the proposed public material and channel. No approval or automatic publication. |
| `engram access challenge`, `engram access prove` | Local administrator and applicant steps. Exchange the bounded request, challenge and proof out of band. |
| `engram access approve`, `engram access revoke`, `engram access rotate`, `engram access renew` | Local administrator steps against an exact reviewed checkpoint. Preview the delta, prepare the ring in private custody and sign only the authorization commitment. |
| `engram push vault main --authorize ID` | Publish only the administrator's signed commitment against its reviewed parent. Record a pending freeze. Use an opaque local handle. |
| `engram push vault main --release ID` | Recheck the independently confirmed authorization, persist possible exposure and dispatch the matching signed policy. At creation this publishes P1 and D1 in one conditional update against A1. |
| `engram access invite` and `engram clone --invitation FILE PATH` | Deliver private bootstrap evidence to the intended recipient after read-back. Validate the independent trust pin and enrollment before installing the readable checkout. |
| `engram access list` and `engram access recover` | Private local inspection and recovery preparation only. A narrowly scoped verification instruction permits an explicit `engram shared --refresh` for isolated read-back. No live base, ordinary invitation, export or automatic publication. |

| `engram pull`, `engram push`, `engram sync`, `engram shared --refresh` | Reuse existing explicit authorities for the selected encrypted binding. Require verified writer status for publication. |
| `engram config sync grant` and `engram commit --no-sync` | A separate grant enables post-commit synchronization for this physical checkout and destination. The opt-out remains local. |

Use the same acquisition checks for declarative setup. Initially reject an
encrypted setup request without a preinstalled trusted binding. Do not let a
project file supply its own trust anchor. Identity, access preparation,
doctor and offline shared reads never perform implicit network operations.

### 3.1 Evidence and failures

For encrypted mode keep `read_commit`, `local_tip`, `observed_tip` and
`integrated_tip` as **inner** object IDs. Add typed transport evidence for
profile, channel, outer commit and record IDs, policy ID, revision, epoch
and verification state. The outer checkpoint advances even on an
authorization-only change. The observed and integrated inner tips can differ.

Report separate fields for the freshness check (`continuity` or `independent`),
authorization (`pending`, `confirmed` or `superseded`), release exposure
(`not-dispatched` or `possible`), and publication (`unconfirmed`, `confirmed`
or `unknown`). Use null for inapplicable fields. A confirmed A says nothing
about dispatch of P. A rejected or unknown P can coexist with possible
exposure. A pending A returns no usable base. Include the required next
action without naming a private recipient in transport logs.

Propose an opaque base with a distinct version prefix and a digest over
the complete protected decision context in [§7.4](encrypted-transport.md#74-shared-decisions).
Include the destination ID separately for the pre-network comparison.
Freeze canonical bytes and fixtures before exposing the grammar. Reject
cross-mode tokens. Preserve the plaintext `destination:commit` format.
Never emit private keys, decrypted packets, token values, raw helper errors,
credential-bearing URLs, member lists in routine status, or paths and
messages from private commits in transport diagnostics.

Enforce separate output paths for public material, private local results
and secret provider inputs. Local JSON, conflict resolution views and private
exports may contain requested inner IDs, paths and messages. Redact them
before any event reaches progress output, diagnostic logs, subprocess
errors, telemetry or uploaded test artifacts. Use opaque event IDs to
correlate records. Store invitations and verification instructions in
restricted, non-overwriting files with authenticated private delivery.
They never appear in a public issue or an untrusted checkout.

| Outcome | Proposed mapping to the [existing envelope](../cli/README.md#3-json-protocol-and-exit-status) |
| --- | --- |
| Verified successful operation | 0. Distinguish local acceptance, observation, integration and publication. Confirming A alone reports only the authorization step as complete. |
| Completed audit with findings, ordinary replay conflict or definite publication rejection | 1. Retain the existing issue and rejected-candidate semantics. |
| Usage, capability, access denial, invalid policy, rollback, binding failure or guarded precondition failure | 2. Return an explicit reason and no fallback. Preserve existing `destination-changed` and `base-changed` behavior. |
| Incomplete validation or unknown publication outcome | 3. Preserve immutable intent, guard, freeze and exposure evidence when applicable. Never report success from a cached refresh. |

Keep the existing special cases for local recovery and command-specific
results. Review changes to closed reason lists and JSON shapes explicitly.
Version the affected surface if existing consumers cannot distinguish
the new evidence safely. Do not allocate a core validation code for a
transport failure.

## 4. Delivery sequence

Each row is a reviewable increment. Merge behind an unavailable-by-default
experimental boundary until the adoption gate. Each exposed command change
ships with matching contract, help, text and JSON fixtures and changelog.
The letters in the last column refer to [acceptance tests](#5-acceptance-matrix).

| Step | Depends on | Owner by responsibility | Evidence to close |
| --- | --- | --- | --- |
| E0 · Protocol review | This draft | Standard and security reviewers | Agreed threat model, format, fixtures and dependency decision |
| E1 · Identities and policy | E0 | Host and cryptography | A, B, C |
| E2 · Inner package codec | E0 | Git storage | D, E |
| E3 · Isolated outer transport | E0 | Git transport | F, G, U |
| E4 · First complete round trip | E1–E3 | Acquisition and verification | H, I, V |
| E5 · Lifecycle and recovery | E4 | Administrator workflow | B, C, J, K, U, V, W |
| E6 · Incremental synchronization | E4 | Synchronizer | L, M, N |
| E7 · Decisions and automated use | E5, E6 | CLI and host integrations | O, P, Q |
| E8 · Migration, pilot and release | E7 | Operations and independent reviewers | R, S, T, X and the complete matrix |

E1, E2 and E3 can proceed in parallel using the same synthetic format
fixtures. E5 and E6 can proceed in parallel against E4. Keep ownership of
parser and command integration in one change stream. The protocol review
precedes any live key generation or use of a real memory.

### E0 · Freeze the experiment

- Track the scope in a feature issue per [CONTRIBUTING](../../CONTRIBUTING.md)
  before implementation. Agree on the boundary of a future optional annex,
  the full-history grant, expiry and recovery UX, supported hosts and
  draft compatibility policy. No changes to the active standard in this step.
- Review the [wire format](encrypted-transport.md#4-outer-wire-format) with a
  security reviewer independent from the implementer. Cover recipient
  substitution, malicious storage, signing-key separation, stale views,
  revoked writers, object injection, resource limits and accidental downgrade.
- Pin a reviewed age release and specification revision in test provenance.
  Confirm the actual hybrid stanza encoding, identity generation, public-key
  derivation, strict parsing, anonymous recipients, randomness, noninteractive
  behavior and key delivery on each target. Confirm the chosen verifier
  enforces the Ed25519 encoding and public-key checks in the proposal.
  Test [standalone key admission and uncofactored verification](encrypted-transport.md#41-primitive-encodings)
  separately on each supported toolchain. [The Go API](https://pkg.go.dev/crypto/ed25519#Verify)
  documents signature verification. Require distinct evidence for keys
  without signatures, including invalid points and small-order keys.
  Inspect every raw age stanza with explicit size limits. Summary output
  may omit stanzas, as documented for [age-inspect](https://github.com/FiloSottile/age/releases/tag/v1.4.0).
  Record exact binary and specification revisions, provenance, provider
  capability failures and evidence for each target. Do not silently add
  a module or implement a substitute cryptographic primitive.
- Exercise the [private evidence contract](encrypted-transport.md#34-private-controller-evidence)
  between independent peers. Fix each adapter's authenticated representation
  and role bindings. Reject changes to purpose, verifier, operation, scope,
  manifest or deadline, and test exact receipt redelivery. These host
  exchanges add no files or fields to the public wire format.
- Review the [draft 2 gates](#11-security-review-gates) against the full
  adversarial scenarios. Reject draft 1 and mixed transcripts. Require
  agreed exposure, supersession, restore, handover and output rules before
  freezing the bytes. Keep any experiment synthetic.
- Publish synthetic test vectors for A1/P1/D1, incremental data, add, remove,
  replacement authorization, complete custody change and rotation. Check
  the [target digest example](encrypted-transport.md#43-authorization-and-policy-records)
  and its invalid ciphertexts. Include exact record bytes, hashes, signatures, parent IDs,
  expected recipient access, bundle metadata and a negative fixture for each
  invariant. Make a second implementation reproduce the parsed results.
  Randomized encryptions compare by decryption and authorization, never by
  expecting identical newly generated ciphertext.

**Stop condition.** Revisit the draft if safe key delivery, canonical
verification or recipient restrictions cannot be met with reviewed
dependencies. No silent fallback to legacy recipients.

### E1 · Offline identity and policy operations

Build a provider for separate environment, writer, administrator and recovery
handles. Use protected OS storage or a restricted external key provider.
Where the provider requires an identity stream, use an inherited private
descriptor or equivalently protected OS channel. Suppress prompts, core
dumps where supported, inherited tracing and helper diagnostics containing
sensitive material. Never put secrets in command arguments, process
environment, the Git directory, store, reusable temporary files or receipts.

Implement the authorization target digest over the canonical file lines,
the two distinct signatures, private invitations and the
[proof exchange](encrypted-transport.md#61-request-and-approval). Bind each
proof to the role, current policy and candidate keys. Reject replay and
expiry. Require confirmation of the reviewed membership difference.

Build independent checks in the signing and verification paths for all
historical recipient and signing roles. Reject cross-role reuse in both
directions, previously retired identities, duplicate keys and public
recipients inconsistent with the recovered epoch identities. Record
abandoned key material in the controller retirement log. Test agents
sharing an environment and independently revocable environments on one host.

### E2 · Audited local import and export

Create a private inner packaging context with a single synthetic ref
at the audited tip. Export a full v3 bundle or an explicitly based
incremental bundle. Prove the reachable set independently of command
success, inspect pack contents including thin bases and run a complete
round trip with SHA-1 and SHA-256. Do not copy all refs or all local objects.

Stream the package through the age provider, split only the ciphertext,
verify signed lengths and enforce budgets before decompression. Stage
decryption privately until authenticated EOF. Import into quarantine
without network, checkout or hooks. Validate every recovered snapshot and
transition. Discard quarantine on error and reconcile abandoned staging
on restart. Never repair malformed input as part of acquisition.

Retain the verified source chain, its original bundle bytes and boundaries
under encryption. Support emitting one full and many incremental ranges
under new keys without repacking. Prove that fresh ciphertext fits at the
per-record limit and fail closed for an unavailable source range.

### E3 · Conditional publication in a separate repository

Use a synthetic signed record fixture and an isolated local bare remote.
Build the strict tree directly from permitted blobs and use deterministic
outer commit bytes. Verify all outgoing objects independently. Fetch only
the approved ref, bound transfers and reject unexpected advertisements,
rewrites, untrusted redirects and missing established branches.

Reuse the exact expected-ref comparison pattern in
[the current publisher](../../internal/syncflow/push.go). Require absence
only for A1. Check direct descent for later updates, with the exact P1/D1
pair as the sole two-commit advance. Check the actual outbound pack for A,
including unreachable objects. Prepare P in a separate private context.
The A publisher never sees P, the new directory, ring or bundle.

Validate the A target and deadline, pin its independent observation, then
persist the exposure marker before handing P to the network process.
Simulate losing each race and losing either acknowledgment. A negative
reply alone cannot clear exposure. Reject stale or substituted targets,
data during a pending authorization, and supersession without rotation.
Neither network context has access to the inner repository.

### E4 · Prove a complete encrypted clone

Join E1–E3 with a valid synthetic managed store. Lock and capture it,
publish A1 against absence, independently confirm its digest and release
P1/D1 against that exact A1. Verify the pair using the restricted initial
read-back path. Prove that A1 alone cannot install a store or authorize
data. Remove the disposable acquisition cache and prove a new environment
can restore from the transport, its private invitation and its own key.

Implement [verification order](encrypted-transport.md#5-receiving-and-verifying-a-branch),
the two freshness levels, denial and pending markers, protected time and
separate integration evidence. Test the actual restore boundary on each
platform. Use an external generation when available. Otherwise require
manual revalidation before returning a restored controller to service and
explain the undetectable rollback case. Use crash-safe installation and
reject an arbitrary nonempty destination.

**Demonstration.** Original and reconstructed managed head, every reachable
object, audit findings and readable files match. Opening the outer checkout
alone reveals none of the synthetic private markers.

### E5 · Administration, expiry and disaster recovery

Implement the [two-phase administrative workflow](encrypted-transport.md#61-request-and-approval)
for all changes. A journal distinguishes approval, possible disclosure and
verified activation. Pause writers and account for in-flight transfers.
Persist the hold when P fails, even after a definitive ref rejection.
Require a transfer closure record before abandoning a release. Exercise
several successive authorizations against the same accepted epoch. Track
every discarded target and every potentially delivered key fingerprint,
including multiple keys for the same proposed epoch. Verify the replacement
rotation before publication resumes. An interrupted creation uses a new
destination after reconciliation. No historical bundles change on a grant.

Exercise [restricted recovery](encrypted-transport.md#63-recovery-and-compromise)
with an expired policy, no remaining ordinary key holder and a replacement
custodian. Require independent anchoring, offline decryption custody and
separate administrator approval. Check that the isolated audit cannot
authorize normal reads, publication or export. Use a single-purpose
instruction for the incoming verifier. Receive its authenticated confirmation
of the exact new checkpoint before issuing invitations. Preserve the final
working backup and freeze on an ambiguous or unverifiable handover.
Atomically consume the instruction and persist the authenticated receipt.
Recover a lost response by returning that receipt. If the policy has since
expired, verify historical completion and require restricted renewal before
resuming.

Rehearse restoring every controller file, including the clock evidence, to
a mutually consistent earlier version. Reconcile all outstanding intents,
exposures, retired keys, consumed proofs, protected decisions and denied
revisions against independent local evidence before issuing fresh grants.
Include restoration with identical remote heads but different obligations.
Retain the restrictive evidence for a valid administrative prefix even
when a later inner audit fails. Never install a partially verified tip.
Exercise two independently authenticated views of the same ancestor.
Incomparable views suspend automated operation.

### E6 · Ordinary synchronization and uncertain outcomes

Thread the typed observation through push, pull and bounded synchronization.
Do not pass an outer commit ID to the inner comparison, fast-forward or
replay functions. Reuse disjoint replay, retained conflicts, continuation
and abort only when the protected-range check allows it. Refuse replay
that would transform a held range, including the already-satisfied case.
Re-evaluate the active policy at every attempt, including the
equal-inner-tip path. Refuse pending recovery and active replay before
any unauthorized network step.

Persist [the full intent](encrypted-transport.md#73-interrupted-publication)
and exposure state before dispatch. Interrupt before and after each journal
write, transfer, acknowledgment, verification and promotion. Verify mode,
authorization limits, guard, freshness requirement and exposure state after
restart. An unchanged parent or a provider error cannot establish that no
material left custody. Reconcile exact candidate membership and require
independent evidence for outstanding transfers. Block new uploads while
uncertain. Preserve all accepted local commits. Bound automatic retries
to ordinary data with a proven outcome and unchanged authority.

### E7 · Shared reads, guarded writes and compatibility

Implement the new evidence through offline shared read, refresh,
explicit plaintext export, status, guarded sync and post-commit opt-in.
A cached observation answers only a historical question. A freshness
shortcut cannot authorize a publication or substitute for refresh.
Invalidate guarded bases on any policy-only change, destination change,
branch replacement or missing evidence. Keep guarded publication isolated
from automatic grants and retries. Reserve the guard before making any
protected acceptance eligible for publication, then record its exact range
under the same lock. Test crashes on both sides of the ref update.
For a one-shot guard on an existing commit, check for unresolved attempts
and persist the exact hold under the operation lock before any network
call, including the first observation. Test later ordinary pushes, including
descendants and post-commit synchronization, until explicit review or verified
inclusion releases the hold. Test redaction of progress, errors and logs separately
from deliberately requested private conflict details and exports.

Make authority tests enumerate every network-capable path. Include
declarative setup, linked worktrees, relocated and recreated clones,
an inherited plaintext grant, unknown configuration, lost controller
state and invocation through an older client. An encrypted binding never
writes an inner Git push remote. Where local state alone cannot distinguish
a legacy checkout from a stripped copy, require a trusted launcher or
host egress control before treating that host as protected.

### E8 · Rollout and adoption

Complete §5, rehearse §6 and collect §7 evidence. Promote the reviewed
protocol into an independently statused annex only after maintainer
approval. At promotion use the repository's RFC 2119 conventions, update
the revision date, changelog, published specification metadata and
applicable fingerprints. Keep CLI flags and implementation details out
of normative text. Avoid changing the core, schemas or Agent Protocol
unless review identifies a separate semantic need.

Update the operator guide, release notes, CLI reference, capability output,
migration examples, distribution and verification instructions in the same
release as the implementation. Document any draft format incompatibility
and require an explicit conversion or a fresh experimental channel.

## 5. Acceptance matrix

All cases use generated data, isolated homes and disposable credentials.
Check positive outcomes and the absence of unauthorized changes to refs,
index, working draft, checkpoints, receipts and unrelated files. Repeat
failures after a process restart.

| ID | Exercise | Required result |
| --- | --- | --- |
| A | Generate keys for two environments and the custodian. Check inherited provider inputs, errors and each public, private and secret output class. | Keys and roles are independent. Secret material never reaches repositories, logs, receipts, agents or unrelated processes. |
| B | Submit an unapproved public key, alter the directory or ring, substitute the writer key, replay a proof or replace the root. | Each attempt fails. A subsequent honest write uses only the last approved epoch, or stops on an invalid branch. |
| C | Admit B after several epochs. Try a reader signature, then promote, demote and replace the writer key. Attempt cross-role and retired key reuse. | One A then one matching P per change. B verifies history. Only current writers publish. Historical collisions fail before signing and during validation. |
| D | Round-trip full and incremental bundles with both inner object formats, another branch, ignored files, stale local objects, attachments and deleted paths. | Exact accepted IDs and bytes. Nothing outside the authorized range travels. |
| E | Truncate a stream, reorder parts, change an authenticated field, duplicate a member, exceed a limit, add a hidden object or omit a prerequisite. | Reject before acceptance. No partial export, prompt, hook execution or fallback. |
| F | Inspect outer trees and all sent objects, including rejected transfers. Check path, body, binary, schema, author, message and inner ID markers. | Only permitted ciphertext and metadata. No proposed ring, directory or data in an A transfer. No private markers in ordinary diagnostics or public artifacts. |
| G | Race two updates, replace a destination, inject ambient Git settings, delete the branch or start against an occupied repository. | At most one child wins in a view honoring the expected parent. No force, implicit recreation, redirection or fallback. Compare divergent views under S. |
| H | Clone from a clean home with the approved invitation. Repeat with missing, mismatched and repository-supplied trust. | Only independent trust plus an authorized private identity yields a readable, fully audited clone. |
| I | Follow valid administrative changes with a signed, invalid intermediate transition and a valid final snapshot. | Preserve authenticated restrictions. Reject the lineage without accepting a tip, installing a checkout or rerunning hooks. |
| J | Remove B during publication in both acceptance orders. Interrupt during the writer pause, rotate recovery and replace a lost key. | B cannot read new data under the next epoch. Distinguish exposure of prior in-flight bytes. Never resume until rotation verifies. Recovery alone cannot authorize a member. |
| K | Serve stale policy, equal-height fork, higher fork, expired history or old backup. Lose the last usable key. | Enforce checkpoint and denial state. Block unsupported freshness claims. Require independent recovery or report unrecoverable history. |
| L | Two writers race on disjoint notes and on the same path. Retain, resolve, continue and abort a replay. | Bounded attempts. Exact conflict behavior and preservation of local changes. No publication during active replay or recovery. |
| M | Lose the response before and after acceptance, including during policy changes. Crash after dispatch and before persisting a receipt. | Reconcile the exact attempt once. No duplicate data or policy operation. Unknown stays unknown. |
| N | Change only membership while inner tips match. Move the policy during an attempt. | Re-evaluate authorization and the outer base. A revoked writer cannot publish using a quick path. |
| O | Test guards established before acceptance and on existing work. Delete the branch, publish ordinary data or change policy. Lose a response and restart. Try descendant sync, divergent replay, already-satisfied changes and mixed-mode bases. | Reserve before acceptance or persist the existing range before first remote contact. No automatic retry, transformed range, downgraded guard or duplicate effect. |
| P | Run offline and refreshed reads, local acceptance, explicit export and opt-in sync with provider failures. Compare private conflict and recovery views with progress and diagnostic logs. | No hidden network request or rollback of accepted work. Sensitive paths and messages occur only in authorized private results. |
| Q | Recreate or move a checkout, alter an alias, drop state, reuse grants in a linked worktree, use old clients or omit age. | No inherited authority. Document the host boundary for direct Git or stripped clones. Existing plaintext workflows still pass. |
| R | Migrate an existing synthetic history, simulate a failed cutover, then restore from a clean environment. | One authoritative destination at all times. No automatic dual publication. Exact audited history survives. |
| S | Run two writers plus a reader, then repeat across two machines on an authorized test service. Separately model valid divergent views with a common ancestor. | Participants converge on an honest service. A fourth, unapproved identity cannot recover data. The separate comparison detects forks and stops automation. |
| T | Repeat with many epochs, a large attachment, large history, cancellation and exhausted resources. | Bounded failure, no partial acceptance and measured costs by phase. No historical data republished on admission. |
| U | Interrupt A and P separately. Attempt several supersessions with a repeated earlier target and different candidate keys for one epoch. | Require transfer closure and independent comparison. Keep possible exposure, retire all abandoned fingerprints and hold data until a fresh rotation verifies. |
| V | Restore a coherent older controller with an identical remote tip but missing exposure, consumed proofs, withdrawn grants, denials and a held range. | Require outside evidence of local obligations. Invalidate old grants and block unreconciled work, including replay. Matching remote observations alone cannot release it. |
| W | Lose ordinary identities, replace the sole custodian, consume the instruction, lose the acknowledgment and restart both peers. Let the new policy expire. | Recover the exact authenticated receipt once without repeating handover. Require restricted renewal before live use or remain frozen with the backup. |
| X | Replace an expired channel above 1 GiB with lost source administration. Interrupt between ranges. Test a missing bundle and substituted final instruction. | Verify independent migration authority, separate initial and final receipts and all original ranges. No prefix can activate the target. Stop on missing evidence. |

For O, start with an accepted local commit, no prior hold and no pending
transfer. Request guarded publication. At entry to the first remote read,
verify the exact hold is durable. Interrupt that read before any upload
intent exists. Restart from disk and verify ordinary sync, automatic
publication and replay remain blocked. Repeat with a failed precondition.
Inject a hold persistence failure and an unresolved earlier attempt in
separate runs. Each must produce zero network calls.

For F, inspect **decompressed** Git objects and the outbound pack inventory,
including unreachable objects retained by the disposable receiver. Test the
scanner with a deliberately unencrypted positive control in a separate local
fixture. Marker absence alone cannot prove confidentiality. Also verify the
strict path and object allowlist, signatures, key isolation, process
boundaries and failed decryption with unrelated identities.

## 6. Migration and pilot runbook

### 6.1 Rehearsal

Extend the [shared-memory lab](../../tools/shared-pilot/README.md) with
three independent homes and a separate empty bare remote. A creates the
channel, B joins, A and B publish competing changes, C joins later and
verifies the entire history. Remove B, rotate, publish again, restore with
the offline identity and test a stale controller. Use a disposable fourth
identity solely for negative tests. Save redacted evidence and profile
versions. Never use an operator's real memory as the fixture.

Run U–X from fresh fixtures and after restart. Separate the authority
that authenticates checkpoints from the simulated Git service. Rehearse
a deployment without an external monotonic counter as well as a deployment
with one. Verify each report states which continuity checks actually ran
and records any unresolved exposure even when the branch never changed.

Run the same sequence on GitHub only with authorization for a dedicated
synthetic repository, specific branch, limited credentials and two
independent machines. Verify the actual service's conditional updates,
branch restrictions, object format, transport limits and recovery behavior.
Local tests cannot establish the external result. Plan capacity against
[GitHub file limits](https://docs.github.com/en/repositories/working-with-files/managing-large-files/about-large-files-on-github)
and [push limits](https://docs.github.com/en/repositories/creating-and-managing-repositories/repository-limits).
Fragmenting a ciphertext does not remove a total transfer limit.

### 6.2 Controlled cutover

1. **Inventory.** Identify the approved source branch, all writers, pending
   local commits, scheduled jobs, old remotes, grants, exposed secrets and
   recovery owners. Resolve divergence. Preserve unrelated work. Obtain a
   verified offline backup and test restoration.
2. **Freeze.** Stop automation and writes on every old endpoint. Require
   a clean dedicated migration clone, complete history audit and a recorded
   final inner tip. Abort if any writer or pending update is unaccounted for.
3. **Prepare.** Use a genuinely new, empty repository with neutral names.
   Verify independent trust, custody, access, capacity and a local round
   trip. Never reuse a branch that held plaintext. For an initial plaintext
   import, require a full first package within 1 GiB. If the source is
   already encrypted, use the original verified ranges in §6.3. Apply the
   size limit to each package separately. Never trim history to fit.
4. **Seed and independently verify.** Confirm A1 before releasing P1/D1.
   Keep the target closed to ordinary invitations, writes and grants.
   Transfer any remaining verified ranges in order. With a restricted
   verification instruction, reconstruct a fresh clone on a different
   host. Compare all accepted IDs, objects, audits, ranges, final tip and
   membership. Verify an unauthorized identity fails. Keep writes frozen
   until the complete destination has been independently confirmed.

5. **Switch.** Record the new authoritative binding and trusted checkpoint.
   Remove old publication permissions, Git remotes, scheduled jobs and grants.
   Migrate each environment explicitly with a private invitation pinned
   at or above the verified final checkpoint. Enable new grants only after
   verifying the correct binding and local permissions.
6. **Resume.** Accept and publish a reviewed change, verify it independently,
   then resume the remaining writers. Keep the old source isolated under
   the operator's retention decision. Handle previous plaintext disclosures
   separately. Publishing ciphertext cannot withdraw historical copies.

Before switching authority, a failed rehearsal leaves the old source frozen
and authoritative. Resume it only by explicit operator decision. After
switching, freeze on failure, reconcile receipts and recover from the last
verified encrypted checkpoint or create a new encrypted channel from a
verified backup. Never silently reopen the plaintext destination, delete
the only backup or discard later accepted work.

### 6.3 Replacing a compromised or exhausted channel

Follow [the segmented replacement procedure](encrypted-transport.md#91-replacing-the-root-after-the-history-grows).
Maintain a protected inventory of the original full package and incremental
ranges with their bases, tips, lengths and digests. Audit the source against
an independently selected checkpoint, including when its old signing root
is suspect. Never trust a replacement root supplied by that channel.
When expiry coincides with unavailable or suspect source administration,
prove independent owner authority for the exact audited prefix and target.
Keep ordinary access disabled. Missing authorization blocks migration.

Re-encrypt the same verified bundle bytes in fresh envelopes and preflight
the real sizes and service limits. Rehearse with a combined full export
larger than 1 GiB and near the control and epoch limits. Track each
confirmed range privately. On interruption verify exact inclusion before
resuming. Refuse an unavailable, reordered or substituted range. The last
verified source and backup stay protected throughout.

Use this path before an epoch or control limit prevents another rotation.
If already at the limit, freeze and prohibit reuse of retired keys. Keep the
new destination isolated until a separate verifier proves equality of the
entire inner lineage. Require distinct instructions and durable receipts
for initial P1/D1 and final verification, including when both tips coincide.
Bind the latter to the entire authenticated range manifest, count, source
checkpoint, expected destination and final inner tip. Only then complete
steps 5 and 6 of §6.2.

## 7. Release evidence

- Run repository checks, full Go tests, race detection, vet, relevant fuzz
  targets, dependency verification, CLI JSON and text goldens, network
  boundary tests, offline mode, examples and release packaging on supported
  environments. Exercise supported tool versions and refusal of missing or
  incompatible helpers. Include the plaintext suite without the age tools.
- Extend [the benchmark harness](../../tools/bench/README.md). Compare
  plaintext and encrypted clones of the same synthetic lineage. Record
  median and p95 elapsed time, peak RSS, temporary disk, object and process
  counts, upload and download bytes and phase timings. Cover initial clone,
  one-note sync, replay, guarded publication, grant, rotation and recovery.
  Vary history, attachment size, members and epochs independently.
- For a grant or removal, prove zero new data records and zero historical
  bundles uploaded. Report verification work separately from keyring
  generation. For data-only updates, require one current epoch recipient,
  independent of membership count. Record actual service limits and
  accepted performance budgets before release.
- Require evidence for all 24 cases A–X and a fresh independent review
  of each F1–F8 gate in §1.1. Test negative examples with two independent
  readers of the wire format. Document any residual limits on freshness,
  prior key delivery, backups and host isolation.
- Attach the independent security review, cross-implementation fixtures,
  complete matrix, controlled recovery drill, migration rehearsal and
  two-machine pilot evidence. A failed gate keeps the feature experimental.
  A review finding that changes the wire format requires a new draft ID and
  regenerated vectors before repeating the affected tests.
