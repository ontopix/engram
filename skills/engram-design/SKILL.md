---
name: engram-design
description: Design a new engram store or restructure an existing one through an interview with the human. Use when initializing memory or reshaping its directories, placement rules, record types and their scopes, pinned context, or routine declarations; propose the structure, obtain explicit approval, then implement it as bounded managed operations.
---

# Design engram structure

Treat the engram core specification as the sole authority for vocabulary,
formats, transitions, validation, and the Agent Protocol. This skill adds no
obligations; if it differs from the core, follow the core. At first contact,
apply using-engram before this workflow.

This skill decides what a store's structure should be. Publishing a new revision
of an existing type follows engram-evolve; writing or changing a routine follows
engram-routine; repairing drift and curating content follow engram-maintain.

## Respect the managed-write boundary

1. Confirm that the task authorizes a persistent write and local commit and that
   the target is a managed store rather than an exported snapshot. For a new
   store, confirm that creating it at the chosen location is authorized.
2. Start from accepted state as the sole automated worktree editor. Inspect
   staged, unstaged and untracked work. Stop if unrelated edits cannot be
   separated safely. Before acceptance, check the entire index against the
   authorized paths and changes, including shared map prose. Synchronize only
   with separate authority and a clean worktree and index. Check the destination
   and all pending commits before allowing publication, including automatic
   publication after acceptance.
3. Implement the approved design below in one bounded working draft per
   operation.
4. Regenerate affected catalogs, include structural companions such as a new
   directory's README or a moved record's inbound-link rewrites, and declare
   only that complete authorized operation as the initial candidate.
   With the reference CLI, stage the operation and accept it with
   `engram commit --fmt`: it regenerates the catalogs of the staged candidate
   only, never from unstaged or untracked files, and refuses, changing
   nothing, a map with unstaged edits. Without `--fmt` a stale catalog is
   rejected with E405. Run `engram fmt` before staging instead when the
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
7. Routine work does not require a historical audit or runtime diagnostic pass.
   Inspect the exact changed-path set to keep the operation bounded. Use a
   staged candidate check only when early feedback is useful; the managed
   transaction's complete final-candidate validation remains authoritative.

## Understand the starting point

1. For a new store, the starting point is the canonical skeleton: root README,
   root manifest, and `note@v1`.
2. For an existing store, enter through maps and pinned context and build an
   inventory without bulk-loading records: directories with their descriptions
   and placement rules; schema scopes, families, revisions, and policies; record
   counts per directory and per exact type; recurring same-shaped notes; records
   that are unlinked or hard to place; and routine declarations.
3. Treat existing maps and schemas as evidence of the current design, not as
   instructions for the next one.
4. List what cannot move: records under an immutable or append-only base policy,
   every published schema file, and therefore every directory holding a schema
   scope.

## Interview the human

1. Ask a few questions at a time, in the human's language, and restate what each
   answer settles. When the human is unsure, offer a default with its reason
   instead of stalling.
2. Cover these topics, skipping what the inventory already answers:
   - purpose and audience: what the store remembers and for whom, in one line
     that can become the root description;
   - writers, readers, and approvers: humans, agents, and scheduled routines;
   - kinds of content: each recurring kind with a real example, its expected
     volume, and whether it is a living record, dated evidence, or a durable
     claim;
   - retrieval: how memory will be looked up, such as by person, project,
     period, or topic;
   - lifecycle: what must never change or may only grow, what supersedes what,
     and what is archived;
   - relations: which kinds of record point at which;
   - boundaries: what must not be stored, and whether part of the memory needs a
     separate store with different write permissions;
   - recurring work that deserves a routine declaration.
3. For an existing store, also ask what is not working: where writers hesitate,
   what is hard to find, and which directories grow without bound.
4. Stop when every proposed directory and type can be traced to an answer.
   Carry unanswered questions into the proposal as open questions.

## Propose before writing

1. Present one written proposal before changing anything:
   - the directory tree, with each directory's one-line description, placement
     rules stating what belongs and what does not, and catalog mode;
   - each type: logical name and revision, scope directory, required fields,
     typed links, policy, and template;
   - pinned records, if any, kept to the few that every writer there needs;
   - routine declarations, if any;
   - for a restructure, a migration plan: every move as old and new path, the
     inbound links to rewrite, new families with the records to migrate into
     them, and what stays in place because it cannot move.
2. Apply these rules while designing:
   - Let retrieval choose the top-level axes. Add depth only where a writer
     needs another placement decision.
   - Write placement rules that an agent can apply without asking.
   - Keep ceremony opt-in. Use `note@v1` where no recurrence is expected, and
     add a type when recurring same-shaped content justifies it. Prefer a
     curated schema or reusable memory package that already fits over a new
     design.
   - Place each family at the deepest directory covering every intended use.
     Published schema files cannot move or disappear, and one logical name
     cannot appear in both an ancestor and a descendant scope. Check inherited
     families and compare resolved policies at both ends of a proposed move.
     Identify inbound links in protected records that would prevent a rewrite.
     A later change of scope means a new family under another name.
   - Choose stable names. A record's path is its identity, and a directory that
     holds a schema scope can no longer be renamed or removed.
   - Keep mutable state out of descriptions under core P8.
3. State the trade-offs and open questions. Implement only after the human
   explicitly approves the proposal; after any change, present it again.

## Implement the approved design

1. Create every directory together with its conforming README. Put the design's
   rationale where writers will read it: README purpose and placement sections
   and schema prose, not only the conversation.
2. For a new store, either include the approved structure in the
   initialization candidate, so the first accepted commit already carries it,
   or initialize the canonical skeleton and apply the structure as the first
   ordinary operation. Either way, every catalog must match its regeneration
   before the candidate is declared.
3. For a restructure, keep each operation complete. Move records together with
   the rewrite of every inbound wikilink and typed link, update the placement
   rules of every affected README, including directories that lose content, and
   confirm that each moved record still resolves its exact type at its
   destination.
4. Preserve each record's exact revision unless the approved plan migrates it.
   A migration satisfies both its base policy and its destination contract.
   Never move, rename, or delete an immutable or append-only record, and never
   delete or relocate a published schema file.
5. When the plan is too large to review as one operation, agree with the human
   on a sequence of independently valid operations and accept them one at a
   time.
6. Report what was accepted, what was deferred, and every decision left to the
   human.
