# Deterministic clone synchronization

**Status:** Implemented in 1.0.0-rc.11; the CLI contract is authoritative

**Date:** 2026-12-14

**Normative status:** Non-normative design proposal

**Design baseline reviewed:** `5028e71` (1.0.0-rc.10)

## 1. Problem

Several agents, on different frameworks and machines, share one managed store
through one remote. Each has its own clone and writes to it. Until rc.10,
`commit` accepted locally only and `pull` and `push` were separate manual
steps, so:

- clones drifted apart, and divergence was found late, when a push was
  rejected;
- every agent had to follow a written convention ("pull before, push after,
  retry"), which agents apply inconsistently;
- two engram processes on one clone could overlap. rc.6 `pull` was observed
  to fail with `managed read changed concurrently: HEAD/ref` and, separately,
  to hang on a network step with no bound.

The goal is for engram itself to keep a clone synchronized with its remote,
deterministically and configurably, without weakening any existing guarantee:

- fetch and publication authority stay separate from local write authority,
  and a store can never grant them to whoever clones it;
- HTTPS credentials keep working exactly as in rc.6, and token values are never
  logged, printed, or persisted;
- publication stays fast-forward only; nothing is forced or rewritten; and
- whatever reaches the remote still passes `engram check --history`.

## 2. Decision and scope

1. A first-class `engram sync [REMOTE [BRANCH]]` repeats, up to a bounded
   number of attempts, the steps `pull` and `push` already define: observe the
   remote, integrate its accepted history like `pull`, then publish like
   `push`. A remote that moves during an attempt causes another attempt after
   a short backoff.
2. Automatic synchronization after `commit` is an explicit, per-clone grant
   kept in controller configuration outside every repository:
   `engram config sync grant|revoke|show`. `commit --sync` authorizes one
   invocation; `commit --no-sync` suppresses a grant for one invocation.
3. Conflicts stop synchronization before any publication. By default the
   clone is restored to its exact pre-sync state; `--keep-replay` leaves the
   pull replay for immediate resolution instead.
4. One advisory operation lock per clone serializes every engram command that
   changes the clone. Every network step is bounded in time.
5. `status` reports how far the clone is ahead of or behind the last observed
   remote tip, `pull --if-stale DURATION` skips the network after a recent
   integration, and `doctor` reports the grant and the lock.

The normative specification is unchanged. Synchronization performs only
transitions that [Git annex §7](../spec/annex-git.md#7-synchronizer-profile)
and Appendix B already define, and the rule that authority never travels with
store content is already in [core §8.5](../spec/README.md#85-trust-and-executor-conformance).
Changing the annex would also change its pinned digest and invalidate every
audit cache, for no semantic gain.

## 3. Options considered

### 3.1 Where the opt-in lives

| Option | Verdict |
|---|---|
| A file inside the store, such as `.engram/sync.yaml` | Rejected. Store content would turn on network access and publication for every clone. |
| Clone-local Git configuration (`engram.sync.*` in `.git/config`) | Rejected. Ordinary clones do not copy it, but any process that can write the repository, including a hook or a linked worktree sharing the configuration, could grant itself publication, and `include.path` can pull it from elsewhere. |
| Environment variables per invocation | Kept only for credentials, as today. As a grant it is invisible, easy to inherit by accident, and cannot be inspected with `doctor`. |
| **Controller registry outside every repository** | **Chosen.** Same model as hook trust: a file under the user configuration directory, bound to the clone's physical identity and to the exact destination. |

A grant binds:

- the store root and Git directory by canonical path and file identity, plus
  a random checkout identifier created in the checkout's own Git directory,
  so a different checkout placed at the same path, even one that reuses the
  old file-system identifiers, or a linked worktree, does not inherit it;
- the local accepted branch; and
- the exact destination: remote name, full remote ref, and URL.

Before every attempt, synchronization resolves the destination again and
fails closed with `destination-changed` when it no longer equals the grant.
A remote whose fetch URL and push URL differ is refused as
`split-destination`, both when granting and when synchronizing, because one
grant must authorize exactly one location.

### 3.2 Integrating before the commit (`pullBeforeCommit`)

Dropped. `pull` requires a clean index because the staged candidate declares
its own accepted base. Carrying a staged candidate across a fast-forward would
need a new synchronizer transition and its own preservation and recovery
rules. Committing locally and then synchronizing already rebuilds the change
on the latest remote state: a divergent local commit is replayed through the
same managed transaction, with hooks and validation run again. An agent that
wants to start editing from fresh state runs `pull --if-stale` first.

### 3.3 Exit codes

Protocol v1's four statuses are kept. A new integer per synchronization state
would break every client that maps statuses today. Instead, results carry a
closed `state`, a conflict carries a closed `stop.cause`, and errors carry a
new optional closed `error.reason`:

| Situation | Status | Machine-readable discriminator |
|---|---:|---|
| Published, or integrated and nothing to publish | `0` | `state: "synced"` |
| Nothing to do | `0` | `state: "up-to-date"` |
| Real conflict, or the result fails validation | `1` | `state: "conflict"` or `"rejected"`, `stop.cause` |
| Remote refused the update, or deleted the branch meanwhile | `1` | `state: "rejected"`, `stop.cause` |
| Network failure | `2` | `error.kind: "network"`, `error.reason` `auth`, `timeout`, or absent |
| Clone busy | `2` | `error.kind: "concurrency"`, `error.reason: "lock-busy"` |
| Remote kept moving | `2` | `error.kind: "concurrency"`, `error.reason: "retries-exhausted"` |
| Publication outcome unknown | `3` | `state: "indeterminate"` |

### 3.4 Conflicts

Synchronization never guesses. When the replay stops, synchronization
inspects it and reports the conflicting paths, the affected records, the
local source commit with its own subject line, the local and remote tips, and
the exact next commands. Then, by default, it aborts the replay through the
existing `pull --abort` transition. The abort checks that the resolution
draft is still exactly the one it inspected; if another process staged or
edited anything meanwhile, nothing is discarded and the replay is reported as
retained. `--keep-replay` skips the abort so an agent can resolve at once with
`add` and `pull --continue`.

### 3.5 Concurrency

| Option | Verdict |
|---|---|
| Rely on Git's own `index.lock` and engram's transaction locks | Insufficient. They protect single steps, not a fetch-integrate-publish sequence, and produced the rc.6 `changed concurrently` failure. |
| A lock taken only by `sync` | Insufficient. `commit`, `pull`, or `add` from another process could still interleave. |
| **One operation lock for every clone-changing command** | **Chosen.** |

The lock is an operating-system advisory lock (`flock` or `LockFileEx`) on
`<common-git-dir>/engram/sync/operation.lock`. The operating system releases
it when its holder exits, so a crash never leaves a stale lock. Commands wait
up to 30 seconds by default (`sync --lock-timeout` chooses another bound),
then fail fast with `lock-busy` and the holder's process, host, and command.
Read-only commands and dry runs do not take it.

## 4. Behaviour

### 4.1 One attempt

1. Require the clone to be idle: no active or interrupted replay, no pending
   pull transition, and no managed recovery. A replay's private branch must
   never be observed against, or published to, the remote. Then resolve the
   destination, from the granted remote and branch when a grant applies, and
   require it to equal the grant and the first attempt's resolution.
2. Observe the remote tip. If it equals the local tip, the result is
   `up-to-date`.
3. Integrate through `pull`: fast-forward, or replay local accepted commits
   with the same audit, hooks, and validation. A remote that moved during the
   fetch starts another attempt.
4. Reopen the store, which audits the final local lineage from scratch, and
   check the destination again.
5. Publish through `push`: conditional fast-forward only, with a lease on the
   observed remote tip. A remote that moved meanwhile starts another attempt.
   A branch that was seen and has since been deleted is never recreated.

Attempts are bounded by `--max-attempts` or the grant (default 3, at most 10).
The backoff starts at 200 ms and doubles up to 2 s, with ±25% jitter.

### 4.2 After `commit`

The grant is looked up before the commit runs, so a hook cannot grant or
revoke synchronization for the commit that runs it. Synchronization runs only
after a commit was created. Its result is reported in the commit's `sync`
member, and the commit stays accepted whatever synchronization reports. A
synchronization failure turns the commit's outcome into `issues`; an unknown
publication outcome turns it into `indeterminate`.

### 4.3 Observations and `--if-stale`

`pull`, `push`, and `sync` record the last observed remote tip, and the last
time it was fully integrated, in `<common-git-dir>/engram/sync/`. The record
is advisory: `status` uses it to report `ahead` and `behind` counts against
local objects, without network access, and `pull --if-stale DURATION` returns
`state: "fresh"` without contacting the remote when the selected remote was
integrated within `DURATION` and the current branch's audited lineage contains
the integrated tip. The record is shared by linked worktrees, so lineage, not
the record alone, decides.

`--if-stale` is worth adding because read-mostly agents otherwise either pull
on every session, which costs a network round trip and a history audit each
time, or never pull and read stale memory. It never mutates anything when
fresh, and it is still `pull` when stale: it requires the same network
authority and may replay local commits, which runs hooks, so it is not a
read-only command.

## 5. Security implications for the authority model

- **No authority from store content.** Nothing inside the store or its Git
  configuration enables synchronization. The grant lives in controller
  configuration, refuses to be stored inside the clone it authorizes, and is
  bound to physical identity, so copying or replacing a checkout does not
  carry it.
- **One exact destination.** A grant authorizes one URL and ref. Changing
  `remote.<name>.url`, adding a `pushurl`, or a hook rewriting configuration
  mid-run makes synchronization fail closed before publication.
- **Separate authorities stay separate.** A grant authorizes fetch and
  publication for one clone; it does not authorize hooks, which still need
  hook trust, or credentials, which still need `ENGRAM_HTTPS_TOKEN_ENV`.
  Hooks run during a replay never receive the token.
- **Credentials unchanged.** Synchronization uses `pull` and `push`
  unchanged. Grants, observations, results, and diagnostics never contain a
  token; URLs that embed one are already rejected. `doctor` does not print the
  URL at all.
- **History safety unchanged.** Publication is the existing conditional
  fast-forward with a lease. There is no force, deletion, or rewrite. Every
  published lineage has passed the complete local audit that `push` performs.
- **Bounded resources.** Each network step has a time limit, attempts are
  bounded, and the lock wait is bounded.

## 6. Delivery and verification

Delivered in two releases:

- rc.10 hardened the parts synchronization relies on: network time limits and
  non-interactive `ssh`, the `concurrency` classification of overlapping
  reads, a replay collision fix, and removal of the token from hook
  environments.
- rc.11 adds `sync`, grants, the operation lock, `--if-stale`, `status.upstream`,
  `error.reason`, and the `doctor` rows.

Integration tests use two managed clones of one bare remote and cover:
fast-forward synchronization, retry after a concurrent push, exhausted
attempts, a true conflict (nothing published, clean clone, status 1, JSON
report), `--keep-replay`, a concurrent change during abort, a conflict on a
later replayed commit, a remote branch deleted meanwhile, rejected HTTPS
credentials against a real HTTPS server, lock contention, grant isolation
from linked worktrees, destination drift, split destinations, a failed
synchronization after an accepted commit, and `--if-stale`.

## 7. Tradeoffs

- Replayed commits keep the message `pull` already gives them (`Replay <id>`).
  Synchronization reports the original subject in conflicts, but history
  readers see the bookkeeping message. Preserving the original message is a
  separate change to `pull`.
- The operation lock serializes clone-changing commands on one machine only.
  Clones on different machines coordinate through the remote's
  compare-and-swap, which is what the retry loop handles.
- Commands that change the clone now wait for each other for up to 30 seconds
  instead of failing on whichever lower-level lock they meet first.
