# engram operator guide

**Applies to:** reference CLI v1
**Normative status:** Non-normative

This guide covers installation and operation of the reference CLI. Store
validity and accepted-history semantics remain defined by the core
specification and normative Git annex.

## Install and verify

First check the repository's GitHub Releases page for a build matching the
version you intend to use. If no matching tagged build has been published,
build the current source checkout with a supported Go toolchain:

```sh
go build -o engram ./cmd/engram
./engram version
```

Published release archives contain one platform binary, this guide, release
notes, licenses, and the eight canonical skills. Verify a downloaded archive
before extracting:

```sh
sha256sum --check SHA256SUMS
```

On macOS, use `shasum -a 256 -c SHA256SUMS`. On Windows PowerShell, run
`Get-FileHash -Algorithm SHA256 .\engram-*.zip` and compare the result with the
matching line in `SHA256SUMS`. Compare the digest file and
`provenance-v1.json` with the assets attached to the same GitHub release. Put
`engram` on `PATH`, then run:

```sh
engram version
engram doctor /path/to/store
```

`version --format json` identifies the exact core and Git-annex bytes supported
by the binary, the source revision, Go toolchain, target OS/architecture, and
the probed system-Git capability.

## Reproduce a release

Use the exact commit and Go version recorded in `provenance-v1.json`, with an
otherwise clean checkout and the pinned module graph already acquired. The
release builder rejects tracked, untracked, and ignored files, a version that
differs from the source CLI version, and a Go executable that differs from the
toolchain running the builder. From that checkout, reproduce the official
timestamp and build outside the source tree:

```sh
release_tag="$(git describe --tags --exact-match HEAD)"
epoch="$(git show -s --format=%ct HEAD)"
revision="$(git rev-parse --verify HEAD^{commit})"
go mod download
go mod verify
go run ./tools/release -version "$release_tag" -revision "$revision" \
  -source-date-epoch "$epoch" -output /tmp/engram-release
```

Compare every resulting byte with the attached release assets, including
`SHA256SUMS` and `provenance-v1.json`. The tagged workflow performs the same
build twice before it is allowed to publish.

## Create or acquire a store

Create a local store with configured Git author identity:

```sh
git config --global user.name "Ada"
git config --global user.email "ada@example.test"
engram init ~/memory --schema person@v1 --schema project@v1
```

Use `--dry-run` first when initializing an existing directory. Existing files
are preserved and included only when they are logical snapshot inputs; pruned
or opaque bytes remain outside accepted history.

Acquire a remote store only through an admitted transport:

```sh
engram clone ssh://git@example.test/memory.git ~/memory
git -C ~/memory config --local user.name "Ada"
git -C ~/memory config --local user.email "ada@example.test"
```

Clone verifies the complete accepted lineage in private staging before making
the destination visible. It does not copy ambient author identity into the
store; configure the local identity before the first managed commit. Clone
grants no preparation-hook trust and no push authority.

## Set up an agent project

For reproducible onboarding, commit a project-root `engram.yaml` which names
the default harness and each independent memory repository:

```sh
engram config attachment add project-memory git@github.com:example/project-memory.git
engram config attachment add shared-memory git@github.com:example/shared-memory.git
engram config harness codex
engram config show
```

The config commands are local manifest editors. They do not clone, attach,
delete, or install anything. The resulting file is equivalent to:

```yaml
version: 1
harness: codex
attachments:
  - name: project-memory
    url: git@github.com:example/project-memory.git
  - name: shared-memory
    url: git@github.com:example/shared-memory.git
```

Then run from the project:

```sh
engram setup --dry-run
engram setup
```

Setup adds the root `.memory/` exclusion to `.gitignore`, acquires missing
stores at `.memory/<name>`, validates their current accepted state before
publication, reconciles `MEMORY.md`, installs the embedded canonical skills,
and points `AGENTS.md` or `CLAUDE.md` at the registry. Add `--check-history` to
require a complete root-to-tip audit. A command-line
`--harness codex|claude-code` overrides the manifest for that invocation
without editing it.

