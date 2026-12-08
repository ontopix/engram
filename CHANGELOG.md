# Changelog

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
