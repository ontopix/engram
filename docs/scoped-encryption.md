# Scoped encryption in the reference CLI

**Experimental on synthetic data.** The CLI profile is `engram-scoped/v1`.
[The earlier whole-store proposal](proposals/encrypted-transport.md) describes
a separate laboratory protocol. Do not mix their repositories.

## What gets encrypted

A managed checkout holds readable Markdown, assets and Git history. A
second, dedicated repository holds signed publications. It never needs a
checkout of the memory. Authorization comes from the accepted files and
signatures. A grant to push Git objects cannot by itself add a new key.

Consider this store.

```text
.engram/pubkeys/a.pub
.engram/pubkeys/b.pub
README.md
notes/.engram/pubkeys/c.pub
notes/README.md
notes/one.md
notes/more/README.md
sibling/README.md
```

| Files | Effective keys |
| --- | --- |
| Root, sibling and their configuration | A, B |
| All of notes including more and the public declarations there | A, B, C |

Engram looks up the nearest scope for each file. A scope starts at a
directory where the inherited set grows. Content with the same scope
travels together. A change to `notes/one.md` does not create an individual
`one.md.age` object on GitHub.

1. The root keys receive a Git bundle covering the entire accepted
   history on first publication and a verified increment on each advance.
   The bundle contains the original objects, paths, authors and messages.
2. Each additional scope starts with a separate encrypted snapshot of
   its own regular files. Further publications include only new and
   changed files and the paths of deletions, bound to the exact previous
   snapshot. A change outside the scope sends a small encrypted reference
   with no file bytes. A new ancestor scope also gets a complete starting
   view of each descendant it can now read. A subtree export combines the
   historical pieces and strips the directory prefix. It contains no Git
   database.
3. Each box gets a fresh hybrid age data identity. Its private key and the
   active key history are wrapped for the effective public keys. At a
   window boundary the writer seals the preceding window under a fresh
   key and includes its encrypted bytes once. Each active grant points
   backwards to the preceding window. An admission can unlock old
   ciphertext without changing earlier Git publications. Subtree snapshots
   start when that scope first exists. A removed scope cannot supply an
   export for an arbitrary earlier layout.
4. The signature covers the destination, exact branch, channel, sequence,
   parent Git ID, previous signed record digest, new root list and digest
   of the complete framed payload. A first publication requires an independent
   public key and commit pin for new readers. Every successor must be signed
   by a member of the previous root, including a change that removes its
   own signer. Full readers compare the declared root with the reconstructed
   accepted tree at every step.

A and B can clone, edit and publish the full store. C can export `notes`
and its descendants. C cannot clone the complete history or publish a
partial checkout. Anyone controlling a root private key can change the
membership. A writer can deliberately copy sensitive text into a shared
file. Review descriptions, maps, references and attachments before adding
a key. Previously downloaded plaintext and keys cannot be recalled.
For the byte layout, see the [wire notes](../internal/encrypted/controller/README.md).

## Before running a trial

Use one environment per identity. Keep the environment home, provider
directory, exchange files and clone parent outside Git in directories
owned by the caller with mode `0700`. Use physical absolute paths with no
symlink components. On macOS resolve `/tmp` to `/private/tmp`. Keep the
unlock key outside the environment home, shell arguments and Git. The
private state and backup are authenticated ciphertext. Local checkouts,
exports and temporary reconstruction files contain plaintext.

Use the system Git in `/usr/bin` and a trusted private temporary directory.
Linux requires a recent Git with `--no-lazy-fetch`, local filesystem birth
times, `/proc/self/fd` and executable file descriptors. Provision the
[verified native age pair](../internal/encrypted/ageprovider/EXPERIMENT.md)
and [standalone Ed25519 helper](../tools/ed25519check/README.md). Their
directories must be private and executables must have mode `0500`. Check
the helper digest through a separate trusted channel. Run the trial with
generated data first.

```sh
umask 077
ulimit -c 0
export PATH=/usr/bin:/bin:/usr/sbin:/sbin
export ENGRAM_AGE_DIR="$private/age"
export ENGRAM_ED25519_HELPER="$private/ed25519check"
export ENGRAM_ED25519_SHA256="$approved_helper_digest"
tools/scoped/rehearse.sh "$absolute_engram_binary"
```

