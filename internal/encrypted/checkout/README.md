# Local E4 checkout experiment

Synthetic data only, on Darwin arm64 and Linux amd64 or arm64 in ordinary
builds. This package is independent of the CLI, network controllers,
signing, keys and journal storage. Both the staged and installed inner
repositories contain readable Git history. Protect both as plaintext.

## Controller contract

Hold the controller operation lock through these steps and recovery.

1. Complete ET §5 verification, including admission, every record and the
   current policy. Select the **last** received data range for the approved
   checkpoint and pin its operation ID and complete `bundle.Range`. The
   host independently selects the absent destination and the full local
   branch, for example `refs/heads/team/accepted`.
2. Call `Stage(ctx, received, expected, destination, branch)`. It returns
   `(*Prepared, error)`. Only a received `*bundle.Verified` from
   `bundle.Codec.Verify` with that exact range is eligible. A local
   export, zero value or arbitrary object reader cannot be installed.
   The bundle advertisement has no say in branch selection.
3. Save `p.Receipt()` in the protected external journal with the
   destination, branch, expected range, operation and authority binding.
   Persist intent and revalidate authority, destination, freshness and
   checkpoint immediately before `p.Install(ctx)`. Use a context deadline
   no later than the authorization expiry. Keep the decision stable through
   the move. Only the controller can tell whether a valid prefix is current.
4. Call `p.Install(ctx)` once. Success means a complete local directory was
   installed and its parent synced. Record integration separately. On any
   pre-install rejection or failed attempt, call `p.Abort(cleanupCtx)` with
   a fresh bounded context and check its result. Abort is harmless after a
   move. Copies of the handle share the same state.

There is no endpoint, upstream, grant, guard launcher, sync state, key,
operation record or journal in Git. Neither a checkout nor a receipt conveys
authority to synchronize. Keep the checkout isolated from product workflows.

## Exactness and safety

The raw lineage walker reads a bounded copy of the complete verified
closure, including pre-base objects of incremental ranges. A fresh private
sibling uses an empty Git template. The E4 laboratory uses loose objects.
The scoped CLI uses `StageScoped` and locally constructs full-object Git
packs from the audited closure. It groups objects with a 24 MiB target,
checks each pack against the physical file limit and validates the index
with the system Git. Incoming pack bytes never become the local database.
The allowlist includes the exact generated pack names, their SHA-256
digests and their indexes. The first receipt seals both the packs and
the index bytes. Existing receipts for loose checkouts remain verifiable.
Git reads the working index from the tip with filters disabled and creates
a single local ref. Exclusive filesystem creates reproduce regular files and executable
bits from the tree. Empty subtrees that cannot round-trip through the
index, aliases, links, special files and unsupported capabilities fail
closed. No borrowed database or historical hook is needed.

An allowlist covers every directory and file including Git administration.
The audit checks local configuration, all object frames (including any
unreachable objects), the full index listing, file bytes and modes, HEAD,
the exact ref and repository topology. Every installed object is
compared with the transition-verified inventory. Recovery without a
live inventory rebuilds it with the rolling history validator. The
current presentation is checked independently at the expected tip.
A SHA-256 digest binds the destination, physical parent, private sibling
name, every entry's physical identity, permissions and contents before
and after the audit. Installation rechecks that evidence without invoking
Git on mutable staging. Files and directories are synced bottom-up.
`fsatomic.RenameNoReplace` publishes the sibling in one exclusive move.
There is no copy or overwrite fallback, including for an empty target.

Use an absolute, clean, symlink-free path in an existing controller-owned
0700 directory on a local volume outside repositories. The parent and
its ancestors must contain neither `.git` nor `HEAD`. Resolve macOS
temporary-directory aliases before selecting this parent. Use an absent,
non-hidden destination name other than HEAD. `DestinationID` and
`VerifyInstalled` accept absolute paths of up to 1,024 bytes. Allow room
for the staging sibling and Git paths within the OS limits.

The controller must protect the path, ancestors, ACLs, environment and
Git executable from other writers. The
stage holds an advisory directory lock. Identity checks detect replacement,
but cannot exclude a hostile process with the same OS privileges racing a
path-based Git operation or rename. Keep the process free of credentials
and enforce host resource quotas. The shared Git readers strip Git and
Engram overrides and inherit other ordinary process variables. Set a
private temporary directory and a stable, trusted PATH before preparing
any bundle. Shared helpers must resolve Git to `/usr/bin/git` or, on Darwin,
`/Library/Developer/CommandLineTools/usr/bin/git`. Direct invocations use
the latter on Darwin and `/usr/bin/git` on Linux. Git must support
`--no-lazy-fetch`.

Linux requires `statx` birth times, directory locks and sync, and
`renameat2(RENAME_NOREPLACE)`. The host check admits the ext family, XFS,
Btrfs, tmpfs and overlayfs when the required capabilities are available.
Use trusted local backing storage. Missing birth times fail closed because
device and inode numbers alone can be reused.

## Recovery and failure

`Error` values carry only categories. Keep receipts and associated evidence
private. `ErrCanceled`, `ErrLimit`, `ErrInvalid`, `ErrCapability` and
`ErrChanged` stop the attempt. A failed install cannot be retried on the
same handle. Once the move wins, the parent sync runs even if canceled.

- `ErrUncertain` means the move may be visible. Keep the journal and
  reconcile the target independently. Never infer success from existence,
  overwrite it, or delete it on rollback.
- After process loss, `Discard(ctx, destination, receipt)` can only remove
  the exact, unlocked, unchanged private stage. Use the original trusted
  journal receipt. There is no resume or install from disk. Reverify from
  scratch for a new attempt.
- Missing, changed, busy or unjournaled staging and `ErrCleanup` require
  private reconciliation. A crash before receipt persistence can leave
  such a sibling. Never sweep by prefix. Cleanup checks identities and
  removes enumerated entries individually. Deletion cannot guarantee
  physical erasure.

Checkout uses `bundle.ScopedLimits()` for per-snapshot reads and
expansion. With a private history workspace, the scoped CLI accounts
for historical packs separately from the 512 MiB reservation for the
checkout and ordinary administration. A larger reservation must fit
within 1/16 of free space on the actual destination filesystem. The
reader compares Git's object stream as it arrives, including every
header, body and final separator. It rejects extra and missing IDs.
The limits remain 32 MiB per physical file, 32,768 entries, 128 levels
and 1,024 bytes per relative path. Preparation and verification of the installed range
have a five-minute deadline each. Shorter caller deadlines still apply.
The other checkout operations have a one-minute timeout. Failed preparation
gets a separate bounded cleanup attempt. In-memory validation, external
Git and filesystem I/O also need host CPU, memory, disk and time controls.
The sync barriers assume filesystem support and do not establish hardware
power-loss behavior.

Run `go test -count=1 ./internal/encrypted/checkout` and repeat with
`-race`. Tests use generated histories from `examples/minimal` and a
recording bundle provider. They exercise local reconstruction and failure
boundaries only. They make no cryptographic or end-to-end enrollment claim.
