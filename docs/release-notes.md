# engram 1.0.0-rc.7 release notes

This prerelease lets a routine declaration name the execution state that its
host keeps between runs. It also carries the rc.6 HTTPS credential and bounded
`doctor`, and the rc.5 skill and packages, none of which was published as a
separate release. The only store-format change is the new optional routine
field; stores that do not use it need no change.

## Named routine state

- A routine declaration can add an optional `state` field to its frontmatter:

  ```markdown
  ---
  engram: routine/v1
  cron: "17 2 * * *"
  state: daily-journal
  ---
  ```

  It names the state the routine carries from one run to the next, such as a
  source cursor, the last accepted change, or a record of effects already
  delivered.
- The name is a slug of 1–64 characters from `[a-z0-9-]`, not a path, and it
  need not equal the declaration's filename. A snapshot may declare each name
  in one routine declaration only. `check` and managed acceptance report E309
  for an invalid name and at every declaration of a repeated name.
- The state stays with the host, outside the store. A host keys it by the
  store's identity and the name, so it can continue after the declaration is
  renamed or moved and authorized again. A host that cannot keep named state
  declines the declaration. The CLI does not keep, locate, or read it.
- Earlier CLI versions reject a declaration with `state` as an unknown field.
  Upgrade every writer and validator of a store before adding the field.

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
  the other canonical skills; the skills annex and `using-engram` routing now
  list six skills.
- [`examples/packages/`](../examples/packages/README.md) installs three reusable
  memory packages, journal, project, and people, side by side in one conforming
  snapshot without records. Each carries its own local schemas and lists the
  settings its host supplies. An [examples index](../examples/README.md)
  describes every bundled example, and release archives include both.

Stores created with rc.3 or later need no change. The inherited rc.3 format and
upgrade notes follow.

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
