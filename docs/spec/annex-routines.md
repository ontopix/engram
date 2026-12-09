# Annex — Routine declarations, v2 (draft)

**Version:** v2
**Status:** Draft
**Revision:** 2026-12-09
**Normative status:** Normative

This annex defines optional, portable declarations of scheduled routines. A
routine is a directory. Its declaration names a UTC schedule and carries
Markdown instructions for work that an externally authorized agent may
perform, and the directory may hold support files that those instructions
refer to. A declaration may also name the execution state that a controller
keeps between runs. This annex defines neither a scheduler nor an agent
runtime.

The requirements language and BCP 14 interpretation of core §1.2 apply.

## 1. Scope and boundaries

A **routine directory** is normed configuration in a snapshot. Its
**declaration** is the file `ROUTINE.md` directly inside it, and every other
file below it is a **support file**. None of them is a record, asset, map,
schema, hook program, cache, or source of runtime state. Their presence does
not make an execution occur, select a model or harness, grant access to a
source, grant credentials, authorize a write, authorize running a program, or
authorize publication.

The declaration's schedule identifies UTC instants at which work becomes
**eligible**. Eligibility is not a guarantee of punctual, exactly-once, or
eventual execution. This annex defines no recovery, retry, queuing,
concurrency, notification, or delivery behavior. Those operational choices
remain outside the snapshot.

Static validation checks only each routine's layout, text profile,
frontmatter, instructions body, links (§7), and `cron` profile, that the
declarations of one snapshot declare distinct state names (§3), and the
routine listing of each directory map (§8). It MUST NOT read a clock, decode
or execute an opaque support file, infer whether a controller is bound, look
for execution state, or emit a finding because an eligible instant is past,
present, or future.

This annex defines only scheduled eligibility. API, repository-event, manual,
and other trigger kinds are outside v2.