The [rehearsal](../tools/scoped/README.md) creates and removes a disposable
workspace. It exercises local Git services. It never contacts GitHub.
The [two-host pilot](../tools/scoped/github-pilot.md) requires its own
authorized, empty remote and two independently provisioned environments.

### If the first encrypted push stops

The CLI reports `capability` with exit status 2 when a required operation
is unavailable. Use the message to identify the failing stage. It omits
paths, key material and subprocess output. A successful identity creation
checks the age tools and private home. The first publication also exercises
the Ed25519 helper, Git history export, encryption and the transport.

| Reported stage | Check |
|---|---|
| Encrypted home or working storage | An owned private directory outside Git, exclusive locking and space for temporary files |
| Ed25519 initialization or verification | The approved digest, helper mode `0500` and its owned `0700` parent. Validation writes and executes a private copy there |
| Git history or local Git transport | System Git, private scratch space, directory locks and filesystem support for physical identities |
| age or keyring encryption | Both verified age executables, private file descriptors and disabled core dumps |
| GitHub SSH initialization | A local SSH agent socket and private temporary storage in the same execution environment |
| GitHub HTTPS initialization | A token provided by the named secret variable, trusted TLS roots and access to github.com on port 443 directly or through an explicitly selected proxy |

The local smoke test needs no SSH agent and makes no GitHub connection.
Keep an uncertain publication intact for reconciliation. Never retry by
changing the trusted digest or using a plaintext remote.

## Example with a dedicated store

Use a fresh, private managed checkout without remotes or other worktrees.
Keep its directory at mode `0700` and its refs loose. A restored local
store can contain standard Git packs with matching indexes and optional
reverse indexes. Before initial publication and during integration,
Engram verifies each local pack and index with system Git. The check can
be reused within one command after hashing the complete unchanged pack
and its indexes again. The local pack directory uses the host's history
budget, with the original 768 MiB allowance for small workspaces. Unpaired
files, links, promisor packs, auxiliary files and multi-pack indexes
block integration. Keep a verified offline copy before maintenance.

Choose separate absolute paths for `exchange`, `home_a`, `home_b`, `home_c`
and `clone_parent`. Create the homes and exchange directory with mode
`0700`. Each environment supplies its own independent 32 random byte
unlock key. In these examples `unlock_a`, `unlock_b` and `unlock_c` are
paths to disposable test inputs. Each command reads exactly 32 raw bytes
followed by EOF. Use a protected secret source for unattended use.

```sh
engram encrypted identity --home "$home_a" --out "$exchange/a.pub" <"$unlock_a"
engram encrypted identity --home "$home_b" --out "$exchange/b.pub" <"$unlock_b"
engram encrypted identity --home "$home_c" --out "$exchange/c.pub" <"$unlock_c"
```

Exchange only the public files over a channel where you can confirm
their fingerprints. An existing root member places the reviewed files in
the store, checks the effective set and accepts the proposed changes.
Check the entire index before committing. Use a store with `notes/`
already present and with its own map.

```sh
mkdir -p "$store/.engram/pubkeys" "$store/notes/.engram/pubkeys"
cp "$exchange/a.pub" "$exchange/b.pub" "$store/.engram/pubkeys/"
cp "$exchange/c.pub" "$store/notes/.engram/pubkeys/"
engram -s "$store" encrypted keys --path notes
engram -s "$store" add .engram/pubkeys/a.pub .engram/pubkeys/b.pub notes/.engram/pubkeys/c.pub
engram -s "$store" status
engram -s "$store" commit --key-home "$home_a" --no-sync \
  -m 'Share notes with environment C' <"$unlock_a"
```

For a local test set `remote` to an existing empty physical `0700`
directory reserved for the encrypted transport. For a separately approved
GitHub pilot use a new empty dedicated private repository. Choose the
transport independently in each environment.

| Transport | Exact value of `remote` | Authentication |
|---|---|---|
| HTTPS | `https://github.com/OWNER/REPO.git` | Set `ENGRAM_HTTPS_TOKEN_ENV` to the **name** of a secret variable injected by the host. |
| SSH | `git@github.com:OWNER/REPO.git` | Use a verified agent socket and host key. |

