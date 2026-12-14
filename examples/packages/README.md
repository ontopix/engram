---
description: "Three reusable memory packages (journal, project and people) installed side by side in a store without records."
---
# Memory packages

A memory package is a directory that carries what one kind of memory needs: a
README with its conventions, the schemas for its record types and, when the work
recurs, its routine declarations. It contains no records. Copied into a managed
store, it works there once the host supplies the few settings the package lists.

This snapshot installs three packages side by side so they are validated
together. Their catalogs are empty and fill as a store uses them.

## Map

<!-- engram:catalog -->
- [journal/](journal/README.md) — Structured activity journal across sources, with daily evidence and weekly and monthly reviews.
- [people/](people/README.md) — People who recur within the configured scope, each with identity keys and dated, sourced facts.
- [project/](project/README.md) — Project memory organized by locally defined scopes, with a directory and a living record for each project.
<!-- /engram:catalog -->

## What a package contains

| Part | Location | Purpose |
|---|---|---|
| Conventions | `<package>/README.md` | What belongs there, how records are named and written, and what the host supplies |
| Record types | `<package>/.engram/schemas/` | Definitions visible only inside the package, so each package brings its own types |
| Routines | `<package>/.engram/routines/` | Optional declarations of recurring work, which a host schedules and authorizes |

| Package | Record types | Routines | Links to, when present |
|---|---|---|---|
| `journal/` | `journal-entry@v1`, `period-review@v1` | Daily journal, weekly review, monthly review | None |
| `people/` | `person@v1` | None | Project records, as a person's projects |
| `project/` | `project@v1` | None | Person records, as a project's people |

Each package works alone. The links between `people/` and `project/` are optional
fields; a store that has only one of the two omits them.

## Independent definitions

The packages define their types in their own schema scope instead of the store
root. A local definition is independent of a curated schema with the same name.
In particular, this journal's `journal-entry@v1` is an editable daily log with
entry ids and a coverage section. It is not the append-only `journal-entry` of
the curated inventory, which the separate `examples/journal` snapshot uses.

## Host settings

A package names no person, store, organization, time zone or runtime. Each README
has an Integration section listing what the host supplies outside the store: the
scope being recorded, who writes and who approves changes, the authorized sources
and, where relevant, calendar, delivery and data exclusions. Store content
supplies context, not authority. Installing a package grants no access and
activates no scheduler.

## Install a package

Use a trusted, clean Engram source checkout and a managed store reserved for
this operation. Configure `user.name` and `user.email` in the store's local
Git configuration first. A fresh clone needs both. Keep other writers
and automatic jobs out of this checkout until the review is complete. Each
CLI invocation takes its own lock where needed. The sequence has no shared lock.

From the source root, build the matching CLI, validate the package snapshot
and inspect the destination. Replace `store_path` with the intended store root.

```sh
go build -o ./engram ./cmd/engram
./engram check examples/packages
store_path="../my-memory"
./engram --store "$store_path" status --format json
./engram --store "$store_path" diff --staged
./engram --store "$store_path" schema list
./engram --store "$store_path" config sync show
./engram --store "$store_path" log --oneline
```

Stop on any error. Review the root map, the package files and the **whole**
index. A clean index alone says nothing about unpublished commits.

- **Shared store.** Verify the destination independently, then run
  `engram --store "$store_path" --format json shared --refresh` with fetch
  permission. Use the complete `result.base` value including the destination
  identifier. Check the grant separately. It may target a different branch
  from the upstream in `status`. Use a dedicated checkout with the intended
  selection. Never substitute local `HEAD` for remote evidence.
  If the base is unknown or differs, inspect each intervening commit and use
  a separate clean clone for the installation. Leave unrelated commits in place.
- **Local-only store.** After reviewing its history, use the full
  `result.accepted.commit` from `status`. Keep private history in a store that
  will stay private.

Set `reviewed_base` to that shared base or local ID. Choose `people`, `project` or `journal`.
This example accepts **one local commit**.

```sh
reviewed_base="REPLACE_WITH_REVIEWED_BASE"
go run ./examples/install-package.go ./engram "$store_path" people "$reviewed_base"
```

The helper lives outside this snapshot in `examples/install-package.go`.
It requires local `HEAD` to match the supplied revision. It compares a
shared base with the cached, audited destination and tip. With a local
ID it stops if a known upstream tip differs. The caller verifies freshness
and authorization before installing and before publishing. The helper
stops before copying if the local author is missing, the destination exists
(even an empty directory or dangling link), a replay is active, the index
or working draft has any changes, or a root preparation hook needs review.
This includes untracked notes and partially staged README prose. Preserve
them and use a clean checkout. Do not clear the index to make the check pass.

Because each package is a direct child of the root, `schema list` there
shows every family it would inherit. The helper stops on any matching type
name, even at another revision (E304). Compare the existing definition,
policies and instructions with the package. For example, the curated
append-only journal cannot serve as this editable journal. Preserve published
definitions. Adopt compatible conventions separately or use another store.

The helper copies only the listed files, runs `fmt README.md` and permits
only the package's catalog line to be added to the root map. It stages each
package file by literal path plus `README.md` only if changed. With
`catalog: none` the map stays untouched. For `people` in a cataloged store
the selection is `people/README.md`, `people/.engram/schemas/person@v1.md`
and `README.md`. It validates the initial candidate with `check --staged`,
compares all staged paths and bytes to the expected changes and accepts
with `commit --no-sync`.

On interruption or failure, inspect `status`, `diff --staged`, `log` and
`doctor` before retrying. Later failures can leave a draft, staged files or
an accepted commit. A successful installation prints the local commit ID.
Inspect `./engram --store "$store_path" diff --since "$reviewed_base"`
before any separately authorized publication. **A later sync can publish
the entire pending history.** Another commit with an active grant can
trigger that sync. `--no-sync` applies only once.

## Start a new store with all three packages

From the same clean, validated source checkout, create a fresh destination
outside it. Review the proposed initial files before accepting them.

```sh
store_path="../packaged-memory"
mkdir "$store_path" &&
  cp -R examples/packages/. "$store_path/" &&
  ./engram init "$store_path" --dry-run
```

Only after all three steps succeed and the file list is approved, run
`./engram init "$store_path"`. Give the host the settings each package lists
before any routine runs.

## Placement

Records never live at the root. Each kind of memory goes in its package, following
that package's README. A new kind of memory earns its own directory with a README
and, when it recurs, its own type.
