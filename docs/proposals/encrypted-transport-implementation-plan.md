# Implementation plan for encrypted Git transport

| | |
| --- | --- |
| Status | Proposed work, no encryption support in the baseline |
| Revision | 2026-12-14 |
| Baseline | `9b6ab23` · 1.0.0-rc.12 |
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
| Host state | [syncstate](../../internal/syncstate/), [fsatomic](../../internal/fsatomic/), [lease](../../internal/commands/lease.go) | Separate advisory observations from durable trust floors, key handles and pending intents. Use versioned, locked, crash-safe controller storage outside both repositories. |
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
| `engram push vault main --create-encrypted` | Explicit initial publication to an independently approved empty destination. Publish the genesis pair atomically and verify it. |
| `engram access request --role reader` | Local only. Export the proposed public material and channel. No approval or automatic publication. |
| `engram access challenge`, `engram access prove` | Local administrator and applicant steps. Exchange the bounded request, challenge and proof out of band. |
| `engram access approve`, `engram access revoke`, `engram access rotate`, `engram access renew` | Local administrator steps against an exact reviewed checkpoint. Preview the change, then prepare one signed policy artifact with explicit approval. |
| `engram push vault main --policy FILE` | Publish only the previously approved policy against its exact parent. A data writer role cannot sign a policy. |
| `engram access invite` and `engram clone --invitation FILE PATH` | Create public bootstrap evidence locally after verification. Acquisition validates the independent trust pin and enrollment before installing the readable checkout. |
| `engram access list` and `engram access recover` | Local inspection and explicit offline recovery on a trusted host. No private material in normal output or automatic publication. |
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
and verification state. The outer checkpoint advances even on a policy-only
change. The observed and integrated inner tips can differ.