For example, when a secret manager supplies `MEMORY_TOKEN` to the Engram
process, the HTTPS environment uses the following settings.

```sh
remote=https://github.com/OWNER/REPO.git
export ENGRAM_HTTPS_TOKEN_ENV=MEMORY_TOKEN
```

The name of the token variable must match `[A-Z_][A-Z0-9_]{0,127}`.
Names beginning with `ENGRAM_` or `GIT_` and the name `LC_ALL` are
reserved. If a vault already uses a reserved name, map its value to
`MEMORY_TOKEN` in the private environment of the Engram process. Leave the
vault entry unchanged. The selector `ENGRAM_HTTPS_TOKEN_ENV` contains only
the name `MEMORY_TOKEN`.

Keep the token out of the URL, shell history, memory and agent messages.
Limit it to that repository and the required access. Keep the 32-byte
Engram unlock input separate. GitHub authenticates access to encrypted
objects. The local identity determines which bytes can be decrypted.
HTTPS needs no SSH agent. It refuses redirects and never falls back to
SSH. See the
[transport prerequisites](../internal/encrypted/githubgit/README.md).

If a host requires a proxy, point Engram at the **name** of the
host-authorized variable for each network operation. For example, when
the platform supplies `HTTPS_PROXY`, set the following alongside the
token grant in that environment.

```sh
export ENGRAM_HTTPS_PROXY_ENV=HTTPS_PROXY
```

For a lowercase variable use `ENGRAM_HTTPS_PROXY_ENV=https_proxy`.
The variable must contain an HTTP or HTTPS proxy origin. URLs with
credentials, paths beyond `/`, queries or fragments are rejected.
The proxy receives a CONNECT request for `github.com:443` and handles
GitHub name resolution. The client must be able to reach the proxy.
An explicit proxy selection disables direct fallback. A missing selection
uses the original direct route. Neither the proxy nor its selection
is stored in the repository or the encrypted home.

Engram verifies TLS inside the tunnel. A platform that intercepts TLS
using a locally trusted certificate could see the GitHub credential.
Review the host's trust policy before providing a token. Public discovery
alone does not demonstrate private repository access or permission to write.

Use the same owner, repository spelling, case, suffix and branch on both
transports. Existing SSH publications need no conversion. Each home keeps
its selected URL. To use a different transport, provision a separate
identity and home with an authenticated root and pin.

The first writer explicitly attests to the new destination with
`--new-empty`. Never select an existing plaintext repository. Keep the
source under exclusive custody until initialization completes.

```sh
engram -s "$store" encrypted push --home "$home_a" \
  --remote "$remote" --ref refs/heads/main --new-empty <"$unlock_a"
```

Send B and C the exact outer commit ID printed as `pin` and A's **original**
public file independently of the remote. Supply the authenticated copy
as `--root-key` in a private exchange directory. When omitted on first use
the local identity itself is the expected first signer. Each home binds
one remote and branch. Use a fresh destination below a private parent.

```sh
engram encrypted clone --home "$home_b" --remote "$remote" --ref refs/heads/main \
  --pin "$pin" --root-key "$exchange/a.pub" --to "$clone_parent/b" \
  --name "Test B" --email "b@example.test" <"$unlock_b"
engram encrypted export --home "$home_c" --remote "$remote" --ref refs/heads/main \
  --pin "$pin" --root-key "$exchange/a.pub" --path notes \
  --to "$clone_parent/notes-copy" <"$unlock_c"
```

Omitting both author flags installs a checkout for reading. A root member
with a provisioned writer makes ordinary managed local commits. Every
encrypted operation is explicit.

```sh
engram encrypted pull --home "$home_a" <"$unlock_a"
engram encrypted sync --home "$home_b" <"$unlock_b"
engram encrypted status --home "$home_b" <"$unlock_b"
```

To add or remove a pair, edit the corresponding `.pub` declaration and
commit the edit with `--key-home` as shown above. The operator unlocks
the initial root independently. Later changes require an identity in the
accepted root. An authorized hook cannot change the approved declaration
bytes. Ordinary edits use the usual local commit without any unlock key.
Review the effective set at the directory and its
ancestors. A child cannot remove an inherited key. Publish with
`engram encrypted push --home "$home_a" <"$unlock_a"`. A fresh publication
uses new data keys. A removed key retains access to any earlier publication
for which it received material. An old agent may have an in-flight packet
for the earlier set. Coordinate writers before removing a key.