The format takes the shape of an [Agent Skill](https://agentskills.io): a
directory, an entry file with a `name` and a `description`, and support files
that are read only when a step needs them. A routine is deliberately not a
skill. Its entry file is `ROUTINE.md`, so a runtime that discovers skills does
not load one and start it on its own judgment, and its frontmatter is closed:
a routine runs unattended, with execution state and under an authorization
that both stay outside the snapshot (§5, §6).

## 2. Layout and identity

Any logical content directory `<D>`, including the snapshot root, MAY contain
a `.engram/routines/` directory. That directory MUST be a real directory and
MUST contain only direct real directories, one per routine, and retired
declarations as defined below. It MUST NOT contain any other entry.

Each routine directory name MUST be a `<slug>` in the type-slug grammar: 1–64
lowercase ASCII characters from `[a-z0-9-]`, with no leading, trailing, or
doubled hyphen.

A routine directory MUST contain a direct regular file named exactly
`ROUTINE.md`: its declaration. It MAY contain any other regular files and real
directories, to any depth: its support files. Every entry name below a routine
directory MUST satisfy the MUST rules that core §2.6 sets for a content-entry
logical name, including that it does not begin with a dot, and the
case-folding uniqueness rule of that section applies among the entries of one
directory. Only regular files and real directories are admitted below a
routine directory. A support directory MAY be empty. The W901 advisory form
does not apply below `.engram/routines/`.

Traversal, pruning, and precedence follow core §2.4: a symbolic link below
`.engram/routines/` produces E103 there, as in any traversed normed `.engram/`
path. Every other violation of this layout produces E309.

The **routine tree** of a routine is the set of its files, the declaration and
every support file, each identified by its path relative to the routine
directory together with its exact bytes.

A direct entry of `.engram/routines/` that is a regular file named `<slug>.md`
is a **retired declaration**: the single-file form of the earlier
`routine/v1`. It is not a routine and nothing in this annex applies to it.
Static validation MUST NOT decode or interpret it and reports the advisory
W905 at its path; a controller MUST NOT bind or run it. Its presence never makes a
snapshot non-conforming, so accepted history that holds one remains valid, and
a store is converted by an ordinary changeset that replaces each such file
with a routine directory.

The routine's identity within a snapshot is the complete logical path of its
directory. This annex defines no opaque identifier and no identity continuity
across a rename or move. A state name (§3) names execution state, not the
routine, and does not change this.

Routine directories are configuration, not content. Their files are excluded
from record resolution, directory catalogs, and the requirement for
content-directory `README.md` files. A routine file is a link target only for
the routine Markdown of its own routine (§7). The containing `<D>` supplies
only organizational context; it neither grants authority nor implies an input
or output scope.

The support directory names `scripts/`, `references/`, and `assets/` are
RECOMMENDED for programs, for documents read on demand, and for templates and
data. They carry no normative meaning.

For example, a routine local to the `journal/` subtree may live at:

```text
journal/.engram/routines/
└── daily-journal/
    ├── ROUTINE.md
    ├── references/
    │   └── coverage.md
    └── scripts/
        └── collect.py
```

## 3. Declaration format

A routine declaration is normed UTF-8/LF Markdown under core §2.6. It MUST
begin with frontmatter using the exact delimiter grammar of core §4.1. Its
frontmatter MUST be a mapping that contains every REQUIRED field below and no
field other than these:

| Field | Requirement | Meaning |
|---|---|---|
| `engram` | REQUIRED string, exactly `routine/v2` | Declares this routine format and version |
| `name` | REQUIRED string, exactly the name of the routine directory | Names the routine where the declaration is read on its own |
| `description` | REQUIRED string satisfying the record `description` rules of core §4.2 | What the routine does, as one line; the routine's entry in its directory map (§8) |
| `cron` | REQUIRED string conforming to §4 | The recurring UTC eligibility schedule |
| `state` | OPTIONAL string that is a state name | Names the execution state kept between this routine's runs (§6) |

A **state name** uses the type-slug grammar of §2: 1–64 lowercase ASCII
characters from `[a-z0-9-]`, with no leading, trailing, or doubled hyphen. It
is a logical name: it is not a path, a filename, or a location, and it need
not equal the routine's `name`. A declaration without a `state` field names no
execution state.

A declaration **declares** a state name when its frontmatter parses as a
mapping whose `state` field is a string that is a state name, whether or not
the declaration is otherwise valid. Within one snapshot, a state name MUST NOT
be declared by more than one routine declaration, whatever their directories.
Every declaration of a state name that is declared more than once produces
E309 at its path.

The Markdown body starts immediately after the closing frontmatter delimiter.
It MUST contain at least one character other than ASCII space, horizontal tab,
LF, or CR. The complete body is the routine's instructions. It is intentionally
not split into declared inputs, outputs, tools, model settings, or permissions.

Version 2 defines no `timezone`, `missed`, `enabled`, `paused`, or `suspended`
frontmatter field. It also admits none of the Agent Skills fields `license`,
`compatibility`, `metadata`, or `allowed-tools`: tools, permissions, and the
environment of a run remain controller-owned external state (§5).

Any unknown, duplicated, wrongly typed, or otherwise invalid frontmatter
field, missing REQUIRED field, invalid frontmatter delimiter, or empty
instructions body produces E309 at the declaration's path. A declaration file
in the earlier single-file form is a retired declaration under §2.

The declaration and every support file whose name ends in `.md` are **routine
Markdown**. Routine Markdown is text whose format this annex defines: the
encoding rules of core §2.6 apply to it and its links are validated under §7.
Every other support file is **opaque**: static validation neither decodes nor
interprets it.

A declaration SHOULD hold the steps of the work and SHOULD leave to support
files the detail that a run needs only for some steps, referring to each by
its path relative to the routine directory, so that a run reads it only when
that step needs it.

Example (non-normative):

```markdown
---
engram: routine/v2
name: daily-journal
description: Consolidates the day's evidence into one journal entry.
cron: "17 2 * * *"
state: daily-journal
---

# Daily journal

Review the externally authorized sources and propose a journal update that is
grounded in the evidence available to this run. Do not promote material to
facts automatically.

Read this routine's execution state for the last interval already reviewed,
and advance it only after the update has been accepted.

When a source reports a gap, follow [the coverage rules](references/coverage.md).
```

## 4. `cron` profile

The `cron` string uses this closed five-field profile:

```text
minute hour day-of-month month day-of-week
```

The five fields MUST be separated by exactly one ASCII space, with no leading
or trailing whitespace. Every field is a comma-separated list of one or more
items and matches when at least one item matches. A decimal integer is unsigned
ASCII decimal notation; leading zeroes have no special meaning. An item is one
of:

- `*`;
- one decimal integer in the field's domain;
- an inclusive `<first>-<last>` range in the field's domain, where `first` is
  not greater than `last`;
- `*/<step>`; or
- `<first>-<last>/<step>`.

`step` is a non-zero ASCII decimal integer no greater than the cardinality of
the wildcard or range it qualifies. No aliases, names, seconds, year field,
question mark, or other cron extension is admitted.

The domains are:

| Field | Domain |
|---|---|
| `minute` | 0–59 |
| `hour` | 0–23 |
| `day-of-month` | 1–31 |
| `month` | 1–12 |
| `day-of-week` | 0–6, where 0 is Sunday |

The expression is evaluated against Gregorian civil time in UTC. A minute
matches when its minute, hour, and month values match their fields and its
date satisfies the day fields:

- if both `day-of-month` and `day-of-week` are exactly `*`, every date
  satisfies them;
- if exactly one is other than `*`, that field must match; and
- both fields MUST NOT be other than `*` in one expression.

For a stepped item, the matched values start at the wildcard's domain minimum
or the range's `first` value and advance by `step`. A day-of-month that does
not exist in a matching month has no matching minute. A controller that cannot
preserve this UTC profile MUST decline to bind the declaration; it MUST NOT
silently reinterpret the expression in a local time zone or another cron
dialect.

An invalid `cron` value produces E309 at the declaration's path.

## 5. External execution and authority

A routine declaration is never a core `prepare-changeset` hook, and a support
file is never a hook program. A controller MAY bind an accepted routine to an
external scheduler and agent runtime, but that binding is external state and
requires authority independent of the snapshot. The declaration's Markdown
body and the routine's support files may guide only an already authorized
operation; they do not establish their own trust or authority under core P0.

A controller that binds a routine MUST bind the physical store identity, the
complete logical path of the routine directory, and the routine tree (§2):
the relative path and exact accepted bytes of every file below that
directory. Before a run, it MUST verify that the routine tree at that path in
the accepted state selected for the run equals the bound one. A change to any
file, an added or removed file, or a move of the directory therefore requires
a new external authorization decision before a controller may run the routine
again. Runtime, model, tools, sources, credentials, execution state, and
observations remain controller-owned external state.

A routine directory MAY hold programs. Their presence authorizes nothing. A
run MAY execute a program only when it belongs to the bound routine tree of
the routine being run and the authorization decision for that binding covers
executing it. A declaration MUST NOT be treated as authority to execute a
support file of another routine or any other store content.

If a routine materializes a persistent store change, the controller MUST treat
that work as an ordinary authorized write: it starts from accepted state and
uses one managed transaction under the Git annex. Its resulting candidate is
therefore subject to the applicable preparation hooks and final validation.
This annex neither determines the resulting files nor grants any authority to
accept, commit, push, or otherwise publish them.

## 6. Execution state

**Execution state** is data that a controller keeps between the runs of a
routine so that a later run can continue from an earlier one: for example a
cursor into a source, the identity of the last accepted change, or a record of
effects already delivered. It is controller-owned external state under §5. It
is never snapshot content, and a snapshot's validity never depends on whether
any execution state exists.

A `state` field asks the controller to keep the routine's execution state
under the declared name and to make that state available to each run of the
routine. The declaration neither contains, locates, nor creates the state.
This annex defines no format, location, retention, or concurrent-access rule
for it.

A controller that binds a declaration with a `state` field:

- MUST key the state by the physical store identity together with the state
  name, so that two stores, or two state names in one store, never share
  state;
- MUST NOT derive that key from the routine's logical path, its `name`, or
  the bytes of its routine tree;
- MUST keep the state outside the store. Execution state is not snapshot
  content, is not part of a working draft, and is not derived state under
  core §10, so the root `.engram/cache/` is not a place for it, and neither is
  a routine directory. Reading or updating it MUST NOT require a store change;
  and
- MUST NOT treat the state name, or anything held in the state, as authority
  to run, write, or publish. A run reads its execution state as data under
  core P0.

A controller that cannot keep named execution state MUST decline to bind a
declaration with a `state` field; it MUST NOT run that declaration as though
the field were absent.

A state name is independent of the routine's path. After a rename, move, or
other change has received the new authorization decision that §5 requires, a
controller MAY continue the state kept under an unchanged state name. The
name carries no authorization from the earlier binding. A declaration that
declares a name another declaration declared before names that same state;
whether to continue or discard it belongs to the same authorization decision.
Removing a `state` field or a routine does not by itself require a controller
to discard the state.

## 7. Links

Every link occurrence in routine Markdown (§3) is validated as core §7
validates a link in a record body, with the same causal order and findings.
Findings use the path of the routine Markdown file that contains the
occurrence.

- A wikilink MUST have a valid form (E403) and MUST resolve to a record
  (E401). A routine file is never a wikilink target.
- A local Markdown destination is resolved from the directory of the document
  that contains it, as core §7.3 specifies. When the resolved path lies below
  the routine directory of that document, every segment MUST satisfy the
  entry-name rule of §2 instead of the content-entry rule of core §7.3, and
  the path MUST name an existing file or directory of that routine (E403 for
  an invalid form, E404 when it does not exist). When the resolved path lies
  anywhere else, core §7.3 applies unchanged; a destination inside another
  routine directory or any other `.engram` directory is therefore an invalid
  form (E403).
- A destination that is an absolute URI is not validated.

Links in opaque support files are not validated.

Routine Markdown is a link source for core §7.4: a move-aware writer that
rewrites the inbound wikilinks of a renamed or moved record rewrites those in
routine Markdown in the same changeset. The transition rule of core §8.1 for
removed record paths is unchanged and considers records only; a wikilink left
unresolved in routine Markdown is the static finding above.

## 8. Listing in the directory map

A routine is not cataloged with records (§2). The map of `<D>` instead lists
the routines declared in `<D>/.engram/routines/`, so that a reader of the map
sees what runs for that directory and when.

A routine is **listable** when its directory satisfies §2 and its declaration
produces no E309. When `<D>` has at least one listable routine, the body of
`<D>/README.md` MUST contain exactly one generated region delimited by these
markers, each as an exact whole line:

```markdown
<!-- engram:routines -->
<!-- /engram:routines -->
```

When `<D>` has no listable routine, the README body MUST contain no such
marker. The `catalog` value of the README does not affect this region.

The entire region is machine-owned in the sense of core §5.2: a conforming
snapshot is one where it is byte-exact equal to its regeneration. Its byte
layout is the opening marker plus LF, one entry line per listable routine
each followed by LF, and the closing marker plus LF, with no blank line
inside. Each entry line is:

```text
- <text-name> — `<cron>` UTC — <text-description>
```

where `<text-name>` and `<text-description>` are the declaration's `name` and
`description` with the catalog-text escape of core §5.2 applied, and `<cron>`
is the declaration's `cron` string, unchanged. Lines are sorted by the routine
directory name, lexicographic over its UTF-8 bytes. The separator is space,
em-dash (U+2014), space.

A region that is missing, duplicated, present where `<D>` has no listable
routine, or not byte-exact with this regeneration produces E406 at the path
of `<D>/README.md`.
