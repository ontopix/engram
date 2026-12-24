# Changelog

## 1.0.0-rc.16 — 2026-12-24

- **Interrupted pulls:** a `git status` started by a prompt or an editor
  could rewrite the cached stat data of the index while `pull` or `commit`
  was reconciling it. Engram compared the index byte by byte, so it stopped
  after moving the accepted ref and then refused its own recovery. It now
  compares the declared entries (path, mode, object, stage and the
  assume-unchanged, skip-worktree and intent-to-add marks). A real change to
  the index or to a file is still refused and kept. Engram also waits up to
  five seconds for an `index.lock` held by another Git process.
  The boundary check of an encrypted clone repeats its walk when such a
  refresh disturbs it, instead of failing with `trust` or `conflict`.
- **Git annex, normative clarification (revision 2026-12-24):** §B.3 defines
  the value of an index item and excludes cached stat data and cache-only
  extensions from index image equality. The accepted history rules are
  unchanged.
- **Upgrading encrypted clones:** the new annex revision retires the sealed
  proofs of earlier versions. The first `pull` verifies the whole history
  again, once. Until then `status --queue` reports `blocked` with reason
  `history` and remedy `engram pull`; accepted commits are kept, and `push`
  still publishes them. A `backup --pending` archive made by an earlier
  version can be restored only by that version, so publish pending work, or
  back it up again after the first `pull`.
- **`doctor --recover` on an encrypted clone** repairs local state first,
  without a key or network access, from inside the clone, with `--store` and
  with a path. Before, it checked only the encrypted transport and could
  answer `ok` with a local recovery pending. Its result is now the ordinary
  `doctor` result plus `transport` and, when a key was available,
  `encryption`. Required local checks therefore also decide its outcome.
  Without a key it no longer fails with `trust` unless `--encrypted` is given.
- **`engram sync --recover`** (opt-in) runs the `doctor --recover` repair
  before it synchronizes, on plaintext and encrypted clones, for unattended
  jobs. It does not start while a recovery is still pending, opens the
  private key once, and adds `recovery` to the result. Plain `sync` and
  `pull` still never recover on their own.
- **Encrypted errors name their cause:** the generic conflict message now
  distinguishes pending local recovery, a draft, a stopped pull, an
  unconfirmed publication, an incomplete installation, a busy clone, a broken
  binding and another branch, with the command to run. Error kinds are
  unchanged. `status --queue` adds an optional `queue.remedy`, and
  `encryption.recovery_required` in `status` also covers local recovery.

## 1.0.0-rc.15 — 2026-12-22

- `engram commit --fmt` (opt-in) regenerates the catalog and routines regions
  of the staged candidate with the `engram fmt` generator and accepts them in
  the same commit, so agents and wrappers no longer need a separate `fmt` and
  `add` round trip. Formatting reads only the staged candidate: unstaged edits
  and untracked files never reach a regenerated listing. A map it would
  rewrite that has unstaged edits fails with `conflict` before any mutation.
  The regenerated maps are staged and written to the worktree, then hooks and
  validation run as usual. Works with `--dry-run`, `--sync`, `--no-sync` and
  on encrypted clones; the result adds `fmt.paths`. Without `--fmt`, commit is
  unchanged and a stale catalog is still rejected with `E405`.
- `engram commit --help` describes its options.
- The canonical skills (`engram-write`, `engram-maintain`, `engram-evolve`,
  `engram-design`, `engram-routine`) now recommend `engram commit --fmt` for
  regenerating catalogs at acceptance. Skills may name reference CLI commands;
  they still never name runtime-specific paths or tools.
- The root README written by `engram init` and the example routines
  (`journal-cycle`, `daily-journal`, `weekly-review`, `monthly-review`) and
  project package guidance accept through `engram commit --fmt`; the journal
  package routines preview with `engram commit --dry-run --fmt`.

## 1.0.0-rc.14 — 2026-12-21

- **Breaking (experimental encrypted CLI):** the `engram encrypted …` group
  and its `--home DIR` plus 32-byte unlock key on standard input are
  removed. An identity is now a private key file, plaintext or sealed with
  a password (PBKDF2-SHA256, AES-256-GCM). `engram key new|public|password|list|import`
  manage it. `pull`, `push`, `sync`, `clone`, `status`, `commit` and
  `doctor --recover` take `--private-key FILE` and run over the encrypted
  transport when the checkout is encrypted; a marked checkout never falls
  back to plaintext and without a key fails with `trust`. `export`,
  `backup --pending` and `restore --pending` are top-level commands.
  Encrypted results are `{"transport": "encrypted", "encryption": {…}}`.