Propose an opaque base with a distinct version prefix and a digest over
the complete protected decision context in [§7.4](encrypted-transport.md#74-shared-decisions).
Include the destination ID separately for the pre-network comparison.
Freeze canonical bytes and fixtures before exposing the grammar. Reject
cross-mode tokens. Preserve the plaintext `destination:commit` format.
Never emit private keys, decrypted packets, token values, raw helper errors,
credential-bearing URLs, member lists in routine status, or paths and
messages from private commits in transport diagnostics.

| Outcome | Proposed mapping to the [existing envelope](../cli/README.md#3-json-protocol-and-exit-status) |
| --- | --- |
| Verified successful operation | 0. Distinguish accepted locally, observed, integrated and confirmed published. |
| Completed audit with findings, ordinary replay conflict or definite publication rejection | 1. Retain the existing issue and rejected-candidate semantics. |
| Usage, capability, access denial, invalid policy, rollback, binding failure or guarded precondition failure | 2. Return an explicit reason and no fallback. Preserve existing `destination-changed` and `base-changed` behavior. |
| Incomplete validation or unknown publication outcome | 3. Preserve the intent when applicable. Never report success from a cached refresh. |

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
| E3 · Isolated outer transport | E0 | Git transport | F, G |
| E4 · First complete round trip | E1–E3 | Acquisition and verification | H, I |
| E5 · Lifecycle and recovery | E4 | Administrator workflow | B, C, J, K |
| E6 · Incremental synchronization | E4 | Synchronizer | L, M, N |
| E7 · Decisions and automated use | E5, E6 | CLI and host integrations | O, P, Q |
| E8 · Migration, pilot and release | E7 | Operations and independent reviewers | R, S, T and the complete matrix |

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
- Publish synthetic test vectors for genesis, incremental data, add, remove
  and rotate. Include exact record bytes, hashes, signatures, parent IDs,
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

Implement strict parsing and signing for the policy record binding both
files, an independently pinned invitation and the
[proof exchange](encrypted-transport.md#61-request-and-approval). Enforce
challenge expiry, bind both public keys and reject replay. Require
confirmation of the exact reviewed membership
difference. Test a host with multiple agents sharing one environment and
two independently revocable environments on one machine.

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

### E3 · Conditional publication in a separate repository

Use a synthetic signed record fixture and an isolated local bare remote.
Build the strict tree directly from permitted blobs and use deterministic
outer commit bytes. Verify all outgoing objects independently. Fetch only
the approved ref, bound transfers and reject unexpected advertisements,
rewrites, untrusted redirects and missing established branches.

Reuse the exact expected-ref comparison pattern in
[the current publisher](../../internal/syncflow/push.go). Require a direct
child before attempting the conditional update, and absence for genesis.
Treat a changed expected value as rejection. Test the transport without any
access to the inner repository. Give it only the credentials it needs to
contact that one service.

### E4 · Prove a complete encrypted clone

Join E1–E3 with an existing valid synthetic managed store. Acquire the
operation lock, capture its exact local state, prepare the first signed
policy and data records and publish them as one ref creation. Read back
the exact pair. Destroy the test's disposable acquisition cache and prove a
fresh environment can restore from the transport, authenticated invitation
and its own key.

Implement [verification order](encrypted-transport.md#5-receiving-and-verifying-a-branch),
the protected checkpoint, denial marker and separate integration evidence.
Use crash-safe installation and existing checkout safety checks. First
prove a clone in the original environment, then exercise a second environment
using test enrollment. Refuse an arbitrary nonempty destination.

**Demonstration.** Original and reconstructed managed head, every reachable
object, audit findings and readable files match. Opening the outer checkout
alone reveals none of the synthetic private markers.

### E5 · Administration, expiry and disaster recovery

Enable explicit requests, approvals, role changes, revocation, rotation,
renewal and recovery. Keep review and local signing distinct from network
publication. Reject stale administrative approvals after any intervening
record. A new member opens only the latest ring to verify history. An
administrator can recover with the offline custodian without giving
normal writers administrative authority.

Exercise expiry, backup loss, compromise response and independently
verified checkpoints on a restored controller. Verify that a revoked
environment remains blocked even if subsequently shown an older valid
branch. Measure unchanged data blobs and correct epoch coverage across
admissions and rotations.

### E6 · Ordinary synchronization and uncertain outcomes

Thread the typed observation through push, pull and bounded synchronization.
Do not pass an outer commit ID to the inner comparison, fast-forward or
replay functions. Reuse disjoint replay, retained conflicts, continuation
and abort. Re-evaluate the active policy at every attempt, including the
equal-inner-tip path. Refuse pending recovery and active replay before
any unauthorized network step.

Write a durable intent before transfer. Exercise termination between each
journal write, transfer, acknowledgment, verification and local promotion.
Reconcile by exact candidate membership. Use the existing separation between
remote ambiguity and local reconciliation. Keep unconfirmed local commits
available after any failure. While a response remains ambiguous, allow only
explicitly authorized observations for reconciliation. Block new uploads.

### E7 · Shared reads, guarded writes and compatibility

Implement the new evidence through offline shared read, refresh,
explicit plaintext export, status, guarded sync and post-commit opt-in.
A cached observation answers only a historical question. A freshness
shortcut cannot authorize a publication or substitute for refresh.
Invalidate guarded bases on any policy-only change, destination change,
branch replacement or missing evidence. Keep guarded publication isolated
from automatic grants and retries.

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
| A | Generate identities for two environments and the offline custodian. Inspect logs, subprocess inputs, exported files and error output. | Independent roles and keys. No secret reaches a store, Git process, agent output, log or ordinary receipt. |
| B | Submit an unapproved public key, alter the directory or ring, substitute the writer key, replay a proof or replace the root. | Each attempt fails. A subsequent honest write uses only the last approved epoch, or stops on an invalid branch. |
| C | Approve B after several epochs. Try a reader signature, then promote, demote and replace the signing key. | One policy record per change. B opens the entire history. Only current writers publish. Old signatures still verify. |
| D | Round-trip full and incremental bundles with both inner object formats, another branch, ignored files, stale local objects, attachments and deleted paths. | Exact accepted IDs and bytes. Nothing outside the authorized range travels. |
| E | Truncate a stream, reorder parts, change an authenticated field, duplicate a member, exceed a limit, add a hidden object or omit a prerequisite. | Reject before acceptance. No partial export, prompt, hook execution or fallback. |
| F | Inspect outer trees, Git packs and transfers with unique synthetic path, body, binary, schema, author, message and inner ID markers. | Only the permitted outer structure and ciphertext are present. No marker in any uploaded object, including rejected transfers. |
| G | Race two conditional updates, replace a destination, inject ambient Git settings, delete the branch or start against an occupied repository. | At most one child wins. No forced update, implicit recreation, redirection or plaintext fallback. |
| H | Clone from a clean home with the approved invitation. Repeat with missing, mismatched and repository-supplied trust. | Only independent trust plus an authorized private identity yields a readable, fully audited clone. |
| I | Supply a correctly signed encrypted lineage with an invalid intermediate transition and a valid final snapshot. | Reject the lineage without rerunning historical hooks or installing a partial checkout. |
| J | Remove B during a pending upload, rotate recovery, replace a lost key and restore with offline custody. | B keeps old material only. No accepted descendant uses the obsolete epoch. Recovery alone cannot authorize a member. |
| K | Serve stale policy, equal-height fork, higher fork, expired history or old backup. Lose the last usable key. | Enforce checkpoint and denial state. Block unsupported freshness claims. Require independent recovery or report unrecoverable history. |
| L | Two writers race on disjoint notes and on the same path. Retain, resolve, continue and abort a replay. | Bounded attempts. Exact conflict behavior and preservation of local changes. No publication during active replay or recovery. |
| M | Lose the response before and after acceptance, including during policy changes. Crash after dispatch and before persisting a receipt. | Reconcile the exact attempt once. No duplicate data or policy operation. Unknown stays unknown. |
| N | Change only membership while inner tips match. Move the policy during an attempt. | Re-evaluate authorization and the outer base. A revoked writer cannot publish using a quick path. |
| O | Use an earlier guarded base after a policy change, remote deletion or ordinary write. Mix encrypted and plaintext bases. | Fail without integrating, replaying or retrying. No remote update. |
| P | Run offline and refreshed shared reads, explicit plaintext export, local acceptance and opt-in automatic sync with an unavailable provider. | Clear distinction between local and verified shared state. No hidden network request or rollback of accepted work. |
| Q | Recreate or move a checkout, alter an alias, drop state, reuse grants in a linked worktree, use old clients or omit age. | No inherited authority. Document the host boundary for direct Git or stripped clones. Existing plaintext workflows still pass. |
| R | Migrate an existing synthetic history, simulate a failed cutover, then restore from a clean environment. | One authoritative destination at all times. No automatic dual publication. Exact audited history survives. |
| S | Run two writing environments plus an independent reader, then repeat across two machines on an authorized test service. | All agree on the verified inner lineage and outer checkpoint. A fourth, unapproved identity cannot recover it. |
| T | Repeat with many epochs, a large attachment, large history, cancellation and exhausted resources. | Bounded failure, no partial acceptance and measured costs by phase. No historical data republished on admission. |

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
   Verify the independent root, recovery custody, access list, service
   permissions, limits and a local encrypted round trip. Measure the actual
   encrypted genesis size. Above the draft's 1 GiB limit, stop before upload
   and revisit the transport design. Never trim history to fit. Do not initialize
   the repository with a README or reuse a branch that held plaintext.
4. **Seed and independently verify.** Publish genesis conditionally.
   Reconstruct a fresh clone from the remote on another host. Compare the
   accepted tip, complete reachable objects, trees, transition audits and
   expected membership. Verify an unauthorized identity fails. Keep writes
   frozen while checking the result.
5. **Switch.** Record the new authoritative binding and trusted checkpoint.
   Remove old publication permissions, Git remotes, scheduled jobs and grants.
   Migrate each environment explicitly with a new invitation. Enable new
   grants only after verifying the correct binding and local permissions.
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
- Attach the independent security review, cross-implementation fixtures,
  complete matrix, controlled recovery drill, migration rehearsal and
  two-machine pilot evidence. A failed gate keeps the feature experimental.
  A review finding that changes the wire format requires a new draft ID and
  regenerated vectors before repeating the affected tests.