## Incremental verification and upgrades

Upgrade every participant before publishing increments to a shared
directory. This experimental reader still accepts earlier full directory
snapshots and unpaged grants. The first grant rollover adds an encrypted
archive to the signed payload. Older binaries reject this extension.
Upgrade all readers and writers before crossing that boundary. Preserve a verified offline
copy and each environment's own home during an upgrade.

On a first clone, Engram validates every inner commit. It keeps adjacent
snapshots for transition checks and stores each reachable Git object once
in the verified inventory. The private home stores a sealed checkpoint
with the signed publication, validation rules, operation IDs, inventory
digest and commitments to the authorized key histories. Observing a new
remote commit alone never advances this proof.

On later commands the home can also contain disposable encrypted
`scoped-outer-*.cache` files. They bind the latest publication and its parent link
to the observed signed tip, destination, branch, initial signer, local
identity, helper pin and validation profile. A missing, damaged or stale
cache requires a cold observation from the retained pin. A cache alone
can never create or advance a pin. Budget up to one more copy of the
latest framed publication in the private home. Old caches are ignored.

With an exact cache hit, Engram still checks the live reference. An
unchanged tip requires no pack. For a newer tip, the receiver requests
the suffix, checks its ancestry and exact closure, authenticates every
new record and checks membership and overlapping key history. Local
Git objects are still read and hashed against the sealed inventory.
An exact match lets the controller check only the new inner transitions,
including the boundary with the previous snapshot. A missing proof,
changed rules or incompatible inventory requires cold verification.
Inconsistent local bytes block integration or publication.

Each command reads the local Git objects underlying a reusable proof.
For compact layouts the command can avoid expanding them again during
later checks of the same prefix. This requires identical SHA-256 digests
of the database before and after the verified read and again on reuse.
The digest includes config, object filenames and all pack, index and
loose object bytes. A new file, an unfamiliar layout, excessive cost or
an unavailable digest sends the checks back through the raw reader.
These shortcuts expire at command exit. A long local history can still
increase the duration of a routine sync.

During one CLI command, successive GitHub queries can reuse a private
SSH or HTTPS connection. Each Git service still checks the exact branch.
On an established branch the writer checks the advertised parent
before it records the handoff or releases the encrypted pack.
The server must enforce the same condition when applying the update.

Only `encrypted sync` can restart automatically. The basic budget is five
additional passes with randomized delays outside the checkout lock.
All passes require the same clean local head and fresh remote evidence.

- If another writer has already advanced the branch before handoff, the
  client can observe the newer branch without recording a pending transfer.
- If an ordinary data update was attempted and its sender closed within
  this command, the client can check the original candidate on a fresh
  authenticated read. Inclusion confirms the write, including when a
  successor is already present. A confirmation does not mean that the
  successor was integrated locally.
- If a different direct child won, the client verifies the incoming
  changes and current access again before integrating and building
  a fresh update. A changed set of public declarations stops this retry.
  The losing pack may have reached the service.
- A missing response alone, an unchanged parent or inconclusive evidence
  cannot authorize a resend. Keep the same home and use `encrypted recover`
  for a pending transfer left after the command exits. Creation, key
  changes, retained replay and incomplete installation require separate
  attention.

## Publishing accepted changes in batches

Use one writer per checkout and keep ordinary background synchronization
disabled. Each accepted local commit stays in Git, including when a worker
stops or the remote is offline. Keep the identity home with its sealed
checkpoint. For a service that can wake after a commit, check and drain
the accepted suffix in one explicitly authorized invocation.

```sh
engram encrypted status --home "$home_a" --queue <"$unlock_a"
engram encrypted sync --home "$home_a" --drain <"$unlock_a"
```

If three commits accumulated while the first request was being handled,
the next pass can publish all three in one conditional update. A second
drain against the same empty checkout leaves the remote alone. To watch
for more work temporarily, use a foreground worker with a bounded window.

