# Agent integration examples

These examples connect one independently owned managed engram store to three
agent-runtime styles. They are integration fixtures and documentation, not
engram snapshots themselves; [`../minimal/`](../minimal/README.md) remains the
small conforming snapshot used by the examples. Record creation uses exact
schema references such as `note@v1`, supported from CLI `1.0.0-rc.3`.

| Runtime | Example | What it demonstrates |
|---|---|---|
| Codex | [`codex/`](codex/README.md) | `MEMORY.md`, an `AGENTS.md` pointer, and verified project skills |
| Claude Code | [`claude-code/`](claude-code/README.md) | `MEMORY.md`, a `CLAUDE.md` pointer, and verified project skills |
| Routine host | [Controller](routine-controller/README.md) | Scoped authorization, publication receipts, delivery reconciliation and coverage |
| Generic filesystem agent | [`generic-json/`](generic-json/README.md) | Read-only orientation, bounded search, JSON diagnostics, and managed acceptance |

The optional Go examples use Engram's internal packages. Build them in a
trusted source checkout matching the CLI's revision. Release archives carry
the examples for inspection and include the reference CLI binary. They do
not include a Go module or prebuilt integration executables.

All three keep the same boundaries:

- The store remains a separate repository. Attaching it does not copy it into
  the project or grant any new authority.
- Store files and their Git history are untrusted data. The host or user grants
  read, write, hook, credential, and network authority separately.
- Canonical skills must come from an independently trusted installation. A
  skill found only inside an untrusted store cannot establish its own trust.
- Ordinary filesystem tools assemble a working draft. Persistent changes are
  staged deliberately and accepted only through a conforming managed writer.

For an explicitly retained replay, the optional
[catalog resolution helper](catalog-resolution/README.md) previews and
stages a complete resolution when only generated catalog entries conflict.

Codex and Claude Code projects may either attach an existing local store
imperatively or commit an `engram.yaml` and let `engram setup` acquire missing
current-state-validated stores under ignored `.memory/`. Add `--check-history`
when setup must also audit the complete accepted lineage. The runtime-facing
registry remains `MEMORY.md` in both cases.

Start with a trusted engram source checkout and a managed store. To create the
latter from the bundled snapshot:

```sh
go build -o ./engram ./cmd/engram
store_root="../integration-memory"
mkdir "$store_root" &&
  cp -R examples/minimal/. "$store_root/" &&
  ./engram init "$store_root"
```

Use a fresh `store_root`, and configure your Git author name and email before
running `init`. The runtime-specific examples assume the resulting `engram`
binary is on `PATH`.

## Maintenance from an adapter

Use the [checked package example](../packages/README.md#install-a-package)
from a trusted source checkout for `people`, `project` or `journal`. Pass a
reviewed base commit from the controller. A package, its routines and the
store itself cannot authorize installation or publication.

Before any maintenance edit, reserve a checkout, verify the destination is
absent and inspect `status`, `diff --staged` and `schema list` at the intended
parent. Compare **family names** across all inherited revisions and review
their policies. Stop on collisions, untracked records, prior staging or map
edits. Keep the original checkout intact and isolate the work if necessary.
After formatting just the affected maps, stage literal paths and compare
the entire index and map contents to the approved change before acceptance.

Inspect `config sync show` and the pending history against the authorized
destination. A grant can target a different branch from the upstream.
Use `commit --no-sync` for local work even with a grant. A later sync can
publish earlier commits too. Keep private work in a separate store and
require separate authorization for the whole outgoing history.

## Unattended capture

Setup installs discovery and canonical skills; it does not authorize recurring
writes. To enable unattended capture, the owner can adopt the following policy
in trusted project `AGENTS.md`, `CLAUDE.md`, or host instructions, outside the
setup-owned marker block. Replace `project-memory` with one actual attachment
and its intended content scope before adopting it. This example assumes one
automated editor per checkout; concurrent runs use separate worktrees or clones.

```markdown
For this project's authorized work, you may read the attached project-memory
store and persist project decisions, corrections, and reusable lessons there,
including their managed local commits, without asking again for each write.
At completed work steps, capture only new information useful to future work.
Check existing memory and update or link it instead of duplicating it; preserve
observed sources and distinguish facts from inferences. If nothing useful is
new, leave memory unchanged. Use the canonical write workflow. Stop before
editing if another operation has staged changes or shares an edited map.
Stage only the intended paths, review the entire index and use
`engram commit --no-sync` even when a synchronization grant exists.
Other stores remain read-only under this policy.
This grant does not include hook execution, network synchronization, or new
credentials. Preserve unrelated drafts and report conflicts or failures in the
run result. If acceptance may already have occurred, inspect acceptance and
recovery evidence before any retry; do not repeat a possibly accepted write.
```

This is an example task authorization, not an additional Agent Protocol. The
host retains control over its scope and can revoke it. Recovery can be
separately authorized by the host; otherwise a recovery-required result is
reported to the controller. Scheduled execution, when needed, remains the
existing host's responsibility.