- The password of a sealed key comes from `--private-key-password-env NAME`,
  `--private-key-password-file FILE` or a terminal prompt. Without a source
  and a terminal the command fails at once. `--no-input` never prompts.
- Each encrypted clone keeps its private state in the user state directory
  (`$ENGRAM_STATE_DIR`, `$XDG_STATE_HOME/engram` or `~/.local/state/engram`),
  sealed under a key derived from the private key. Identity and checkpoint
  backups are removed: back up the key file. `engram key import --home DIR`
  migrates an rc.13 home and its bound clone.
- `restore --pending` runs on the active clone (`-s STORE`) and checks the
  archive against that clone's verified base; `--to` names the new review
  directory.
- `engram config encryption set|show|unset` records a clone's default key.
  A key is chosen from `--private-key`, then `ENGRAM_PRIVATE_KEY`, then the
  clone's setting, then `encryption.private-key` in `config.yaml`.
- **Local configuration:** Engram keeps user configuration in
  `$XDG_CONFIG_HOME/engram` or `~/.config/engram` (`ENGRAM_CONFIG_DIR`):
  `config.yaml` for preferences and `trust.json` for hook trust, sync grants
  and default keys, keyed by a checkout identifier so a `cp -r` copy is not
  trusted. rc.13 hook trust and grant registries migrate automatically
  (`engram config migrate [--dry-run]`); copied or unsafe entries are
  dropped and reported by `doctor`. New `engram config prune`,
  `config revoke` and `config show --user`. Default clones go to
  `$XDG_DATA_HOME/engram/stores`.
- **Temporary workspaces:** each operation uses one private directory under
  `$TMPDIR/engram-<uid>/` (`--tmp-dir`, `ENGRAM_TMPDIR`) and removes it when
  it ends, also on interruption. `--debug` (`ENGRAM_DEBUG=1`) keeps it with
  a trace; `engram doctor --clean-debug` removes kept workspaces.
- `tools/scoped/stage-github-root` takes `--private-key FILE --state DIR`.
- The wire profile `engram-scoped/v1` is unchanged: rc.13 and rc.14 peers
  share the same outer repositories.

## Unreleased — 2026-12-15

- Encrypted identity backups can preserve a signed observation using
  `--checkpoint`. A restored environment requires the original binding
  and refuses histories that omit the archived point. Standalone
  identity and pending work backups keep their existing formats.
- Encrypted queue workers divide large data-only backlogs at verified
  Git commits. Partial publications preserve previously shared subtree
  snapshots. Pending backups can contain several encrypted ranges
  within the existing combined ciphertext limit.
- Scoped encryption can verify and install histories spanning more than
  65,536 objects and 128 MiB across multiple bundles. Each bundle and
  snapshot retains its own limits. Large operations use a private disk
  workspace. Repeated checks within one command can reuse verified Git
  bytes after comparing the compressed database.
- New scoped clones and pending-work review copies install locally
  generated packs after verifying the Git closure. Large histories can
  be restored without allocating one physical file per object.
- The experimental CLI can back up a verified queue of accepted data
  commits offline and recover its exact Git history for separate review.
  `encrypted backup --pending` returns the archive digest required by
  `encrypted restore --pending`. Existing identity backups are unchanged.

- Release archives include the scoped encryption prerequisites, point
  validator source and standalone rehearsal tools. The host supplies
  the independently verified native executables.
- The experimental encrypted CLI adds a local queue inspection with
  `encrypted status --queue`, one-shot `encrypted sync --drain` and a
  bounded foreground `encrypted sync --watch DURATION`. Data workers
  batch accepted commits and stop for declaration changes or recovery.
  Queued writers can reconcile a closed update even on the last attempt.
  They integrate a verified competing child or a successor of their own
  publication without repeating an uncertain send.
- Scoped GitHub updates share an invocation-private SSH connection,
  compare the actual advertised parent before handoff and reconcile
  eligible concurrent updates. Scoped checkouts can reuse verified Git
  packs restored from local backups. Larger transport histories can be
  read in pages.

- Scoped encryption now reuses a sealed verification checkpoint, checks
  history with bounded snapshot memory and sends incremental directory
  changes. Earlier full snapshots remain readable. Upgrade all readers
  before using the incremental format.

- The experimental `1.0.0-rc.13` CLI adds [scoped encryption](docs/scoped-encryption.md)
  for synthetic trials. It supports environment identities, backups,
  signed publications, full clones, subtree exports and explicit sync.
  macOS ARM64 is the initial target. Linux support is under validation.
