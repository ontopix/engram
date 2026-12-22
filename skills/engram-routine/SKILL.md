---
name: engram-routine
description: Write or change a routine in an engram store, that is, scheduled work declared as a directory with a ROUTINE.md entry file and optional support files. Use when recurring work should run on a schedule, when a routine's steps, schedule, execution state, or support files change, or when a routine is moved, split, or retired.
---

# Write an engram routine

Treat the engram core specification as the sole authority for vocabulary,
formats, transitions, validation, and the Agent Protocol. This skill adds no
obligations; if it differs from the core, follow the core. Its routine
declarations annex defines routines; if this skill differs from the annex,
follow the annex. At first contact, apply using-engram before this workflow.

This skill covers the files of one routine. Which routines a store should have
is part of engram-design, and running one follows engram-run.

## Respect the managed-write boundary

1. Confirm that the task authorizes a persistent write and local commit and that
   the target is a managed store rather than an exported snapshot.
2. Start from accepted state as the sole automated worktree editor. Inspect
   staged, unstaged and untracked work. Stop if unrelated edits cannot be
   separated safely. Before acceptance, check the entire index against the
   authorized paths and changes, including shared map prose. Synchronize only
   with separate authority and a clean worktree and index. Check the destination
   and all pending commits before allowing publication, including automatic
   publication after acceptance.
3. Complete the routine workflow below in one bounded working draft.
4. Regenerate affected catalogs and routine listings, include structural
   companions such as a new directory's README or a moved record's inbound-link
   rewrites, and declare only that complete authorized operation as the initial
   candidate.
   With the reference CLI, stage the operation and accept it with
   `engram commit --fmt`: it regenerates the catalogs and routine
   listings of the staged candidate
   only, never from unstaged or untracked files, and refuses, changing
   nothing, a map with unstaged edits. Without `--fmt` a stale catalog is
   rejected with E405 (E406 for a routine listing). Run `engram fmt` before staging instead when the
   regenerated maps need review first.
5. Let the managed transaction prepare and completely validate the final
   candidate. Accept it as one local commit only on a complete result with no E
   finding.
6. Distinguish acceptance from checkout completion. Rejection before the
   accepted ref advances leaves the operation as a working draft. A failure
   after it advances preserves the accepted commit and requires recovery, not
   another attempt to record the same operation. Inspect acceptance and recovery
   evidence; if the outcome is unknown, surface it without assuming either
   success or safe retry. Preserve unrelated draft bytes. Report local
   acceptance separately from confirmed publication. For an uncertain
   publication, reconcile the intended result against the authorized remote
   branch, accounting for replay, before retrying or acting on it.
7. Work on a routine does not require a historical audit or runtime diagnostic
   pass. Inspect the exact changed-path set to keep the operation bounded. Use
   a staged candidate check only when early feedback is useful; the managed
   transaction's complete final-candidate validation remains authoritative.
8. An accepted change does not run by itself. A controller binds the exact
   files of a routine directory, so every change to them, and every move, needs
   a new authorization decision by the host before the routine runs again.
   This includes a single opaque support file or an inbound link rewritten
   during a record move. A listing cannot verify those bytes.

## Start from a real case

1. Do the work once by hand, or take a run that went well. Note the steps that
   worked, the corrections received, and what had to be explained. A routine
   written for work that was never done documents imagined problems.
2. Give one routine one result at one moment. Split work whose parts happen at
   different moments.

## Lay out the directory

1. Create `<D>/.engram/routines/<name>/` in the directory whose subject the
   work serves, and use the store root for work that spans subjects. The name
   is 1–64 lowercase ASCII letters, digits, or hyphens, with no leading,
   trailing, or doubled hyphen.
2. Write the declaration in `ROUTINE.md`. Its frontmatter holds exactly
   `engram: routine/v2`, `name` (the directory name), `description`, `cron`,
   and, only when needed, `state`. No other field is valid.
3. Write `description` as one line of at most 200 characters, in the third
   person, saying what a run leaves done. It is the routine's line in the map
   of its directory, so keep mutable state out of it.
4. Write `cron` as five UTC fields and restrict at most one of day-of-month
   and day-of-week. Keep local deadlines, period boundaries, and retry
   conditions with the steps they affect, and check a local deadline against
   daylight-saving changes.
5. Add the two routine-listing marker lines to the README of `<D>` when it has
   none, and regenerate the listing.
6. Convert a retired declaration, a single file `<name>.md` directly inside
   `.engram/routines/`, by moving it to `<name>/ROUTINE.md` and giving it the
   frontmatter above. Until then it is not a routine.

## Write the instructions

1. Say first what a run leaves done, for whom, and by when.
2. Put every stop condition before the first step with a side effect.
3. Write numbered, imperative steps with one action each, and put a condition
   beside the action it changes.
4. Write only what a run would get wrong without it. Leave out general advice,
   the history of a rule, and provenance.
5. Match the freedom to the risk. Give the exact command or sequence where an
   error is costly or cannot be undone, and the criterion with its reason where
   the work needs judgment. Offer one default instead of a menu.
6. Link the record that holds a rule instead of copying it, say when to read
   each link, and link one level deep. Cite a step by name, not by number.
7. Give a template for every output with a fixed shape, and put each warning
   beside the step where it applies.
8. Say what is delivered, to whom, when the run stays silent, and what it says
   on failure. Add a step that checks before every write or delivery and says
   what it checks.
9. Keep out what expires: a state, a one-off date, a pending task. Keep out
   what the host owns: executors, tools, credentials, and permissions.

## Use support files for what only some steps need

1. Keep `ROUTINE.md` to what every run reads. Move a long reference table, a
   set of examples, or a message template to a support file, by convention
   under `references/` or `assets/`.
2. Name each support file in the step that uses it, with its path relative to
   the routine directory, and say when to read it. Links in the declaration
   and in every `.md` support file are validated like those of a record.
3. Add a program, by convention under `scripts/`, only for work that must be
   exact and repeatable. Say in its step what it reads, what it changes, and
   what to do when it fails. A program grants nothing by being in the
   directory: a run executes it only when the host's authorization covers it.
4. Keep secret values out of a routine directory; credentials stay with the
   host.

## Declare execution state only when it is needed

1. Add `state` only when a run has to continue from where an earlier one
   stopped and cannot read that from the store, from the source it works on,
   or from the host's run log. A routine whose runs stand alone declares none.
2. Use the routine's name as the state name unless another declaration in the
   store already declares it. Keep the name when the routine is moved or
   renamed, so the state can follow it, and change it only to start empty.
3. Describe in the instructions each value the state holds, what a first run
   does, how each outside effect is made safe to retry, and when each cursor
   advances. Distinguish a confirmed first run from damaged state and say
   how to report incomplete coverage. Give a list that grows a rule for
   dropping old entries.
4. Keep the state small and free of secrets and private content. It is not
   memory: what someone needs to know goes to a record.

## Test, publish, and retire

1. Check the working draft for findings. Then rehearse the routine with an
   agent that did not see it written, with no deliveries and no writes, and
   watch where it hesitates, what it reads without need, and what it skips.
2. Accept the change as one operation and report that the host must bind the
   new routine tree before it runs.
3. Read the first real runs, not only their final result. Turn a correction
   into a narrow change of the step it concerns, and test again.
4. Retire a routine by deleting its directory and regenerating the listing, or
   removing its two marker lines when no routine is left there. Do not keep a
   stub. Pausing is a host decision and leaves the routine as it is; whether
   to keep or discard its execution state is the host's decision too.