```sh
engram encrypted sync --home "$home_a" --watch 2m <"$unlock_a"
```

The foreground worker admits batches for up to five minutes. It closes the
home and releases checkout locks between scans. Ref metadata can wake it
early. Every dispatch still needs a fresh authenticated inspection. The
worker may finish an admitted batch after its window and reports any
remaining work. It never schedules a future invocation. Use the normal
encrypted pull or sync to learn about other writers when you have no
local changes.

If the data queue outgrows one bundle, the worker can publish it in
several updates. It checks every transition and declaration before
selecting a prefix, then verifies each update separately. For example,
after two days offline a writer can send the first day's commits and
then the second day's commits without resetting the branch. A stop
between batches leaves the remaining commits in the same checkout.
Inspect the queue after any interruption and reconcile uncertain
delivery before starting another drain.

Only the worker may divide a publication. The selected intermediate
commit must leave all subtree projections identical to the last
published version. This prevents a temporary edit from reaching a
subtree reader solely because the queue grew. If that check fails, the
worker stops and preserves the queue. A single oversized commit still
requires operator attention. Keep a pending backup and the full local
checkout until the work is accounted for.

When many writers compete, a queued batch can keep going beyond the
five basic retries. A stale parent before handoff then requires verified
progress and a longer randomized delay. For an update attempted and
closed in this command, the worker can immediately check the outcome once.
It can prepare a fresh update only after proving a competing child won,
verifying unchanged declarations and integrating the winner. If it finds
its own update followed by another writer's change, it integrates that
change without sending a duplicate. Missing evidence leaves the attempt
pending for explicit recovery.

Each batch has at most sixteen publication attempts within the command's
ten-minute deadline. A final read can still settle the last handoff.
After a conflict, inspect `encrypted status --queue`. If it shows a
ready suffix, drain the existing commits without recreating the notes.
After resolving a replay offline, a `checkpoint` block calls for an
explicit encrypted pull before draining the queue.

A key change at any depth, even if later undone, needs manual review.
A different authenticated home image, a replay or an unresolved transfer
stops the worker. If a local edit races an operation, preserve the
checkout and inspect the queue again. A request still waiting to be
written belongs to the calling agent until it creates a local commit.
Keep source identifiers and a durable request inbox if that gap matters.
Only accepted commits are durable in this queue. A lost checkout can
still lose unpublished work. Keep a separate offline backup of pending
commits if the writing environment can be lost before the next sync.

Use an independently pinned [batch helper](../tools/ed25519check/README.md)
to group point checks within each command.

## Protecting an environment after the first verified exchange

Use an identity backup with `--checkpoint` for a bound environment.
Refresh it after a confirmed exchange and before retiring the machine.
A checkpoint holds the exact original signer, endpoint and branch and
the most recent authenticated observation. Check for pending operations
first. Record the returned fingerprint, pin and `backup_sha256` through
a separate trusted channel. Keep the unlock key separate from the backup.
An older identity-only backup works for a new identity installation, but
has no minimum history requirement of its own.

On restoration Engram writes the private checkpoint before installing a
freshly bound identity. Only that installation can consume the restored
journal. An interrupted restore may leave state in the target directory.
Preserve that directory for diagnosis and retry in a fresh empty home.
Do not reuse a standalone identity backup or an older digest to work
around a rejection. A home restored with a checkpoint requires this
mode for any future identity backup.

## Recovering a writer with unpublished work

Keep three items separately under your control. Preserve the unlock
key, an identity backup, and the most recent encrypted archive of the
accepted work you still need. Both backups belong to the same writer.
Use absolute physical paths outside Git. Prepare a private directory
(mode `0700`) for the exchange files outside the writer's home. Use a
fresh filename for each backup. Keep an independent record of the
writer fingerprint, destination, initial root key and recent trusted pin.

```sh
engram encrypted backup --home "$home_a" --out "$safe/identity.enc" --checkpoint <"$unlock_a"
engram encrypted status --home "$home_a" --queue <"$unlock_a"
engram encrypted backup --home "$home_a" --out "$safe/work-1.enc" --pending <"$unlock_a"
```

