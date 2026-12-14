# Keeping evidence useful and shareable

Use one general journal for concise observations. Capture the smallest useful
signal, the exact source actually seen and any uncertainty or coverage gap.
Keep event time, observation time and acceptance or publication receipts
distinct. Include the zone when a day boundary matters. A late trace for
October 15 observed on October 20 can explain the event retrospectively.
A policy decision made on October 20 belongs to October 20.

Choose a journal contract deliberately. Both of these examples declare
`journal-entry@v1`. Resolve the file in its own scope before interpreting it.

- The [append-only journal](../../../journal/README.md) preserves the
  original account. Append later material with its recording date and a
  pointer to the earlier statement. Keep prior uncertainty visible.
- The [editable package](../../../packages/journal/README.md) supports
  inserting late activity and updating coverage. Preserve accepted entry
  IDs through editing and reordering. Cite a linked day and its
  `YYYY-MM-DD#NN` beside the link. Verify the entry still exists and
  supports the statement. A reviewed quiet day, a partial review and an
  inaccessible archive are different observations.

Keep live project and person records for recurring work. Repeat useful
current facts with their date and source link. Keep a dated decision log
and a sourced history of role and organization changes. A name or an alias
is a search clue. Confirm identity independently before joining records.
Keep identities scoped by store and path. Compare the card with its
journal anchors before acting and show disagreements together.

A **correction** fixes a mistaken account of what happened. A
**revocation** changes a decision that really held earlier. Preserve
the original decision, when and why it changed, and a link in the new
evidence. For a curated fact close the old interval and link the
replacement through `supersedes`. Search for incoming replacements even
when an old description still appears in a map. Revisit affected daily
anchors, cards and weekly and monthly assessments, preserving what was
known at each cutoff. Never infer closure from silence. Promote repeated
notes only when explicit fields or links would answer a recurring question
or prevent an observed error.

## Before sharing

1. Agree on audience, purpose, permitted sources, retention and deletion
   responsibilities before capture. Exclude credentials, recovery data,
   raw conversations, unnecessary personal identifiers, sensitive third-party
   details and material outside the authorized purpose. Keep private evidence
   in a separately authorized store. Maps, pins, metadata and source
   identifiers can themselves disclose sensitive information.
2. Distinguish closing a claim, archiving it for restricted historical
   reference and withdrawing material from circulation. A new commit can
   correct the visible record while older Git objects remain readable.
   Inspect historical versions, branches, tags, attachments and copies
   before granting access. Prefer a separately reviewed clean export when
   the recipient is entitled only to selected material.
3. If prohibited content entered history, stop distribution. Coordinate
   withdrawal with owners of remotes, clones, forks, caches, exports,
   indexes and backups. Track inaccessible copies and retention windows.
   Verify removal or restricted access before sharing again. Rotate
   exposed credentials through their owners. Never assume a deletion at
   the current tip reaches earlier copies.
4. Keep usage telemetry optional and outside memory. With authorization,
   distinguish a result shown, a file opened and a source cited. Use a
   session identifier, agent, event kind, store, version and document
   reference. Minimize even these identifiers, restrict retention and
   exclude bodies, prompts, query strings and credentials. Direct reads
   outside the adapter can go unobserved. Access alone says nothing about
   whether evidence changed the answer.
