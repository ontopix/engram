---
name: engram-write
description: Add or edit content in an authorized engram managed store. Use when creating or updating records, descriptions, links, maps, or other store content while following placement, schema, contradiction, structural, and managed-write boundaries.
---

# Write engram content

Treat the engram core specification as the sole authority for vocabulary,
formats, transitions, validation, and the Agent Protocol. This skill adds no
obligations; if it differs from the core, follow the core. At first contact,
apply using-engram before this workflow.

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
3. Complete the content workflow below in one bounded working draft.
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

## Build the content operation

1. Enter the prospective directory through its README, unread ancestor READMEs,
   and their directly pinned records under core P2. Follow placement guidance;
   surface a genuine gap instead of guessing. For recurring capture, check
   for the same decision and evidence under P3 before creating a record.
   Leave unchanged work alone. Use only observed provenance under P6.
2. Resolve the type from that location and read the selected schema file,
   including its prose. Use note when no more specific type fits. Treat recurring
   same-shaped notes as evidence that a new type may be useful.
3. Apply the schema's creation threshold. When its prose expects recurrence or
   substantial work, consider keeping a first mention in an existing record;
   it may not justify an empty new record.
4. Start from the schema's Template section when present; otherwise use the
   universal labels, declared fields, and schema prose. Write description for
   someone deciding whether to open the file.
5. Put schema-modelled relations in typed frontmatter links and looser
   references in body wikilinks. Link to existing content instead of restating
   it.
6. Handle contradictions under core P5. Use declared superseding semantics or
   surface the conflict; never silently choose a version.

## Exact schema references

Records declare `type: name@vN`; resolve that exact revision in the record's
scope. Preserve it during reading and ordinary edits. For new work with no
specified revision, follow core P4 and choose the highest available numeric
revision, then store the exact reference. An explicit older revision is
allowed. Never downgrade to evade missing fields, and never change a protected
record's type to bypass its base policy. Published definitions remain intact.