The last command needs a ready queue. Keep the two returned
`backup_sha256` values separately identified as `identity_digest` and
`work_digest`. Keep them and the pending commit count through a trusted
channel independent of the archives. Transfer the encrypted files to independent storage.
The archive covers this invocation's accepted data suffix. Later commits,
drafts, staged work and requests waiting in a host inbox require separate
care. Key edits, an incomplete installation, a conflict in progress or an
uncertain publication block this operation. Preserve that environment
until the issue is reconciled. Several Git bundles can share one private
archive. Their combined ciphertext must fit 64 MiB. The same identity
can restore an older, single-bundle archive. Use an updated reader for
multi-bundle archives. A failed backup leaves no usable partial archive.

After losing a test writer, restore the identity in a new private home.
Verify its fingerprint. Clone the original destination with an
independently confirmed root and pin. The remote can have advanced.

```sh
engram encrypted restore --home "$new_home" --in "$safe/identity.enc" \
  --checkpoint --expect-backup "$identity_digest" <"$unlock_a"
engram encrypted clone --home "$new_home" --remote "$remote" --ref "$ref" \
  --pin "$trusted_pin" --root-key "$root_pub" --to "$new_checkout" \
  --name "$writer_name" --email "$writer_email" <"$unlock_a"
engram encrypted restore --home "$new_home" --in "$safe/work-1.enc" \
  --pending --expect-backup "$work_digest" --to "$review" <"$unlock_a"
```

Keep the active clone clean and at its verified base until the review
copy is ready. Both backup commands and both restore commands run
offline. Only the clone above needs the destination. An identity that
cannot acquire the full memory cannot use this procedure. The archived
base must still be verifiable under the current audit rules.

The new review directory holds **readable Git history**, including old
versions and deleted files. It has no remote and carries the local
plaintext publication veto. Protect it like a full memory. Review the
last `pending_commits` commits against the current clone, including
source IDs and the present access declarations. Some work may already
have reached the remote since the backup. Accept only the missing,
approved changes through the active writer. Restore never publishes
or changes the active checkout. After an interrupted operation inspect
the destination and any private staging before choosing a new output
path. An older valid archive and its matching digest cannot establish
that this was the newest copy.

## Comparing observations before recovery

Preserve the original root public file and a recent authenticated
`pin` from **each** writer independently of the remote and the identity
backups. Retain the previous observation until the new one has been
compared. A pin marks what an environment observed. Check separately
whether it has integrated the change and whether it has pending work.