- Changes to public declarations require an explicit unlocked identity
  for local acceptance. Ordinary pushes refuse keyed histories, including
  histories whose current tree has no remaining key.

- Core v1 and the Git annex v1 now treat `.engram/pubkeys/` at every
  content directory as managed configuration. Public age and Ed25519
  pairs carry no roles. Each directory inherits its ancestors' pairs
  by union, with a limit of 256 distinct fingerprints per effective set.
  E111 covers invalid declarations, layout, component reuse and overflow.
  Traversed symbolic links still produce E103.
- Stores without declarations retain plaintext publication. With declarations
  anywhere in the tree, publishers must refuse plaintext by default. The
  first encrypted publication requires an independently pinned root signer.
  Changes to declarations require a signer from the previously accepted
  root set. Existing tool-specific files under `.engram/pubkeys/` now
  fall under the closed declaration grammar.

## 1.0.0-rc.12 — 2026-12-14

- Added `shared` with offline verification, explicit refresh and snapshot
  export. `sync --expect-remote BASE` guards publication on the exact branch
  and revision and stops on `base-changed` without replay or retry.
- **Incompatible change.** `sync` requires an existing remote branch. Use
  explicit `push` for branch creation. This protects deletions between runs.
- Audits read raw Git objects in one batch per traversal. Reusing an open
  store never bypasses object availability checks.
- Empty findings remain arrays. Rejected final candidates retain their
  changes. Initialization checks for unrepresentable directories in both modes.
- Moves fail early on policy violations and contract changes. Doctor separates
  editorial citations from catalog navigation, self-links and routine links.
