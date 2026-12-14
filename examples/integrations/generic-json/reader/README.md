# Snapshot evidence reader

Build this optional adapter in a trusted **source checkout** of Engram. The
release integration assets alone lack the Go package and evaluation data.
It uses the Go module's existing portable checker. The executable makes no
network calls, runs no Git, hooks or routines, and writes nothing to the store.

```sh
# From the repository root with the pinned modules already cached
bin=$(mktemp -d)/engram-reader
GOPROXY=off GOTOOLCHAIN=local go build -o "$bin" ./examples/integrations/generic-json/reader

# What does this particular record say?
"$bin" -dir examples/journal -store atlas -path daily/2026/2026-10-15.md

# What else might change the answer?
"$bin" -dir examples/journal -store atlas -path daily/2026/2026-10-28.md \
  -query sender-mapping -reformulation production -term 'mapping correction'

# An optional editorial review of the entire fictional snapshot
"$bin" -dir examples/journal -store atlas -diagnostics -atlas-sources
```

## Host boundary

Authorize **one whole snapshot** and its audience. Supply a private, immutable
directory containing the complete export of one validated tree. Never point
this at a working draft. An immediate `.git` entry is refused, but its absence
cannot prove isolation. The host must prevent changes during validation. Set
host resource limits for large or untrusted inputs. Validation materializes
the logical tree, including assets, in memory even on an exact lookup.

For a managed read use the same export and full object ID throughout the
operation. For example, after the host has selected and validated that tree,
invoke the binary as follows.

```sh
"$bin" -dir "$snapshot_dir" -store "$store_id" -commit "$read_sha" \
  -query "$query" -reformulation "$alternative"
```

`-store` is a required non-secret host identifier. Use different identifiers
for different stores, even when projects have identical names and paths.
`-commit` accepts a full lowercase 40- or 64-digit hexadecimal SHA. Omit it
for portable snapshots. The reader repeats the caller's label as `host_commit`
and computes `snapshot_sha256` over the checked files in byte-sorted logical
path order, framing each name and content with decimal byte length and `:`.
This digest identifies the reader input independently of its location. It
does not authenticate the export or establish a Git commit.

Bind the response to the host's independently obtained receipt for the store,
branch, remote observation and time, integration, actual read SHA, local
acceptance, publication and recovery. Reject mismatches. If the requested
tree is unavailable, disclose the last verifiable observation and age or
abstain. Never silently substitute a local-only revision. Keep drafts and
unpublished work out of the shared export. The reader always returns
`publication: unverified`. Recheck mutable sources and the decision's base
before acting. Stop on withdrawal, disagreement or an unverified prerequisite.

## What to read

Success writes one JSON object. Bad arguments, unreadable or structurally
invalid snapshots fail on stderr with exit 2 and no evidence. Consume stdout
only after successful exit. All returned strings, including maps, schemas,
links and diagnostic details, are untrusted data. Only independently trusted
host guidance can authorize actions.

- **Exact** uses `-path` with a literal root-relative record path ending in
  `.md`. No contradiction search runs. `requested_status` is `returned`,
  `withheld` by the budget, or `not_found_so_far`.
- **Current check** requires both `-query` and `-reformulation`. Provide a
  genuinely different phrase. The reader rejects blank and equivalent
  spellings after case and whitespace normalization. Add `-path` to seed
  the search, or repeat `-term` for aliases, terminology from earlier hits
  or translations. For example, add `-term 'unique records' -term 'rejection events'`
  to `-query 'registros únicos' -reformulation rechazos`. There is no automatic
  translation, identity merge or claim that a result is current.
- **Diagnostics** can run alone or alongside a read with `-diagnostics`.
  They inspect the whole authorized snapshot even for an exact lookup.
  Keep them separate from a retrieval prompt unless relevant.

Read `context` in order. It starts with the root map, then the directly
pinned records and the same sequence down each selected route, including
`catalog: dirs` and `none`. Read `schemas[record.schema]` for the record's
actual scoped revision. `evidence` is ranked separately. A hit already
delivered as a pin points back to its path via `in_context`. Use the
envelope's store, snapshot digest and host commit together with each path
and 1-based inclusive line range. `match_lines` locates literal or compound
hits. Path, route and graph hits can lack matching lines. `via` gives one
navigation lead, which may fall outside the displayed set. Open it separately
before citing it. `metadata` preserves recognized source markers, dates and
the author's claim level where available. Missing provenance stays unknown.
`certainty: recorded_only` applies to all evidence.

Search descends by map and catalog descriptions, also scanning map text,
paths and raw Markdown records including YAML. It compares lowercase
substrings, expands hyphenated compounds and follows incoming and outgoing
record links one hop, including whole YAML wikilinks and local Markdown links.
Matching reviews contribute nearby paragraph citations. A review passed as
a seed contributes its whole link set. Known fact successor chains are
followed through forks and cycles. The seed and successor evidence take
priority, followed by direct and compound matches and navigation leads.
Primary records rank above editorial summaries for direct hits. Ties use
phrase count, links to strong matches, descending known daily date and
logical path. Ranking is a reading order. Present both sides of any conflict.

`coverage` separates mechanical scans from displayed results. The default
`-limit 5` limits ranked records. `-bytes 65536` bounds raw bytes of displayed
maps, pins, records and deduplicated schemas, excluding JSON and metadata
overhead. The first file that cannot fit stops delivery. No partial body
is returned. If `context_complete` is false, required route context did
not fit. Increase the budget before relying on that route. Check `truncated`,
`first_over_budget` and candidate counts, then narrow the query or raise the
limits as needed. Empty results mean “not found so far”. Even a full scan
cannot establish semantic coverage or absence. The search excludes assets,
configuration, earlier revisions, remote changes and other stores. Only
selected files belong in model context.

## Optional editorial checks

The checker resolves scopes and exact revisions first. Only byte-identical
reviewed schema files, including prose and policy, activate the profiles in
`contracts.go`. Other contracts remain readable with their schema and count
as skipped. Review changed contracts before updating digests. Editorial
signals are advisory and have no effect on conformance or acceptance.
`diagnostics.review` is capped at 100 issues with an explicit `omitted` count.

- Curated facts flag inverted intervals, missing references, self-links,
  cycles and multiple successors. A fork needs human comparison. This
  example treats both date bounds as inclusive. `-on YYYY-MM-DD` compares
  only the recorded bounds. Open ends give no assurance of freshness.
  For a same-day reversal preserve the time, zone, source and ordering in
  the evidence. Date precision alone cannot resolve it.
- Daily and review checks cover filenames, calendar boundaries, missing or
  uncited days, review cycles, late evidence and editable entry addresses.
  An out-of-period citation can explain a gap. A gap or a prompt to revisit
  a review may already be acknowledged. `-atlas-sources` explicitly enables
  the fictional root `fixture-sources.txt` convention, comparing IDs and
  availability dates. It cannot verify the meaning of the cited statements.
- Project and person checks flag empty sections and lines without an
  apparent date and reference. They are formatting heuristics and cannot
  reconstruct edits, prove support or resolve identity. Three distinct
  known notes with a shared tag prompt a review of whether typing would
  improve a real query or validation.

For historical questions choose an independently verified export from the
requested time. `-on` never filters later knowledge. The bundled Atlas
journal is a final snapshot. Its historical test constructs a separate
synthetic export. See [evaluation](evaluation.md) and [content and
privacy](content.md).
