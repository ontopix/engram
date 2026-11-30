---
name: engram-maintain
description: Repair deterministic drift or perform explicit curation in an engram managed store. Use for scheduled upkeep or drift noticed during other work, including stale catalogs, broken links, missing maps, duplicates, orphans, promotion, and policy-safe cleanup.
---

# Maintain an engram store

Treat the engram core specification as the sole authority for vocabulary,
formats, transitions, validation, and the Agent Protocol. This skill adds no
obligations; if it differs from the core, follow the core. At first contact,
apply using-engram before this workflow.

## Respect the managed-write boundary

1. Confirm that the task authorizes a persistent write and local commit and that
   the target is a managed store rather than an exported snapshot.
2. Start from the accepted state. Inspect existing staged and unstaged edits,
   coordinate one automated editor for the worktree, and stop when unrelated
   edits cannot be separated safely. Perform network synchronization only when
   separately authorized and only while the worktree and index are clean.
3. Complete the maintenance workflow below in one bounded working draft.
4. Regenerate affected catalogs, include structural companions such as a new
   directory's README or a moved record's inbound-link rewrites, and declare
   only that complete authorized operation as the initial candidate.
5. Let the managed transaction prepare and completely validate the final
   candidate. Accept it as one local commit only on a complete result with no E
   finding.
6. Distinguish acceptance from checkout completion. Rejection before the
   accepted ref advances leaves the operation as a working draft. A failure
   after it advances preserves the accepted commit and requires recovery, not
   another attempt to record the same operation. Inspect acceptance and recovery
   evidence; if the outcome is unknown, surface it without assuming either
   success or safe retry. Preserve unrelated draft bytes. A local commit never
   implies push.
7. Routine work does not require a historical audit or runtime diagnostic pass.
   Inspect the exact changed-path set to keep the operation bounded. Use a
   staged candidate check only when early feedback is useful; the managed
   transaction's complete final-candidate validation remains authoritative.

## Perform maintenance

1. When maintenance is intended to repair deterministic drift, check the
   current accepted state once. Repair structural and content findings such as
   stale catalogs, broken links, and missing READMEs before judgment-based
   curation. Audit accepted history only when historical integrity is the
   explicit task.
2. Keep the judgment pass explicit. Merge duplicate candidates through the
   store's superseding model; connect or surface orphans; rewrite descriptions
   that no longer describe their records.
3. When local schemas define promotion layers, move durable claims along them
   while preserving links to source anchors and schema-defined provenance.
4. Respect immutable and append-only policies; maintenance has no special
   exemption. Report both the accepted changes and any decision left to a human.

## Exact schema references

Records declare `type: name@vN`; resolve that exact revision in the record's
scope. Preserve it during reading and ordinary edits. For new work with no
specified revision, follow core P4 and choose the highest available numeric
revision, then store the exact reference. An explicit older revision is
allowed. Never downgrade to evade missing fields, and never change a protected
record's type to bypass its base policy. Published definitions remain intact.