- Added safe package installation, explicit catalog resolution, a scoped
  evidence reader, two-adapter exercises and a host-side routine controller.
  Updated the eight skills and their verified manifest. See the [upgrade
  notes](docs/release-notes.md#upgrade-from-rc11).

- Core v1 (2026-12-14) clarifies E503 sources and evaluability. Removing
  a record with unavailable link inputs makes the transition
  `indeterminate` while preserving established violations. Routine links
  remain subject to their own snapshot checks. Both the catalog and
  routines regions are materialized exceptions to the derived-state rule.

## 1.0.0-rc.11 — 2026-12-14

Clone synchronization. The store format, the core specification, and both
annexes are unchanged; the CLI contract adds commands and optional members.

- Added `engram sync [REMOTE [BRANCH]]`. It integrates the remote's accepted
  history exactly as `pull` does and publishes exactly as `push` does, and
  repeats both while the remote moves, up to `--max-attempts` (default 3, at
  most 10) with a short jittered backoff. Publication stays a conditional
  fast-forward; a remote branch deleted meanwhile is never recreated.
- A conflict, or a result that fails validation, stops sync before anything is
  published. By default the clone is restored exactly; `--keep-replay` keeps
  the replay for resolution. The result's `stop` names the conflicting paths
  and records, the local commit with its own subject, both tips, and the next
  commands.
- Added per-clone synchronization grants: `engram config sync grant`,
  `revoke`, and `show`. A grant lives in the user configuration directory,
  never in a store or its Git configuration, and binds one checkout to one
  exact remote URL and branch. With a grant, `commit` synchronizes after every
  commit it creates; `commit --sync` does so once without a grant and
  `--no-sync` skips it once. The commit result gains a nullable `sync`
  member, and the commit stays accepted whatever synchronization reports.
- Commands that change a clone now hold one advisory operation lock per
  clone. A second process waits up to 30 seconds (`sync --lock-timeout`), then
  fails with `concurrency` and the new `error.reason` `lock-busy`, naming the
  holder. Overlapping pulls on one clone no longer race.
- Errors may carry an optional closed `reason`: `lock-busy`,
  `retries-exhausted`, `local-changed`, `timeout`, `auth`,
  `split-destination`, or `destination-changed`.
- `status` gains a nullable `upstream` member with `ahead` and `behind` counts
  against the last observed remote tip, without network access.
- `pull --if-stale DURATION` returns `state: "fresh"` without network access
  when the clone integrated the remote within `DURATION` and the current
  branch contains the integrated tip; otherwise it is an ordinary pull.
- Sync refuses to observe or publish while a replay is active or any recovery
  is pending. A grant selects its own remote and branch, which need not be the
  upstream, and is bound to a random checkout identifier so that a checkout
  recreated at the same path never inherits it.
- `doctor` adds the required rows `sync.grant` and `sync.lock`.

## 1.0.0-rc.10 — 2026-12-14

Hardening of pull, push, clone, and replay before clone synchronization. No
store-format, normative, or command-surface change: the core specification
and both annexes are unchanged.

- Divergent replay now reports every file/directory collision. A sibling
  whose name sorts between a file and its descendants, such as `topic-keep`
  between `topic` and `topic/note.md` because `-` sorts before `/`, ended the
  scan early, so the replay could apply a changeset that turns a file into a
  directory, or the reverse, instead of reporting the conflict that Git annex
  §7.2 requires. Each path is now checked against every one of its component
  ancestors.
- A pull whose managed read observes `HEAD` or the accepted ref moving, such
  as two overlapping pulls on one clone, is now a `concurrency` error as in
  push. It was reported as a `repository` error.
- Preparation hooks no longer receive the HTTPS token. Their environment
  omits the variable that `ENGRAM_HTTPS_TOKEN_ENV` names, in addition to every
  `GIT_*` and `ENGRAM_*` variable. Engram's own network Git keeps the grant.
- Repository-network Git can no longer wait indefinitely. `ssh` runs in batch
  mode with a connect timeout and keepalive, so it never reads a passphrase,
  password, or host-key answer from the terminal. HTTP aborts a transfer
  below 1 KiB/s for a minute. Each clone, fetch, remote observation, and
  conditional push is stopped after ten minutes, and engram stops waiting for
  a descendant holding its output five seconds after the step ends. A step
  stopped this way is a `network` error; a push stopped after its update was
  dispatched stays `indeterminate`.

## 1.0.0-rc.9 — 2026-12-09

- Added two canonical skills for routines. `engram-routine` writes or changes
  a routine under the common write boundary: it starts from work that was
  done at least once, lays out the routine directory and its closed
  declaration, writes the instructions and their support files, declares
  execution state only when a run needs it, and reports that the host must
  bind the new routine tree before it runs. `engram-run` guides one run under
  an external authorization: it confirms the bound routine in the accepted
  state, reads the declaration and its support files as instructions for work
  that is already authorized and what they point to as data, makes outside
  effects safe to retry, and advances the execution state last. It is not a
  mutating skill; a run that changes the store does so under `engram-write` or
  `engram-maintain`.
- The skills annex (revision 2026-12-09) gains both sections and routing rows
  and counts five mutating skills. `using-engram` routes routine work to the
  two skills, `engram-design` refers the writing of a routine to
  `engram-routine`, and the release manifest, embed checks, and setup tests
  list eight skills. `setup` installs them with no code change.
- No store-format, normative, or CLI-command change is introduced: the core
  specification, the Git annex, and the routine declarations annex are
  unchanged.

## 1.0.0-rc.8 — 2026-12-09

### Routine directories (breaking draft format)

- A routine is now a directory, `<D>/.engram/routines/<slug>/`, whose
  declaration is the file `ROUTINE.md`. Support files sit beside it at any
  depth; `scripts/`, `references/`, and `assets/` are recommended names only,
  and a support file may be a program. The routine declarations annex is now
  v2 (revision 2026-12-09).
- The declaration frontmatter is closed and skill-shaped: `engram: routine/v2`,
  `name` equal to the directory name, `description` under the record
  description rules, `cron`, and the optional `state`. Any other field, a
  `name` that differs from the directory, an invalid `description` or `cron`,
  or an empty body produces E309 at the declaration.
- Only the directory form is a routine. A regular file
  `.engram/routines/<slug>.md`, the earlier single-file form, is a retired
  declaration: it is ignored and never decoded, it is not listed, bound, or
  linked to, and the new advisory W905 reports it at its path with a detail
  that names the move. It never makes a snapshot non-conforming, so a store
  that holds one, also in its accepted history, stays conforming and
  writable.
- A routine directory without `ROUTINE.md` produces E309 at the routine
  directory, and an entry below one with an invalid name or a kind that is not
  admitted produces E309 at its containing directory. A direct entry of
  `.engram/routines/` that is neither a routine directory nor a retired
  declaration produces E309 there. A symbolic link below `.engram/routines/`
  produces E103 at its own path, as in the schema and hook trees, and a
  routine directory that holds one is not listable.
- Links in routine Markdown, which is the declaration and every support file
  whose name ends in `.md`, are validated like links in a record body (E401,
  E403, E404). A destination may name a file or directory of the same routine;
  a destination into another routine or any other `.engram` path is E403.
  Routine Markdown must be UTF-8 with LF line endings (E108). Every other
  support file is opaque and is never decoded.
- The map of a directory that declares listable routines carries a generated,
  byte-exact routines region between `<!-- engram:routines -->` and
  `<!-- /engram:routines -->`, one line per routine with its name, cron, and
  description. The region is forbidden where the directory declares none and
  is independent of `catalog`. New finding E406 reports a missing, duplicated,
  unexpected, or stale region, and its detail names the lines to add or
  remove.
- `engram fmt` regenerates the routines region as it does the catalog region:
  only between markers that are already present.
- `engram mv` rewrites the inbound links of a moved record that it finds in
  routine Markdown.
- New command `engram routines` lists the routines of the selected store with
  path, cron, state name, and description, in text or JSON. It reads plain
  files and needs no Git. A routine directory that cannot be listed is
  reported and makes the outcome `issues`. Retired declarations are reported
  too, as `retired`, and do not change the outcome.
- Raw Git reading, managed reads, and the accepted audit admit nested
  directories, binary files, and executable files below a routine directory.
  They reject a symbolic link there with E103 and a gitlink with E309, and
  resolve neither. A retired declaration is an ordinary file of the logical
  tree in all of them, so a changeset can remove or replace it. Managed
  writes still record a newly added file as `100644`; an accepted `100755`
  file keeps its mode.
- Core specification revision 2026-12-09: E309 and its attribution, new E406
  and W905, the routines region in §5.2 and §10, and routine Markdown in
  §2.6. The traversal precedence of §2.4 and the Git annex are unchanged. The
  adapters annex binds a routine to the exact bytes of its whole routine
  tree.
- The bundled journal example and journal package use the directory form, and
  their maps carry the routines region.
- Conformance cases: the six routine cases now use the directory form, and
  twenty-two are added for missing declarations, declaration fields, support
  files, invalid entries, symbolic links, case-fold collisions, retired
  declarations and their conversion, links, text encoding, and the routines
  region.
- Upgrade: a store that holds single-file declarations stays conforming and
  writable with this release, and `check` reports W905 for each. Until it is
  converted, such a file is not a routine for Engram. Convert in place: move
  each `.engram/routines/<slug>.md` to `.engram/routines/<slug>/ROUTINE.md`,
  set `engram: routine/v2`, add `name` and `description`, add the two marker
  lines to the map of each directory that declares routines, run
  `engram fmt`, and accept the change with one ordinary `engram add` and
  `engram commit`. See the release notes.

## 1.0.0-rc.7 — 2026-12-08

- Routine declarations may now name their execution state. The routine
  declarations annex (revision 2026-12-08) adds the optional frontmatter field
  `state`: a logical name with the type-slug grammar, not a path, that a
  controller uses together with the store's identity to keep the state a
  routine carries between runs. Within one snapshot a state name may be
  declared by one routine declaration only; an invalid name, or every
  declaration of a repeated name, produces E309. The state itself stays
  controller-owned and outside the store, a controller that cannot keep it
  declines the declaration, and the name carries no authority. Because the
  name is independent of the declaration's path, the state can continue after
  a rename or move once the changed declaration is authorized again.
- `check` and every managed acceptance path validate the field. Declarations
  without `state` are unaffected; a declaration with `state` is rejected by
  earlier CLI versions as an unknown field. The CLI still does not bind,
  schedule, or execute routines, and it does not keep, locate, or read
  execution state.
- Added conformance cases `routine-valid-state`, `routine-invalid-state-name`,
  and `routine-duplicate-state`.

## 1.0.0-rc.6 — 2026-11-30

- Added an opt-in HTTPS credential for repository-network Git.
  `ENGRAM_HTTPS_TOKEN_ENV` names the environment variable that holds a token,
  and `ENGRAM_HTTPS_USERNAME` optionally overrides the default
  `x-access-token`. `clone`, setup acquisition, `pull`, and `push`, including
  their remote observations, offer the token only to the `https://` remote's
  exact host through an inline credential helper that names the variable, and
  refuse redirects while the grant is active. The token never reaches Git's
  argument list, repository configuration, temporary files, or results, and
  Git output used in diagnostics is redacted. A malformed, unset, or empty
  grant is a `usage` error before network access that names only the variable.
  Without the grant, behavior is unchanged.
- Repository locations that embed a password or token, such as
  `https://user:secret@host/path`, are now rejected by `clone`, `setup`, the
  manifest editor, `pull`, and `push`. Git would otherwise persist the secret
  in remote configuration and repeat it in diagnostics. A username without a
  password remains valid.
- `clone` now carries the same network hardening as `pull` and `push`: no
  askpass program, no ambient credential helper, plain `ssh`, no `ext::`
  transport, and no terminal prompt. Previously an interactive terminal could
  prompt for HTTPS credentials during clone.
- Changed `doctor` to validate the current accepted state by default, added
  `doctor --check-history` for explicit complete lineage diagnostics, and now
  report `validation_scope` in its closed result. Canonical skills, including
  `engram-design`, avoid routine validation and doctor or history passes during
  orientation, retrieval, and bounded writes.
- Added `diff --since REV` for an accepted-HEAD changed-path view and made
  revision diff resolution walk only commit objects to the oldest selected
  endpoint instead of projecting the complete accepted lineage.

## 1.0.0-rc.5 — 2026-11-30

- Added the canonical `engram-design` skill. It initializes a store or
  restructures an existing one through an interview with the human: it
  inventories the current design, proposes directories, placement rules, scoped
  record types, pinned context, and routine declarations, and implements only
  the approved proposal under the common write boundary, respecting the fixed
  schema files, protected records, and link rewrites of a restructure. The
  skills annex, `using-engram` routing, and release manifest list six skills.
  No store-format or CLI-command change is introduced.
- Added `examples/packages/`, a conforming snapshot without records that
  installs three reusable memory packages side by side: an editable activity
  journal with entry ids, source coverage, and three routine declarations;
  project memory organized by locally defined scopes; and people records with
  identity keys and default personal-data exclusions. Each package carries its
  own local schemas and takes its settings from the host. An integration test
  installs each package alone into a managed store.
- Added an examples index that describes every bundled example and how the two
  journal designs differ. Release archives include the new snapshot and index.
  No store-format or CLI-command change is introduced.

## 1.0.0-rc.4 — 2026-11-11

- Corrected the quick start and generic agent write example to use `note@v1`;
  their documented store and write commands now run in integration tests.
- Updated the sample directory layout and curated-schema copy guidance to
  distinguish inventory source names from versioned installed filenames.
- Added the complete English journal snapshot with 34 daily entries, five
  weekly reviews, one monthly review, a shared local review schema, and one
  host-owned routine declaration. All record references, definitions, and
  templates use the explicit version format supported by rc.3.
- Validate every bundled snapshot in CI, verify journal initialization without
  rewriting its records, and include the journal and fictional source fixtures
  in release archives. No store-format or CLI-command change is introduced.

## 1.0.0-rc.3 — 2026-11-11

### Explicit schema revisions (breaking draft format)

- Records select an exact contract with `type: name@vN`; installed definitions
  use `.engram/schemas/name@vN.md` with matching logical name, numeric version,
  and direct JSON Schema type constant. Bare names have no implicit revision.
- Several revisions coexist in one scoped family. Resolution never falls back
  to another revision or an ancestor family; missing revisions produce E310.
- Published schema semantics stay fixed (E504), definitions remain present
  (E505), and added revisions exceed the family maximum (E506). Record
  migrations still obey the base immutable or append-only policy.
- Typed links accept logical names across revisions or exact references.
  Agent workflows choose the highest numeric revision for new records unless
  explicitly instructed otherwise; ordinary edits retain the selected revision.
- CLI schema queries report reference and scope; `init --schema`, `new`,
  `schema show`, and `schema copy` require exact references. All bundled
  schemas, templates, skills, fixtures, and examples use the new format.
- Added a three-revision journal example and conformance and integration
  coverage for publication, retention, numeric ordering, and lifecycle rules.
- Fixed initialization of populated stores with asserted date formats: plan
  stability compares source trees instead of compiled validator functions.
- Existing draft stores require explicit conversion into a new managed
  lineage. There is no legacy mode or waiver of historical record policies.

## 1.0.0-rc.2 — 2026-11-11

### Unattended agent memory

- Core Agent Protocol P3 now permits direct reads of exact record references
  after map and pinned context. Discovery, contradiction/superseding checks,
  and absence claims retain catalog navigation and reformulated content search.
  Updated canonical skills, initialization guidance, and the minimal example.
- The generic session-context example reads maps and search results from one
  fixed accepted commit, excluding staged/unstaged drafts, untracked content,
  and caches, even if another writer advances acceptance during retrieval.
- Mutating skills distinguish pre-acceptance rejection from an accepted commit
  whose checkout reconciliation needs recovery. Runtime guidance consumes the
  existing acceptance/recovery evidence before any retry.
- Added a shared, owner-adopted unattended capture policy for trusted project
  instructions: bounded local writes without repeated prompts, useful capture
  at completed work steps, and no write when nothing new was learned. Setup
  continues to install discovery and skills without granting write authority.
- Curated `fact` schema version 2 clarifies that an absent or null `valid_until`
  means no known validity end, not fresh verification. Its prose preserves the
  evidence date and calls for source verification when current accuracy matters.
  Existing installed schema copies remain local; adoption is explicit.

## 1.0.0-rc.1 development baseline (not separately published)

### Standard

- Added a bounded managed-state conformance target for the current accepted
  commit, raw-tree projection, snapshot, and writable presentation, distinct
  from complete managed-store conformance over every accepted snapshot and
  transition. Managed writers and synchronizers retain their existing complete
  lineage obligations.
- Added the normative routine-declarations annex: each optional routine is a
  Markdown file in a local `.engram/routines/` directory with a closed UTC
  five-field cron profile and instructions in its body. Declarations are
  runtime-neutral intent, never authority, hooks, or runtime state.
- Added deterministic hierarchical `prepare-changeset` hooks: hooks may live
  under any logical directory, activate from the frozen initial changeset's
  affected subtrees, execute by ordering band then full logical path, and bind
  trust to the exact applicable base set. Cache remains root-only.
- Added the non-normative project setup manifest `engram.yaml`, separating
  versioned repository and harness intent from the materialized local paths in
  `MEMORY.md`. Declarative stores use the ignored `.memory/` namespace while
  external imperative attachments remain independent.
- Standardized project-level `MEMORY.md` attachment registries so one
  runtime-neutral manifest can discover several independent stores while
  retaining the Agent Protocol's trust and authority boundary. Runtime
  entrypoints now point to that registry instead of duplicating store paths.
- Clarified that draft check-code identities remain changeable through
  prereleases and become append-only at the first stable release (`v1.0.0`),
  matching the repository's stated release-candidate compatibility policy.
- Generalized adapter skill verification to independently trusted distribution
  digests rather than assuming that a public release already exists.

### Public project

- Reworked the README around distinct user, agent-integrator, and standard-
  implementer paths, with a tested end-to-end quick start and visible project
  status badges.
- Added real Codex, Claude Code, and generic filesystem-agent integrations,
  including bounded retrieval, JSON feedback, attachment, trusted-skill, and
  managed-write examples.
- Added a security policy, support guide, contribution workflow, structured
  issue forms, a pull-request checklist, and Dependabot configuration.
- Included the public project policies and agent-integration examples in
  release archives so links from the packaged README remain self-contained.
- Recast the completed implementation roadmap as a delivery record, removed
  stale references to a future CLI, and distinguished release readiness and
  deferred shell completions from published state.

### Reference implementation

- Changed `check --accepted` and default declarative `setup` acquisition to
  validate only the current managed state. Added `check --history` and
  `setup --check-history` for explicit complete lineage audits, and report
  `validation_scope` on clone results and each setup attachment.
- Added static validation and managed Git projection for routine declarations,
  including E309, the closed UTC cron profile, and the routine annex in the
  reported and audited normative rule-set identity. The CLI still does not
  bind, schedule, or execute routines.
- Added local `config attachment add/remove`, `config harness`, and
  `config show` commands for idempotent, comment-preserving edits to project
  `engram.yaml`. Configuration remains separate from explicit `setup`: these
  commands never acquire stores, reconcile attachments, or install skills.
- Extended `setup` to read strict project-root `engram.yaml`, acquire missing
  current-state-validated stores below `.memory/<name>`, maintain the root
  ignore rule,
  reconcile only declarative attachments, and install the selected harness in
  one idempotent flow. Existing clones are verified without fetching, CLI
  `--harness` overrides the manifest without editing it, and removed entries
  are detached without deleting their repositories.
- Changed `attach` and `detach` to manage the versioned attachment block in
  project `MEMORY.md`, retaining an empty registry after the last detach, and
  added idempotent `setup --harness codex|claude-code` to install the embedded,
  digest-verified canonical skills plus a bounded runtime-entrypoint pointer.
  Setup migrates the exact previously CLI-owned adoption block without treating
  similar project prose as owned state.
- Made human CLI discovery follow Git-style conventions: an empty invocation
  shows root help, root commands are grouped by workflow with short
  descriptions, group help describes its subcommands, and incomplete known
  commands print contextual usage. Close command misspellings receive bounded,
  deterministic suggestions while JSON protocol output remains unchanged.
- Hardened initialization and clone recovery against concurrent lifecycle,
  target, stage, and publication-plan replacement. Recovery now seals the
  approved plan bytes, binds observations to descriptor-derived physical
  identities, and revalidates the published root before rollback.
- Made productive Git invocations opt into long-path support and materialized
  retained filesystem identities before mutable boundaries, including draft,
  attachment, staging, guard, journal, rendezvous, and pull observations. This
  closes Windows-specific identity races and long-path failures.
- Added deterministic regression coverage for disappearance, replacement, and
  rollback races, including Windows amd64 and arm64 build coverage.

### Initial reference implementation

- Completed implementation milestones M0–M6: deterministic portable
  conformance, raw managed-Git reads, safe draft helpers, managed acceptance
  and recovery, exact linear synchronization, advisory diagnostics, and the
  complete documented command surface.
- Added deterministic cross-platform release archives for macOS, Linux, and
  Windows on amd64 and arm64, with checksums, machine-readable provenance,
  canonical skills, operator documentation, compiled-dependency licenses, the
  Go license, and Unicode generated-data provenance.
- Added compatibility CI across Go 1.25 and 1.26 on macOS, Linux, and Windows,
  plus race, offline, vet, fuzz-smoke, formatting, module, shell, and repository
  gates. Tagged releases re-run that workflow before a least-privilege publish
  job can create a GitHub release.
- Declared the embedded default CLI version `1.0.0-rc.1`. The standard,
  finding identities, and JSON v1 protocol remain release-candidate interfaces
  until the final `v1.0.0` publication.

### Documentation architecture

- Closed the implementation-facing ambiguities found in the final baseline
  review: E603 now covers only grammatically valid raw entries that core prunes
  without another `E` finding; the final candidate exists before final
  validation; hook programs receive their absolute base-materialization path;
  the core base-state definition is binding-neutral; and E503 explicitly
  includes required frontmatter wikilinks. CLI and plan wording now consistently
  distinguishes working drafts, initial and final candidates, accepted state,
  and the accepted ref.
- Simplified the v1 documentation around one authority per layer: the
  core owns snapshot semantics, transitions, validation, and the Agent
  Protocol; the Git annex owns managed history and acceptance; the CLI
  contract owns observable command behavior; the implementation plan
  owns sequencing and release gates.
- Reduced the core glossary to `snapshot`, `store`, `managed store`, and
  `consumer`. File kinds are now defined with layout, schema files with
  the type system, and all write-lifecycle terms together in §8.1.
- Consolidated traversal precedence and finding evaluability instead of
  restating them in schema, hook, and validation sections. The exact
  preparation-hook machinery remains normative in core Appendix C.
- Reorganized the Git annex around a short binding and phased
  transaction. Raw Git projection remains normative in Appendix A;
  locking, fingerprints, durable recovery, ABA handling, and idempotent
  reconciliation remain normative in Appendix B.
- Made the canonical skills annex non-normative guidance. Independent
  bootstrap trust and map-plus-`pinned` co-reading now live in the core
  Agent Protocol, so agent conformance has one source.
- Replaced duplicated adapter, CLI, and roadmap algorithms with links to
  their normative owners. The public CLI commands, JSON v1 shapes,
  statuses, error classes, safety guarantees, and milestone gates remain
  explicit.
- Corrected cross-document drift around path identity, provenance,
  temporal facts, journal granularity, optional catalogs, root README
  content, and universal versus domain timestamps. The minimal example's
  embedded protocol now matches the canonical skeleton.

### V1 draft assembled

- Defined portable, self-describing snapshots with directory maps,
  typed markdown records, lexical schema resolution, the mandatory
  low-ceremony `note` baseline, checked links, deterministic catalogs,
  derived-state boundaries, and an Agent Protocol.
- Closed deterministic behavior for Unicode names, UTF-8/LF text, YAML
  1.2.2 values and exact numbers, the JSON Schema profile, CommonMark
  parsing, link resolution, catalog serialization, finding identity,
  ordering, causal suppression, and complete versus indeterminate
  transition evaluation.
- Added the runtime-neutral `prepare-changeset` protocol with base-state
  selection, ordered exact hook sets, external trust, disposable
  materializations, stable private capture, one executor, and final
  validation.
- Added the normative Git-managed-store binding: exact root ownership,
  byte-transparent worktrees, linear accepted history, complete lineage
  audits, staged initial candidates, compare-and-swap acceptance,
  preservation of unrelated drafts, crash recovery, and exact linear
  synchronization without merge or automatic text conflict resolution.
- Added E1xx–E6xx conformance findings and W9xx warnings. W902 was
  retired because portable validation has no stable age input; age-based
  orphan analysis is advisory. Codes remain draft identifiers until v1.
- Added the non-normative reference CLI contract, phased Go
  implementation plan, curated schema inventory, runtime adapters,
  canonical skills guidance, minimal example, and seed conformance
  fixtures.
- Removed the earlier profile mechanism from v1. Curated schemas are
  copied individually and become ordinary local schemas; only the root
  `note` type is mandatory.
