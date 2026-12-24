# engram 1.0.0-rc.16 experimental release notes

## Interrupted pulls and explicit recovery

A `git status` started by a prompt or an editor could stop a `pull` or a
`commit` halfway, and recovery then refused the clone. rc.16 fixes both: a
refresh of the index is harmless, and a real change is still refused and kept.

To repair a clone that an earlier version left blocked, run inside it:

```sh
engram doctor --recover   # local repair: no key, no network
engram pull               # with your key on an encrypted clone
```

- On an encrypted clone `doctor --recover` now repairs local state first, and
  then checks the transport if a key is available. Its result is the ordinary
  `doctor` result, so local issues count too.
- `engram sync --recover` runs that repair and then synchronizes. Use it in
  unattended jobs. Plain `sync` and `pull` still never recover on their own.
- Encrypted conflicts name their cause and the command that clears them.
  `engram status --queue` adds `remedy`.

**Before upgrading an encrypted clone:** a `backup --pending` archive made by
an earlier version can be restored only by that version. Publish that work, or
restore it, before you replace the binary.

**After upgrading:** the first `pull` of each encrypted clone verifies its
whole history again, once, because the Git annex has a new revision. Until
then `status --queue` can report `blocked` with reason `history`. Accepted
commits are kept.

See [`sync`](cli/README.md#103-sync) and
[`doctor`](cli/README.md#111-doctor) for the full contract.

The rc.15 notes follow, for operators upgrading from rc.14.

# engram 1.0.0-rc.15 experimental release notes

## Commit with formatting

rc.15 adds one opt-in flag and changes nothing else. `engram commit --fmt`
regenerates the catalog and routines regions of the maps the staged changeset
affects, with the same generator as `engram fmt`, and accepts them in the same
commit:

```sh
# topics/my-note.md written or its description edited directly
engram add topics/my-note.md
engram commit --fmt -m "Add my-note"
```

- Only staged bytes count. An untracked sibling record or an unstaged
  description edit is not listed.
- If a map it would rewrite has unstaged edits, the commit fails with
  `conflict`, names the map and changes nothing. Stage or discard the edit and
  retry.
- `engram commit --dry-run --fmt` shows which maps would be regenerated
  (`fmt.paths`) and validates the result without writing.
- Without `--fmt`, `commit` is unchanged: a stale catalog is still `E405`.

See [`commit`](cli/README.md#71-commit) for the full contract.

The rc.14 notes follow, for operators upgrading from rc.13.

# engram 1.0.0-rc.14 experimental release notes

## Private key files and one command set

rc.14 changes how an operator holds an encrypted identity and which
commands they run. The cryptography, scopes, wire format and trust
model are those of rc.13, and both releases share outer repositories.

- `engram key new --out FILE --pub PUBLIC` creates a private key file.
  Give `--password-env NAME` or `--password-file FILE` to seal it, or
  `--no-password` for a plaintext file. Keep the file outside every Git
  repository, with mode 0600; Engram refuses it otherwise.
- The usual commands take it: `engram sync --private-key FILE`,
  `engram clone --encrypted URL PATH --ref REF --pin PIN --root-key PUB
  --private-key FILE`, `engram export --encrypted …`. An encrypted
  checkout is always synchronized over the encrypted transport.
- `engram key import --home DIR --out FILE` converts an rc.13 home, read
  with its unlock key on standard input, and moves the state of its clone.
  The home is left in place for you to verify and delete.
- Backing up an identity is copying its key file. Pending work still has
  `engram backup --pending` and `engram -s STORE restore --pending`.
- `engram config encryption set --private-key FILE` makes a clone use that
  key by default, so `engram sync` needs no options.

### Local configuration

Configuration now lives in `~/.config/engram` (or `$XDG_CONFIG_HOME/engram`):
`config.yaml` holds preferences such as the default harness, temporary
directory and private key; `trust.json` holds hook trust, sync grants and
per-clone default keys. Each clone is recognised by an identifier in its
Git directory, so a copied checkout starts untrusted. The rc.13 registries
are migrated on first use; run `engram doctor` to see anything dropped, and
`engram config prune` to forget deleted clones.

Each operation's temporary files live in one private directory that is
removed when the operation ends. Add `--debug` to keep it for inspection and
`engram doctor --clean-debug` to remove kept ones.

See the [proposal](proposals/encrypted-cli-simplification.md) and its §14 for
what rc.14 implements.

## 1.0.0-rc.13

## Encrypted sharing

Use the [scoped encryption guide](scoped-encryption.md) to rehearse on
synthetic data. A dedicated outer Git repository stores ciphertext.
The local managed checkout remains readable. A root key can clone and
publish the complete memory. An additional key declared below the root
can export its subtree. Only explicit encrypted operations contact this
destination. The GitHub adapter still needs a live two-machine pilot.

Release archives include the encryption guide, the Ed25519 helper source
and build instructions, and the [standalone rehearsals](../tools/scoped/README.md).
Provision and verify the external providers separately on each supported
host. An encrypted data queue can reconcile a competing update or a lost
acknowledgement within one command. Inspect the queue after any failure.

Fresh scoped checkouts put historical objects into locally generated
Git packs. This also applies to the isolated review copy. Existing
loose-object installations retain their receipt format. Update every
reader before publishing a history beyond the older in-memory limits.
The scoped CLI now charges object count and expanded bytes per bundle
and retains historical objects in a bounded private workspace. Check the
available space and protect the plaintext workspace on each host. The
first publication must still fit one bundle. Large histories can still
require a longer cold acquisition than the command deadline permits.

For a large offline queue, `encrypted sync --drain` and the foreground
watcher can send several conditional updates at existing commit
boundaries. Each intermediate publication preserves the previous
subtree projections. Ordinary push and sync still use one publication.
After a stop, check the queue and reconcile any uncertain delivery.

For a bound identity use `encrypted backup --checkpoint`. Keep the
returned digest independently and restore with `--checkpoint` and
`--expect-backup`. A replacement must verify the saved publication
and its signed digest before acquiring the history. Use the same or a
newer compatible reader for these backups. Existing identity-only
archives remain readable and contain no history requirement.

To protect accepted data before its next sync, use a separate
`encrypted backup --pending` and retain the digest independently.
After restoring the writer identity and acquiring the published history,
`encrypted restore --pending` can reconstruct a private review checkout.
A pending archive can now carry multiple sequential bundles within a
64 MiB total ciphertext budget. Use this version to restore those
archives. An older single-bundle archive remains readable. Restore
leaves the active clone unchanged. Drafts and uncertain deliveries
require separate recovery.

### Upgrade from rc.12

Ordinary keyless stores retain their existing workflow. Review any
pre-existing files under `.engram/pubkeys/` before upgrading. The path is
now reserved. Adding, moving or removing declarations requires independent
key authorization at acceptance. Older clients do not enforce this rule.
Keep existing plaintext remotes separate and preserve independent backups.

## 1.0.0-rc.12

## Verified shared decisions

Use [`shared`](cli/README.md#104-shared) for a specific shared branch and
`status` for the local checkout. `shared` audits the last observed revision
without network access. `--refresh` fetches it without integrating or running
hooks. `--export` creates an isolated snapshot. `sync --expect-remote BASE`
conditions a manual publication on the destination and tip returned by that
read. Keep sensitive work in a separate clone without automatic publication.

### Upgrade from rc.11

- **Branch creation is explicit.** `sync` stops with `remote-deleted` even
  if the branch was already absent at startup. Older clients could recreate
  it silently between invocations. Initialize a new branch with an authorized
  `push` after reviewing all pending commits. Revoke older auto-sync grants
  when migrating a shared deployment. Upgrade the tools that share a single
  physical clone together. Older `pull --if-stale` clients can mistake an
  older integration for a newer observation in that checkout.
- **Review validation results.** E503 can now be indeterminate when input is
  missing. Continue showing established errors. Expect empty findings arrays
  and definitive changes on rejected final candidates. A dry run that cannot
  represent an empty support directory fails early just like initialization.
- **Review scripts using moves.** Cross-contract moves and protected link
  rewrites stop before the working draft changes. Plan an explicit migration.
  Review routine authorizations after a successful link rewrite. Generated
  navigation alone no longer suppresses an editorial orphan warning.
- **No store conversion from rc.11.** History checks use short-lived batched
  Git reads and revalidate object availability on every traversal. The
  managed Git and routine annexes retain their existing formats. Run
  `check --history` on a copy, then test a local acceptance without syncing.
  Use the [operator guide](operator-guide.md#shared-decisions) for rollout
  and rollback.
- Examples include a scoped package installer, a proposal for generated
  catalog conflicts, the [evidence reader](../examples/integrations/generic-json/reader/README.md)
  and a [routine controller](../examples/integrations/routine-controller/README.md)
  with a simulated delivery destination. Build optional Go helpers from the
  matching source checkout. Native CI covers Linux and macOS. Windows is
  cross-built and has no native test job.

## Earlier candidates

The rc.11 changes added clone synchronization, opt-in synchronization after
`commit` and one operation lock per clone.

It carries the rc.10 synchronization hardening, the rc.9 skills for routines,
and the rc.8 routine directories. A routine is now a directory with a
skill-shaped declaration and support files, a breaking draft-format change for
stores that declare routines: a declaration in the earlier single-file form
stays in the store but is no longer a routine until it is converted, which is
done in place. A store that has never declared a routine needs no change. It
also carries the rc.7 named routine state, the rc.6 HTTPS credential and
bounded `doctor`, and the rc.5 skill and packages, none of which was published
as a separate release.

## Clone synchronization

- `engram sync` pulls and pushes in one step and retries while another clone
  publishes at the same time. It never forces, never rewrites, and never
  recreates a deleted branch. See [CLI §10.3](cli/README.md#103-sync).
- A conflict stops before publication and restores the clone, reporting the
  paths, records, both commits, and the commands to continue. Exit status `1`
  is a conflict or rejection, `2` a network, lock, or retry failure, and `3`
  an unknown push outcome; JSON clients branch on `state`, `stop.cause`, and
  the new optional `error.reason`.
- `engram config sync grant` makes every commit in one clone synchronize. The
  grant lives in user configuration, outside every repository, so a store
  can never enable synchronization for whoever clones it.
- Commands that change a clone wait for each other for up to 30 seconds,
  then fail with `lock-busy`.
- `status` reports `upstream` ahead and behind counts, `pull --if-stale`
  skips the network after a recent integration, and `doctor` reports the
  grant and the lock.

The design and its security implications are in
[proposal 0035](proposals/0035-clone-synchronization.md).

### Behaviour changes

- Every `commit` JSON result has a `sync` member and every `status` result an
  `upstream` member; both are null unless they apply. Clients that reject
  unknown members must accept them.
- `add`, `fmt`, `new`, `mv`, `schema copy`, `commit`, `revert`, `pull`, `push`, and
  `doctor --recover` now wait for another engram process changing the same
  clone instead of failing on a lower-level lock.

## Synchronization hardening

- Divergent replay reports every file/directory collision. A sibling whose
  name sorts between a file and its descendants, such as `topic-keep` between
  `topic` and `topic/note.md`, could hide one, and the replay then applied the
  changeset instead of stopping on the conflict.
- Overlapping pulls on one clone fail with a `concurrency` error, which
  callers may retry, instead of a `repository` error.
- Preparation hooks, including those a pull replay runs, never receive the
  HTTPS token named by `ENGRAM_HTTPS_TOKEN_ENV`.
- Network steps are bounded. `ssh` never prompts and drops a dead
  connection, HTTP drops a stalled transfer, and each clone, fetch, remote
  observation, or push stops after ten minutes with a `network` error. A push
  stopped after dispatch stays `indeterminate`. See
  [CLI §2.1](cli/README.md#21-network-and-authority-boundary).

## Skills for routines

- The new canonical `engram-routine` skill writes or changes a routine. It
  starts from work that was done at least once, lays out the routine directory
  and its closed declaration, keeps the declaration to what every run reads
  and moves the rest to support files, and declares execution state only when
  a run has to continue from an earlier one. It works under the same managed
  write boundary as the other mutating skills and reports that the host must
  bind the new routine tree before the routine runs.
- The new canonical `engram-run` skill guides one run of a routine that a
  scheduler, a host, or a human starts under an external authorization. It
  confirms the bound routine in the accepted state, reads the declaration and
  its support files as instructions for work that is already authorized and
  what they point to as data, makes each outside effect safe to retry, and
  advances the execution state last. A run that changes the store does so
  through `engram-write` or `engram-maintain`.
- `setup` installs both with the other canonical skills, and release archives
  include them. The [skills annex](spec/annex-skills.md), at revision
  2026-12-09, and the `using-engram` routing list eight skills.
- The skills teach the routine declarations annex and add no obligation to it.
  The CLI still does not bind, schedule, or run routines.

## Routines are directories

- A routine is the directory `<directory>/.engram/routines/<slug>/`. Its
  declaration is the file `ROUTINE.md` directly inside it, and any other file
  below it is a support file:

  ```text
  journal/.engram/routines/
  └── daily-journal/
      ├── ROUTINE.md
      ├── references/
      │   └── coverage.md
      └── scripts/
          └── collect.py
  ```

  `scripts/`, `references/`, and `assets/` are recommended names, not required
  ones. Support files can be nested to any depth and can be programs or binary
  data. Entry names follow the content-entry name rules. A symbolic link is
  not admitted anywhere below `.engram/routines/`: it produces E103, as it
  does elsewhere in a store.
- The declaration frontmatter is closed:

  ```markdown
  ---
  engram: routine/v2
  name: daily-journal
  description: Consolidates the day's evidence into one journal entry.
  cron: "17 2 * * *"
  state: daily-journal
  ---
  ```

  `name` must equal the directory name, `description` follows the rules of a
  record description, and `state` remains optional. No other field is
  admitted.
- The declaration and every support file whose name ends in `.md` are routine
  Markdown. Their links are validated like the links of a record: an
  unresolved wikilink is E401, an invalid form is E403, and a missing
  destination is E404. A relative destination can name a file or directory of
  the same routine; a destination into another routine or any other `.engram`
  path is E403. Every other support file is opaque: it is never decoded,
  searched for links, or run.
- The map of a directory that declares routines lists them in a generated
  region, so a reader of the map sees what runs there and when:

  ```markdown
  <!-- engram:routines -->
  - daily-journal — `17 2 * * *` UTC — Consolidates the day's evidence into one journal entry.
  <!-- /engram:routines -->
  ```

  The region is required when the directory has at least one valid routine,
  forbidden otherwise, and independent of `catalog`. The new finding E406
  reports a missing, duplicated, unexpected, or stale region at the map, and
  its detail names the lines to add or remove.
- `engram fmt` regenerates the region between markers that are already there,
  as it does for the catalog. It does not add or remove the marker lines.
- `engram routines` lists every routine of the selected store with its path,
  cron, state name, and description, as text or with `--format json`. It reads
  the working files and needs no Git. A routine directory whose layout or
  declaration is invalid is reported as not listable and the command exits
  `1`. A declaration in the earlier single-file form is reported as retired
  and does not change the exit status.
- `engram mv` also rewrites the links to a moved record in routine Markdown.
- Accepted history may hold nested, binary, and executable support files. A
  managed write records a newly added file as a non-executable regular file,
  as it does for every file, so run a committed program through its
  interpreter. A file that history already holds as executable keeps its mode.
- The CLI still does not bind, schedule, or run routines. A host that does
  binds the exact bytes of the whole routine directory: a changed, added, or
  removed file needs a new authorization, and a run executes a support program
  only when that authorization covers it.

See the [routine declarations annex](spec/annex-routines.md), now v2, the
[CLI contract](cli/README.md#55-routines), and the
[adapters annex](spec/annex-adapters.md#5-operational-guidance). The core
specification and the adapters annex are at revision 2026-12-09; the Git
annex is unchanged.

## Upgrading stores that declare routines

A store that holds declarations in the earlier single-file form,
`.engram/routines/<slug>.md`, stays conforming and writable with this release.
Such a file is now a retired declaration. Engram ignores it: it is never
decoded, validated, or listed, and `check` reports the advisory W905 at its
path, with a detail that names the move. Accepted history that holds one
remains valid, so `status`, `check --accepted`, `check --history`, `fmt`,
`add`, and `commit` keep working.

Until it is converted, a retired declaration is not a routine for Engram:
`engram routines` shows it only as `retired`, the map of its directory lists
no routine for it, and a host must not bind or run it.

Convert each one in place:

1. move `.engram/routines/<slug>.md` to `.engram/routines/<slug>/ROUTINE.md`;
2. set `engram: routine/v2`, and add `name: <slug>` and a one-line
   `description`; keep `cron` and any `state`;
3. add the two marker lines, `<!-- engram:routines -->` and
   `<!-- /engram:routines -->`, to the `README.md` of each directory that
   declares routines;
4. run `engram fmt`, which fills the region; and
5. accept the change with one ordinary `engram add --all` and
   `engram commit`.

In a plain snapshot, which `fmt` does not edit, write the entry lines that
the E406 detail of `engram check PATH` gives instead of steps 4 and 5.

`check --history` keeps reporting W905 for the earlier accepted snapshots
that hold the file. It is an advisory and the result stays `complete`. See
the [operator guide](operator-guide.md#moving-routines-from-rc7-to-rc8).

A host that had bound a routine authorizes the converted routine directory
again. An unchanged `state` name still names the same execution state.

## Named routine state from rc.7

- A routine declaration can add an optional `state` field to its frontmatter:

  ```markdown
  ---
  engram: routine/v2
  name: daily-journal
  description: Consolidates the day's evidence into one journal entry.
  cron: "17 2 * * *"
  state: daily-journal
  ---
  ```

  It names the state the routine carries from one run to the next, such as a
  source cursor, the last accepted change, or a record of effects already
  delivered.
- The name is a slug of 1–64 characters from `[a-z0-9-]`, not a path, and it
  need not equal the routine's name. A snapshot may declare each name
  in one routine declaration only. `check` and managed acceptance report E309
  for an invalid name and at every declaration of a repeated name.
- The state stays with the host, outside the store. A host keys it by the
  store's identity and the name, so it can continue after the declaration is
  renamed or moved and authorized again. A host that cannot keep named state
  declines the declaration. The CLI does not keep, locate, or read it.

See the [routine declarations annex](spec/annex-routines.md#6-execution-state)
and the [adapters annex](spec/annex-adapters.md#5-operational-guidance).

## HTTPS credentials

- Set `ENGRAM_HTTPS_TOKEN_ENV` to the name of the environment variable that
  holds a token, and optionally `ENGRAM_HTTPS_USERNAME` (default
  `x-access-token`). `clone`, setup acquisition, `pull`, and `push` then
  authenticate to an `https://` remote's exact host. Without the variable,
  behavior is unchanged and HTTPS remains anonymous.

  ```sh
  ENGRAM_HTTPS_TOKEN_ENV=MEMORY_TOKEN engram clone https://github.com/owner/memory.git ~/memory
  ```

- The token reaches Git only through the inherited environment and a
  host-scoped inline credential helper that names the variable. It is never
  placed in Git's argument list, `.git/config`, temporary files, or results,
  redirects are refused while the grant is active, and diagnostics are
  redacted. A misconfigured grant is a `usage` error before network access
  that names the variable, never its value. For GitHub, use a fine-grained
  token limited to the memory repository with `Contents: Read and write`.
- Repository URLs with an embedded password or token are now rejected
  everywhere a location is accepted. If an existing checkout's `origin` embeds
  one, `pull` and `push` refuse it: reset the URL with
  `git remote set-url origin https://host/owner/memory.git` and use the grant.
- `clone` now carries the network hardening of `pull` and `push`, including no
  terminal prompt.

See [CLI §2.2](cli/README.md#22-https-credentials) and the
[operator guide](operator-guide.md#https-with-a-token).

## Bounded doctor and diff

- `doctor` validates the current accepted state by default and reports
  `validation_scope`; `doctor --check-history` restores the complete lineage
  audit.
- `diff --since REV` reports the paths changed from `REV` to accepted `HEAD`.
- Canonical skills skip history audits and runtime diagnostics during routine
  orientation, retrieval, and bounded writes.

## Carried from rc.5

- The new canonical `engram-design` skill initializes a store or restructures an
  existing one through an interview with the human. It inventories the current
  design, proposes directories, placement rules, scoped record types, pinned
  context, and routine declarations, and implements only the approved proposal.
  A restructure keeps published schema files and protected records in place
  and rewrites every inbound link of a moved record. `setup` installs it with
  the other canonical skills, and the skills annex and `using-engram` routing
  list it.
- [`examples/packages/`](../examples/packages/README.md) installs three reusable
  memory packages, journal, project, and people, side by side in one conforming
  snapshot without records. Each carries its own local schemas and lists the
  settings its host supplies. An [examples index](../examples/README.md)
  describes every bundled example, and release archives include both.

Stores created with rc.3 or later that declare no routine need no change. The
inherited rc.3 format and upgrade notes follow.

## Explicit schema references from rc.3

Release `1.0.0-rc.3` introduced explicit schema revisions from issue #23,
a breaking change to the draft store format and schema command arguments.

Records now declare an exact reference:

```yaml
type: journal-entry@v2
```

Its definition is `.engram/schemas/journal-entry@v2.md`, with `type:
journal-entry`, `version: 2`, and a direct `schema.properties.type` constant
of `journal-entry@v2`. Multiple revisions coexist; validation uses the
original complete frontmatter and never guesses or falls back.

- Publishing v3 leaves v1 and v2 records valid under their original contracts.
- Published schema semantics cannot be edited in place or removed. A new
  revision must exceed the family's previous maximum; gaps are allowed.
- Append-only and immutable records retain their base protections. Changing
  their type reference is not a permitted migration.
- Typed links can accept any revision of a logical type or one exact revision.
- `schema list` reports every visible revision with its exact reference and
  scope. `init --schema`, `new`, `schema show`, and `schema copy` require exact
  references, for example `engram schema show note@v1`.
- Canonical skills preserve existing references and select the highest numeric
  revision for new records when no revision was explicitly requested.
- Initializing a populated store with asserted date formats no longer reports
  a false concurrent modification from comparing compiled validator functions.

See the [three-revision journal snapshot](../examples/schema-versions/README.md)
and the [CLI contract](cli/README.md). The new diagnostics are E310 (missing
revision), E505 (removed definition), and E506 (non-increasing publication);
E504 now enforces fixed published semantics.

## Upgrading existing draft stores

There is no compatibility mode for unversioned records or schema filenames.
Keep a backup and retain the old store and matching CLI for its historical
lineage. With owner authorization, prepare a converted snapshot in a separate
store: rename definitions, update each matching type constant and template,
and give every record its verified exact reference. Validate that snapshot,
then accept it as a new managed lineage. Do not relabel protected records in
place, rewrite the old history, or claim that old snapshots conform to rc.3.

Re-run `engram setup` to update unchanged installed canonical skills. Bundled
`fact` is `fact@v2`; the other bundled types start at v1. No extra record
`version` field, family descriptor, or write-version setting is needed.

The standard and CLI contract remain drafts until stable `v1.0.0`. This release
includes the unattended workflow improvements from rc.2. Obtain official
archives from the matching GitHub Release and verify its checksums and
provenance. See the [operator guide](operator-guide.md) for operational details.