Repeating setup verifies and reuses an exact existing clone without fetching.
Use `engram pull` or `engram sync` explicitly inside a selected store when
synchronization is authorized, or grant the clone automatic synchronization
as described under [Synchronization](#synchronization). Removing a declaration removes only its `MEMORY.md` attachment;
the ignored repository remains available for inspection or later reuse.

Use `engram config attachment remove NAME` to remove a declaration. This
changes only `engram.yaml`; run `engram setup` afterward to reconcile
`MEMORY.md`. It still never deletes `.memory/NAME`.

The one attachment URL becomes `origin` for clone, pull, and push. Use an SSH
location such as `git@github.com:owner/memory.git` when the same checkout must
publish through SSH, or an `https://` URL with the explicit token grant under
[HTTPS with a token](#https-with-a-token) when only HTTPS is reachable. Do not
put credentials or tokens in the manifest or in the URL.

Projects without `engram.yaml` retain the imperative flow. Attach one or more
existing independent stores; the project defaults to the current Git root, or
the current directory outside Git:

```sh
engram attach ../memory
engram attach ../shared-memory
```

Each command audits the store and creates or updates project `MEMORY.md`.
Attachments only discover locations; they grant no read, write, hook, network,
or synchronization authority.

Then install the project-scoped integration for the harness in use:

```sh
engram setup --harness codex
# or
engram setup --harness claude-code
```

Setup verifies the canonical skills embedded in the running binary, writes
them below `.agents/skills/` or `.claude/skills/`, and adds a bounded pointer
to `MEMORY.md` in `AGENTS.md` or `CLAUDE.md`. Run with `--dry-run` to inspect
the planned files. Repeating setup is idempotent; locally modified installed
skills are reported as conflicts rather than overwritten.

## Before a maintenance write

Reserve the checkout for one writer through acceptance. Individual CLI locks
do not cover a sequence of commands. From the intended store root, inspect
both layers of pending edits and the local history before changing files.

```sh
engram status --format json
engram diff --staged
engram config sync show
engram log --oneline
```

Stop on errors, replay, any staged change or unrelated working draft. An
untracked note can enter a catalog when you format it. A map with pending
prose would stage that prose along with its generated lines, even if you
select only the map. Leave this work intact and use a clean checkout.
Check every destination for existing files, directories and links.

For a shared store, verify the intended remote URL, branch and base commit
independently. A grant can differ from the upstream. `status` has only local
observations and a missing count proves nothing. Review every pending commit
with `engram log` and `engram diff BASE COMMIT` using full parent and child
IDs. A net diff can hide a change reverted later. If the base is uncertain
or unrelated commits are pending, isolate the work in a fresh authorized
clone of the intended branch.

For a [package installation](../examples/packages/README.md#install-a-package),
use the checked example from the trusted source checkout. Inspect
`engram schema list` at the root before copying. For a different placement
use `--at PARENT` at the existing parent. Any inherited revision of a package
family prevents a second definition below it (E304). The example store
created above with `--schema person@v1 --schema project@v1` already has
both families. Compare policies and adopt only compatible conventions there.

Format only affected maps, stage literal paths and review **all** of
`engram diff --staged`, including map prose, before committing. Selecting
paths leaves previous index entries in place. Stop on any unexpected bytes
or applicable hook that has not been authorized for this operation. Use
`commit --no-sync` for local acceptance even with a grant. A subsequent
sync, including one triggered by another commit, can publish every pending
commit. Review that history again before allowing publication. Keep private
material in a separate store.

## Normal write cycle

Start with a clean checkout that already contains a `topics/` content
directory and map. Check `engram status` before editing. Stop if another
operation has staged changes or an edit could enter the same catalog.

```sh
engram new note@v1 topics/example.md \
  --description "An example durable memory." --title "Example"
engram add topics/example.md topics/README.md
engram diff --staged
engram check --staged
```

After the checks pass and you have reviewed the full staged diff, accept
the change locally.

```sh
engram commit --no-sync -m "Record example"
```

The worktree is a working draft; the index is the initial candidate. Commit
prepares the complete candidate once, validates the final candidate, and moves
the accepted ref only through a managed transaction. Do not use raw
`git commit`, `git merge`, `git reset`, or force-push as substitutes.

Before authorizing store-controlled programs for a staged initial candidate,
inspect the exact applicable base set and trust it:

```sh
engram hooks list --state staged
engram hooks trust --state staged
```

`--state accepted` and `--state working` remain available to inspect complete
inventories. Any change to an applicable set invalidates its grant. `hooks
revoke` accepts a complete logical hook path (or a root-hook filename for
compatibility) and removes local controller grants; it does not alter store
history. Hook trust is kept in `~/.config/engram/trust.json` (see
[Local configuration](#local-configuration)) and binds to this exact clone: a
moved or `cp -r` copied clone needs its own grant.

## Routines

A routine is a directory, `<directory>/.engram/routines/<slug>/`, whose
declaration is its `ROUTINE.md`. Support files sit beside the declaration at
any depth; `scripts/`, `references/`, and `assets/` are recommended names
only. The declaration's frontmatter is closed: `engram: routine/v2`, `name`
equal to the directory name, a one-line `description`, a UTC `cron`, and an
optional `state` name.

```sh
engram routines
engram routines --format json
```

`routines` lists every routine of the selected store with its path, cron,
state name, and description. It reads the working files and needs no Git. A
routine directory whose layout or declaration is invalid is reported as not
listable, and the command then exits `1`; `check` gives the reason. A
declaration in the earlier single-file form is reported as retired and does
not change the exit status; see
[Moving routines from rc.7 to rc.8](#moving-routines-from-rc7-to-rc8).

The map of a directory that declares routines lists them in a generated
region. Put the two marker lines where the listing belongs and let `fmt` fill
it:

```markdown
<!-- engram:routines -->
<!-- /engram:routines -->
```

For a new root routine with only a declaration, start with the
[maintenance checks](#before-a-maintenance-write) before creating the
directory or editing the map. After writing the declaration and markers,
run the following steps individually. Review the full staged diff and
stop on any error or unrelated edit. List any approved support files by
their exact paths too.

```sh
engram fmt README.md
engram add .engram/routines/weekly-review/ROUTINE.md README.md
engram diff --staged
engram check --staged
```

After review, accept the declaration and map together.

```sh
engram commit --no-sync -m "Declare the weekly review routine"
```

`fmt` needs a managed store and never adds or removes the marker lines. In a
plain snapshot, write the entry lines by hand: the E406 detail of `check`
gives them exactly.

`check` validates the layout, the declaration, the routines region, and the
links in a routine's Markdown, which are the declaration and every support
file whose name ends in `.md`. Other support files are opaque: they are never
decoded, searched for links, or run. `mv` rewrites the links to a moved record
that it finds in routine Markdown.

A managed write records every newly added file as a non-executable regular
file, whatever its permission bits on the host, so a support program committed
through `engram commit` is accepted with mode `100644`. Invoke such a program
through its interpreter rather than relying on the executable bit. A program
that accepted history already holds as `100755` keeps that mode.

The CLI does not schedule, bind, or run a routine. A host that does binds the
exact accepted bytes of the whole routine directory, and any change below it
needs a new authorization before the next run.

## Synchronization

`clone`, declarative `setup` when acquiring a store, `pull`, `push`, `sync`
and `shared --refresh` can initiate repository network access. So can
`commit` when synchronization was requested or granted. Pull fetches one
configured remote branch into private workflow state and either fast-forwards
or replays local linear changesets through managed acceptance.

```sh
engram pull
engram status
engram pull --continue   # after resolving and staging every conflict
engram pull --abort      # discard only the active pull-owned draft
engram push
```

Push performs a conditional fast-forward update. A rejected or indeterminate
publication is never force-retried automatically; inspect the remote afresh.

### Keeping clones in sync

When several agents share one store through one remote, each from its own
clone, `engram sync` does pull and push in one step and repeats them while
another clone is publishing at the same time:

```sh
engram sync                      # integrate the remote, then publish
engram sync --max-attempts 5     # allow more attempts on a busy remote
engram sync --recover            # first finish an interrupted operation, if any
engram commit -m "..." --sync    # commit, then synchronize once
```

Use `--recover` in unattended jobs, where nobody can run
`engram doctor --recover` after a crash. It never resolves a conflict or
discards a draft.

To make every commit in one clone synchronize, grant it once:

```sh
engram config sync grant         # the branch's upstream; or: grant REMOTE BRANCH
engram config sync show          # check that the grant still applies
engram commit -m "..."           # synchronizes; --no-sync skips it once
engram config sync revoke
```

The grant is stored in the clone's entry in `~/.config/engram/trust.json`,
beside its hook trust, never in the store or its Git configuration, so
cloning or copying a store never enables synchronization. It applies to one checkout and one exact remote URL and
branch. If the remote is reconfigured, synchronization stops with
`destination-changed` until you grant it again. A remote with a separate
`pushurl` cannot be granted.

Synchronization never forces and never guesses. When both sides changed the
same record, it stops before publishing, restores the clone exactly as it was,
and reports the paths, both commits, and the commands to continue. Exit status
is `1` for a conflict or rejection, `2` for a network, lock, or retry failure,
and `3` when a push outcome is unknown; with `--format json`, branch on
`result.state`, `result.stop.cause`, and `error.reason`. Run
`engram sync --keep-replay` to resolve a conflict at once with `engram add` and
`engram pull --continue` instead.

Engram commands that change a clone wait for each other through one lock per
clone, for up to 30 seconds. A busy clone fails with `error.reason`
`lock-busy`, naming the process that holds it; `engram doctor` reports the
holder and the grant. Agents that mostly read can run
`engram pull --if-stale 15m` at the start of a session to pull only when the
clone was not integrated recently.

### Shared decisions

Use a dedicated clone per writer. Agree on the authorized URL and full ref
out of band. On GitHub restrict updates to managed writers and protect the
branch against merges, rewrites and deletion. An external merge may have an
apparently valid tree and still invalidate the lineage. Stop on failed audit,
keep the last verified export and ask the repository owner to reconcile it.
As of rc.12, `sync` refuses a missing branch. After checking authorization,
use `engram push REMOTE BRANCH` to create one intentionally.

For an authorized observation, ask for a new private export outside the store.

```sh
engram --format json shared origin main --refresh --export /private/path/new-snapshot
```

Use the `destination_id`, `remote_ref`, `read_commit` and `observed_at` from
the same successful result. Compare the destination to the independently
authorized one. Every observation describes an instant. Read maps, pinned
records, schemas and related evidence in that directory only. Without fetch
permission omit `--refresh` and disclose the age of the observation. Offline,
a missing object or failed verification means the current answer is unknown.
The last trusted export can support a dated answer. For local work, use the
accepted commit explicitly. `status.upstream` can name a different branch
from a grant. Reading a portable snapshot never establishes publication.

Before a sensitive decision, isolate a publishing clone with no grant or
background synchronizer. Integrate first and require that the validated
remote tip matches its clean local HEAD. Save the `base` from `shared` with
the stable operation key and source paths in host state. Stage only reviewed
files. Check the entire candidate and every local commit since that base.

```sh
engram diff --staged
engram check --staged
engram commit --no-sync -m "Record reviewed decision"
engram sync origin main --expect-remote "$base"
```

The host supplies `base` unchanged. A destination or base mismatch requires
a new decision from current evidence. Keep the pending commit in isolation.
The flag applies to one invocation. A later unguarded sync can publish
every pending commit, including a previous `--no-sync` acceptance. Put
permanently private material in another store.

After an uncertain push, do a fresh `shared --refresh` and inspect the
operation's content before attempting another publication or external
effect. Keep the original local SHA, the replayed tip if one exists, the
verified remote revision, observation time and delivery receipt outside the
store. An already satisfied change needs no new note. A prior publication
does not prove a decision is still current. For recovery practice see the
[synthetic pilot](../tools/shared-pilot/README.md).

### HTTPS with a token

Engram ignores ambient Git credentials, so an `https://` remote is anonymous
by default. Where SSH is unavailable, grant one token explicitly by naming the
environment variable that holds it. For GitHub, create a fine-grained personal
access token whose repository access is only the memory repository, with the
`Contents: Read and write` permission (`Read-only` suffices for a host that
never pushes), and provide it to the host from a secret store:

```sh
export MEMORY_TOKEN="$(secret-tool lookup service engram-memory)"   # any secret source
ENGRAM_HTTPS_TOKEN_ENV=MEMORY_TOKEN engram clone https://github.com/owner/memory.git ~/memory
cd ~/memory
ENGRAM_HTTPS_TOKEN_ENV=MEMORY_TOKEN engram pull
ENGRAM_HTTPS_TOKEN_ENV=MEMORY_TOKEN engram push
ENGRAM_HTTPS_TOKEN_ENV=MEMORY_TOKEN engram sync
```

A synchronization grant does not include the token: `commit` synchronizes
over HTTPS only when the token variable is also set for that invocation.

`ENGRAM_HTTPS_USERNAME` overrides the default username `x-access-token`. The
token is offered only to the remote's exact host, never follows a redirect,
and is never written to `.git/config`, the manifest, temporary files, or
output; `origin` remains the plain URL. A grant whose variable is unset or
empty fails before any network access and names only the variable. Because
global Git configuration is ignored, a proxy or certificate authority set
there does not apply: use the `HTTPS_PROXY` and `NO_PROXY` environment
variables and the system trust store. The complete contract is in
[CLI §2.2](cli/README.md#22-https-credentials).

## Diagnosis and recovery

Run diagnostics without mutation first:

```sh
engram doctor /path/to/store --format json
```

If a required check reports recognized stale controller state, request bounded
recovery explicitly:

```sh
engram doctor /path/to/store --recover
```

The same command works from inside the store, with `--store` and with a path.
On an encrypted clone it repairs local state first, without a key or network
access, and then checks the encrypted transport if a key is available. Do not
edit or replace `.git/index` by hand: a `git status` that only refreshed the
index does not prevent recovery, and a real change made after the interruption
is kept and reported instead of being overwritten.

Recovery acts only on exact state owned by this CLI after proving that its
recorded process is dead. It does not fetch, push, execute store hooks, guess an
ambiguous ref outcome, or discard unrelated draft bytes. Unknown, malformed,
foreign, live-owner, or concurrently changed state remains blocked for manual
inspection. Preserve the store and its sibling `*.engram-*-v1.json` state when
escalating a failure.

### Storage confidentiality

Treat the checkout, its Git objects, backups, logs and snapshot exports as
readable by their host. A private GitHub repository still receives the
managed history in cleartext at the Git object level. TLS protects the
connection. It does not conceal the content from the repository service.

The [Git presentation rules](spec/annex-git.md#23-writable-presentation)
require byte transparency. A Git clean/smudge filter such as
[git-crypt](https://github.com/AGWA/git-crypt#limitations) on a logical
path fails E601. The managed writer uses raw object bytes. Do not rely on
a filter to protect an upload. Exclude private information before the
first shared commit, including names in paths, attachments and commit
messages. Removing a current file does not erase its past revisions.

The experimental [scoped encryption guide](scoped-encryption.md) covers
dedicated encrypted repositories, public keys under `.engram/pubkeys/`,
readable local files, verified subtree exports and backup. Start with
synthetic data. Changing transports cannot erase earlier exposures.

## Backup, restore, and migration

Back up the whole store root, including `.git`; copying only Markdown files
preserves a portable snapshot but not accepted history or managed-store
identity. Hook trust, synchronization grants and default keys
(`trust.json`) are intentionally outside the store and bound to the physical
clone, so a restored or copied clone inherits none of them. Back up
`config.yaml` with your dotfiles if you like; do not copy `trust.json` to
another host. After a restore, re-establish each authorization explicitly and
run `engram config prune` to drop the entries of clones that are gone.

After restore or physical relocation:

1. run `engram doctor`;
2. audit with `engram check --history`;
3. inspect and re-authorize the exact hook set if execution is desired; and
4. verify remote URL/upstream configuration before pull or push, and grant
   synchronization again if the clone should synchronize after every commit.

### Local configuration

Engram keeps its configuration in `~/.config/engram` and default clones in
`~/.local/share/engram/stores`, on macOS too (`XDG_CONFIG_HOME`,
`XDG_DATA_HOME`, `ENGRAM_CONFIG_DIR` and `ENGRAM_DATA_DIR` move them):

- `config.yaml`: optional preferences you edit by hand (default harness,
  temporary root, default private key). It can never grant authority; an
  unknown key is an error.
- `trust.json`: written only by `hooks trust`, `config sync grant`, `config
  encryption set` and their revocations. One entry per clone.
- `trust.json.lock`: the lock beside it; harmless to leave in place.

```sh
engram config show --user      # effective preferences and where they came from
engram config prune --dry-run  # entries of deleted or replaced clones
engram config prune
engram config revoke           # inside a clone: drop all of its authorizations
```

The first rc.14 command converts rc.13 `hook-trust-v1.json` and
`sync-grants-v1.json` (also from `~/Library/Application Support/engram` on
macOS) into `trust.json`. Grants whose clone still matches are kept; the
others are dropped and listed by `engram doctor`, which also reports the
renamed `*.migrated-rc14` files and `trust-migration-rc14.json` until you
delete them. Preview it with `engram config migrate --dry-run`. Clones that
rc.13 created under `~/Library/Application Support/engram/stores` stay where
they are.

## Upgrades and rollback

Read the release notes, verify the new archive, and compare
`engram version --format json` before replacing the binary. A newer binary may
support different exact specification bytes while the store remains portable.
Keep the previous verified binary until `doctor`, accepted audit, and one
read-only status pass. Binary rollback does not rewrite the store; do not use an
older binary if its version descriptor does not support the store's required
specification revision.

## Security boundary

- Store files and accepted commits are untrusted input.
- Trusted preparation hooks are external programs with their own host
  authority; trust is exact, complete-set, local, and revocable.
- Git configuration, attributes, native hooks, inherited environment, lazy
  object fetching, and path aliases are isolated or rejected by managed flows.
- Read/write, hook execution, credentials, fetch, and publication are separate
  authorities. One does not imply another.
- An HTTPS token is used only when the invocation names its variable in
  `ENGRAM_HTTPS_TOKEN_ENV`, only for the remote's host, and is never persisted.

### Moving from rc.2 to rc.3

The rc.3 draft format requires exact record type references and versioned
schema filenames. Existing unversioned snapshots and their managed history
are not accepted implicitly. Keep the original store and its matching CLI,
then, with owner authorization, convert a copied snapshot and initialize a
new managed lineage. Preserve the original history for reference. Do not
change append-only or immutable frontmatter inside that original lineage.

Match each converted record to its actual schema definition, rename the
installed schema to `name@vN.md`, retain `type: name` and `version: N` in its
schema metadata, and set the direct `schema.properties.type` constant and
record/template type to `name@vN`. Run `engram check PATH` on the converted
snapshot before initializing it. Reinstall unchanged canonical skills with
`engram setup` after switching binaries.

### Moving routines from rc.7 to rc.8

From rc.8 a routine is a directory. A store that has never declared a routine
needs no change.

A declaration in the earlier single-file form, `.engram/routines/<slug>.md`,
is a retired declaration. With rc.8 a store that holds one stays conforming
and writable, also when its accepted history holds it: `status`, `check`,
`fmt`, `add`, and `commit` work as before. Engram ignores the file. It never
decodes or validates it, and `check` reports the advisory W905 at its path:

```sh
engram check --accepted
engram routines
```

`routines` shows each one as `retired: PATH`. Until it is converted, a retired
declaration is not a routine for Engram: it is not listed in the map of its
directory, and a host must not bind or run it.

Perform the [maintenance checks](#before-a-maintenance-write) first. Convert
each retired declaration in place. Check that the new directory is absent.

1. Move `.engram/routines/<slug>.md` to `.engram/routines/<slug>/ROUTINE.md`.
2. In its frontmatter, set `engram: routine/v2` and add `name: <slug>` and a
   one-line `description`. Keep `cron` and any `state` as they are.
3. If missing, add the two routines marker lines to the `README.md` of the
   directory that holds that `.engram/`.
4. Format only that map, stage both sides of the move and the changed map,
   and review the complete index. For a root `weekly-review` declaration,
   run each command separately and stop on error or unexpected content.

   ```sh
   engram fmt README.md
   engram add .engram/routines/weekly-review.md \
     .engram/routines/weekly-review/ROUTINE.md README.md
   engram diff --staged
   engram check --staged
   ```

5. After review, accept the conversion locally.

   ```sh
   engram commit --no-sync -m "Convert the weekly review routine"
   ```

`engram routines` then lists the routine and reports nothing as retired.
`check --history` keeps reporting W905 for the earlier accepted snapshots
that hold the file; it is an advisory and the result stays `complete`.

In a plain snapshot, which `fmt` does not edit, write the entry lines that
the E406 detail of `engram check PATH` gives instead of steps 4 and 5.

A host that had bound a routine authorizes the converted routine directory
again; a `state` name that is unchanged still names the same execution state.