When two writers report different tips, check whether both occur on
one authenticated line. One writer may simply be behind. The
[offline comparison](../tools/scoped/README.md#comparing-independent-observations)
in the source checkout can check a private transport capture without
either writer's decryption key. Keep the report private. If the pins
cannot be reconciled, pause both writers and preserve their homes,
checkouts and evidence. Do not retry with an earlier pin to get past a
rejection.

After total loss of a controller, restore its identity separately.
Use the original trusted public file and the latest independently
confirmed pin on the agreed line for the replacement clone. Two
different signed histories can share the same first publication.
The initial pin alone cannot distinguish which later history the lost
writer already accepted. A checkpoint backup for that writer requires
the replacement history to include the archived publication with its
exact signed digest, even if the supplied pin is older. Later observations
still require independent evidence.

## Recovery and limits

- `encrypted public` writes the same public bytes again. Plain `encrypted backup`
  exports the authenticated private identity from an original home. `encrypted restore` requires
  that backup, its original unlock key and a new private home. Verify
  the returned fingerprint independently. Use `--checkpoint` for the
  protected observation and `--pending` for accepted work awaiting
  publication. Neither installs the active checkout.
- After an uncertain transfer, keep the same home. `encrypted status`
  reports the outstanding operation. `encrypted recover` checks inclusion
  of the original signed commit or a competing child on the same conditional
  branch. An unchanged parent leaves the attempt pending. Never blindly
  repeat the transfer. Reconciliation assumes a single service view.
  A `superseded` result means another writer won. It does not integrate
  their version. Keep the existing commit, review the winning history
  with an explicit encrypted pull and check `encrypted status --queue`
  again. Check for any new access declarations before publishing.
  A `checkpoint` block can also follow a confirmed transfer when the
  verified local base still trails the observed publication.
- A failed installation with a protected receipt requires a matching
  installed checkout. Recovery checks the reader receipt, original writer
  identity, prepared configuration and physical marker phase by phase.
  Keep private staging and any existing destination intact for review.
  The command never overwrites an existing destination.
- In a retained conflict `encrypted status` reports `replay`. Review
  and stage the exact resolution. Then use `encrypted pull --continue`
  or `encrypted pull --abort` with the same home and unlock input.
  Both actions are local. A divergent local commit that changes keys
  stops before replay. Preserve that checkout and reapply the reviewed
  change against the updated base with fresh authorization.
- A snapshot containing only descendant declarations can be inspected.
  Such a declaration cannot authorize itself at the root. Start the
  trial with the root key in the first accepted set of declarations.
- The outer repository reveals traffic, sizes, publication count, root
  signing keys, fingerprints and number of age stanzas. The profile does
  not promise anonymity, protection from other processes with access to
  the same plaintext, global freshness, or detection of a coherent rollback
  of both the host and service. Maintain independent trusted checkpoints.
- The scoped reader can fetch more than 512 publications. It limits each
  transfer to 512 commits, 4,096 outer objects and 96 MiB of expanded
  data. Larger acquisitions use pages of up to 128 commits, shrinking
  the page if needed. The reader checks the whole chain before accepting
  the tip. It never advances a checkpoint after only part of a transfer.
  A new publication must fit one transfer. There are at most 256 scopes
  per publication, 256 identities per effective set, 2 MiB per encrypted
  keyring and 64 MiB per data box.
- An active grant carries up to 32 new chapters. A large grant can roll
  earlier. Links expose previous windows only to the same continuous
  scope. Changing the effective set always wraps the new grant for that
  set. No history rewrite, ref reset or deletion is required.
- Each individual Git bundle, including the first publication and each
  range in a pending backup, admits at most 65,536 objects, 16 MiB per object and
  128 MiB of expanded object data. The 64 MiB encrypted data packet
  limit also applies. The reader budgets each new bundle independently.
  A snapshot still allows 128 MiB and 100,000 reads, counting repeated
  references on each path. A range is bounded to five minutes.
- On supported hosts Engram keeps a small initial working set and maps
  older raw Git data in private, unlinked storage as the invocation
  grows. Plaintext may reach the local disk. Protect the home and its
  filesystem as carefully as the readable checkout. Use full-disk
  encryption wherever plaintext on a lost device would be unacceptable.
  The workspace shares at most 1/16 of available scratch space between
  mapped history and cold encrypted pages. It limits the object index
  using available scratch and reported memory, including common Linux
  container limits. The in-memory profile retains its original bounds
  if the larger workspace is unavailable. These are resource estimates.
  The operating system can still impose tighter limits.
- A scoped clone or pending review builds self-contained Git packs of up
  to 32 MiB from verified frames. A writer catching up after a long gap can
  also install missing objects in packs. Every installed object is
  compared with the checked inventory. The checkout retains the 32,768
  filesystem entry limit. The regular checkout and administration files
  have a 512 MiB reservation limit. Larger packed installations also
  require enough space on the destination volume for the conservative
  reservation to fit within 1/16 of its available space.
- One outer publication can cover many inner commits. There is no separate
  channel lifetime counter for publications. A fresh acquisition still
  needs time to verify the whole chain, storage for the Git closure and
  memory for records and operation IDs. Sealed receipts and pending
  manifests must still fit their 8 MiB plaintext envelopes. The
  ten-minute command deadline still applies.
  Monitor both the number of reachable objects and their expanded
  bytes on a trusted checkout. A commit that appends a line to a large
  note adds another full blob to the expanded history. Committing related
  additions together can reduce growth. Publishing several existing
  commits in one sync preserves all of their Git objects.
  Run the [scale rehearsal](../tools/scoped/README.md) with the intended
  data size, scope layout and writer concurrency before a larger trial.
- The local CLI vetoes ordinary publication of marked and keyed histories.
  Direct Git, other tools and older clients do not enforce this veto. Keep
  plaintext checkouts isolated from general Git publishing credentials.
- No production approval is implied. A live GitHub trial across two
  independently controlled machines, actual host recovery, larger histories
  and independent review remain release work.
