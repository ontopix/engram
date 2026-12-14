# Resolve a generated catalog conflict

Two clones can add different notes and both update the same `README.md`.
[Exact replay](../../../docs/spec/annex-git.md#72-divergent-replay) stops
before applying **any** path from that source commit. Formatting the map
alone could silently leave out the local note. This optional helper prepares
the whole source change against the private replay tip.

## Review before staging

Build from a trusted checkout of the matching Engram revision. Run the
helper only for an authorized resolution in the selected clone.

```sh
go build -o ./catalog-resolution ./examples/integrations/catalog-resolution
store=/absolute/path/to/clone
engram --store "$store" status
```

Look for `pull-replay`, reason `conflict`, with no staged or unstaged edits.
A conflicting `pull` leaves this state. If `sync` reported `stop.replay` as
`aborted`, the checkout has already been restored. With permission to
integrate, run `engram --store "$store" pull REMOTE BRANCH` for the same
destination. With separate publication authority, you can also use
`sync REMOTE BRANCH --keep-replay`. **This may publish if it succeeds.**
Inspect the new result. Only proceed for an active, untouched conflict.

```sh
./catalog-resolution preview "$store"
```

Review the JSON. `source_base` and `source` identify the local change,
`private` identifies the current replay base, and `source_changes` lists
every source operation. Compare it with `changes`, the proposed net changes,
and read the regenerated regions in `catalogs`. Already satisfied operations
can disappear from the net changes. Check whether the content still makes
sense together. Structural validation cannot establish that.

After review, copy the exact `sha256` from that preview. The digest binds
the proposal to this checkout and replay step. It grants no permissions.

```sh
./catalog-resolution stage "$store" REVIEWED_SHA256
```

On success (`staged: true`), inspect the complete **initial candidate**.

```sh
engram --store "$store" status
engram --store "$store" diff --staged
engram --store "$store" check --staged
```

Only when the staged content and configured hooks are authorized, run
`engram --store "$store" pull --continue`. It can stop again on a later
commit. Treat that as a new decision. Publication requires a separate
authorized sync. The helper itself never continues, aborts, runs hooks,
contacts the remote or changes accepted refs.

## Refusal and recovery

Every conflicting path must be a valid map in the source parent, source
commit and private tip. All bytes before and after the catalog entries must
match in all three versions, including frontmatter, prose, marker positions
and routine listings. The helper replays the remaining operations together,
regenerates only those catalogs and checks the full snapshot and transition.
A content collision, missing map, changed prose or invalid combined candidate
requires manual resolution of the complete source change.

Staging recomputes the proposal under the clone operation lock and uses
the normal journaled checkout transition. A busy clone, changed approval
or edited draft blocks staging. Preserve edits and inspect `status` after
any failure. For interrupted transitions follow the
[recovery guidance](../../../docs/cli/README.md#111-doctor)
before retrying. Never continue an empty index just to clear a conflict.

## Choosing a catalog

Use `catalog: dirs` for [dated journals](../../journal/README.md) addressed
by filename. Separate dates in an existing year leave its map unchanged.
Coordinate a single writer for a shared day. Creating a new year can still
change its parent map. Keep `catalog: all` for [topic notes](../../minimal/topics/README.md)
where descriptions and pin markers aid discovery. In either mode, check
directly pinned records independently of the generated listing.
