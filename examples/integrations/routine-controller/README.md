# Shared routine controller

This host example coordinates one consolidator, one output record per
interval and one simulated delivery channel. Other agents may contribute
evidence. The controller records an intent before the managed write and
checks the published result before delivery. A second trigger can resume a
run without repeating the write or blindly repeating an uncertain delivery.

The example never interprets a program in a routine, schedules a job, writes
memory, performs synchronization or contacts a recipient. Only explicit
authorization can establish a random checkout identifier in Git administration.
The [routine annex](../../../docs/spec/annex-routines.md) defines the binding
and state semantics. This is one operational policy for a trusted host.

## Run the offline exercise

From the repository root, with Go, Git and Python 3.9 or later on macOS or
Linux, build both commands outside any store.

```sh
lab=$(mktemp -d)
example=./examples/integrations/routine-controller
go build -o "$lab/engram" ./cmd/engram
go build -o "$lab/controller" "$example"
go test -count=1 "$example" ./skills
python3 "$example/scenarios.py" --engram "$lab/engram" --controller "$lab/controller"
```

The replay makes two disposable projects, installs each adapter twice,
checks every installed digest and exercises eight workflows per profile.
It uses only local synthetic stores, temporary home directories and a local
bare repository. On a build with [shared](../../../docs/cli/README.md#104-shared),
append `--shared` to exercise the verifier end to end. Without it, the lab
constructs an equivalent fixture envelope from audited local Git objects.
The controller requires the same evidence in both modes. The lab runs no
model. See [the agent pilot](SCENARIOS.md) for separate live tasks and scoring.

The Go tests include two independent checkouts, simultaneous triggers, a
changed or split destination, lost acknowledgements, state damage, partial
coverage, handoff and a pull where the peer already satisfied the intent.
The destination is a separate create-only receipt file. No real notification
is possible.

## Deployment boundary

- Keep one authoritative controller directory per stable stream and channel.
  It is private (0700), outside repositories and exports, on a local filesystem
  supporting advisory locks, exclusive rename and durable file and directory
  sync. A single trusted service serializes requests there. Never run two
  independent copies or rely on cross-machine filesystem locking.
- Authenticate callers, assign stable machine IDs and enforce one owner at
  the service boundary. Only an operator may initialize or replace a grant.
  Never let the agent choose pins, approvals, host paths or the stream. An
  approval digest identifies the reviewed input. It cannot authenticate an
  operator. Checksums detect corruption, not malicious edits or rollback.
- Keep the checkout, its Git administration, the verifier output and host
  state under separate access controls. Serialize checkout changes while
  checking each step. Give the agent only the immutable input, the needed
  state as data and an isolated working draft for an authorized write.
  Keep the trusted Git executable and a minimal environment under host
  control. No process sandbox is created by this example. See the
  [host isolation checklist](../../../docs/spec/annex-adapters.md#host-isolation).
- One channel has one stable stream ID across moves, replay and handoff.
  The key binds the destination ID, full branch, stream and covered UTC
  interval. Reusing an interval with a different payload is a conflict.
  Named state is keyed by the physical store and declared state name.
  Without a state name only the host's run and coverage receipts apply.
  Never infer authority from a state key, attachment, schedule or listing.

## Sample workflow

The executable version is `Lab.routines` in [scenarios.py](scenarios.py).
The following excerpts show the host interface for an already provisioned
synthetic checkout. Set `writer` to its root, `host` to a new private directory
and `lab` to the private build directory above. Use a separate approved
location for each export. Only the trusted host runs these commands.

### 1. Observe and authorize

With an independently authorized refresh, capture a successful JSON envelope
and its immutable export as a pair. Refuse cached, failed, indeterminate or
recovery results. Select the destination independently of the local upstream.

```sh
observe() {
  observation=$(mktemp -d "$lab/observation.XXXXXX") || return 1
  "$lab/engram" --store "$writer" --format json shared origin shared \
    --refresh --export "$observation/tree" > "$observation/shared.json"
}
control() {
  "$lab/controller" --host "$host" --machine writer-a \
    --checkout "$writer" --snapshot "$observation/tree" \
    --shared-json "$observation/shared.json" --stream daily \
    --routine .engram/routines/daily "$@"
}
observe && control inspect
```

Review every file in the exact directory and the reported target, stream,
branch and physical identity. Compare the destination ID to the independently
approved location. Set `approval` to the reviewed `binding` digest. On a
known first run only, approve the initial interval.

```sh
control --approve "$approval" --from 2026-03-01T00:00:00Z init
```

The final `binding` may differ from the preview when a checkout ID is first
created. Retain the final value. This creates no synchronization grant.
Inspection and subsequent runs never establish a missing checkout ID.

Each invocation except `status` requires a trusted successful refresh
envelope at most five minutes old, with `observed_tip == read_commit`,
and the exact local Git object. The controller compares every exported logical
file against that object and validates the export. It resolves both configured
URLs and the branch again without network access. Neither HEAD nor the index
or working draft supplies the routine. The approval digest binds its complete
logical path and a SHA-256 over sorted relative paths and exact bytes, each
field prefixed by its unsigned 64-bit big-endian byte length. An unrelated
commit alone does not change the grant.

### 2. Reserve one interval and accept once

Suppose evidence covers only the first twelve hours of March 1 UTC. Review
maps, pinned context, schema and source evidence first. The host supplies
the verified contiguous prefix and the SHA-256 of the exact proposed output
bytes, including frontmatter and final LF. The controller cannot establish
the truth or completeness of a source report. Use UTC half-open intervals.
No proven prefix means no reservation or advancement.

```sh
control --from 2026-03-01T00:00:00Z --until 2026-03-02T00:00:00Z \
  --covered-through 2026-03-01T12:00:00Z --record summary.md \
  --sha256 "$output_sha256" begin
```

Only `outcome: reserved` opens new work. Save `operation.key` as `key`.
A repeat returns `existing`. Inspect the receipt and actual accepted state
before resuming. Start from a clean writer at the verified shared commit.
With authority for that record, assemble the working draft and include any
required structural companions. For this fixture the root catalog lists
directories only, so the record is the only changed path.

```sh
"$lab/engram" --store "$writer" add summary.md
"$lab/engram" --store "$writer" --format json status
```

Review the complete initial candidate. Only when it matches the authorized
operation, delegate preparation and acceptance to the managed writer.

```sh
"$lab/engram" --store "$writer" commit --no-sync -m "Consolidate the verified morning"
control --key "$key" accepted
```

The second command verifies the accepted single-parent change against the
reserved base, output digest and routine. If the writer response was lost,
recover the checkout first, then run `accepted` against the existing commit.
Never recreate the record on an error exit. Unexpected hook output, an
ambiguous base or a changed routine requires a decision.

### 3. Verify publication and deliver

After separate authorization and review of all pending commits, use the
existing synchronizer. Refresh again even after a lost publication response.
Revalidate changed dependencies before acting. The observed remote revision
must still contain the intended record and confirm the current local tip.
The receipt keeps the original accepted ID, the confirmed local ID after
possible replay and the verified shared ID and time.

```sh
observe && control --key "$key" published
control --key "$key" deliver
control --from 2026-03-01T00:00:00Z --until 2026-03-01T12:00:00Z review
```

Check each exit and outcome. The example reports JSON on stdout on success
and diagnostics on stderr on failure. `review` checks readiness only. A
full-day review is still blocked. Resume from noon with the next interval.
For repeated updates to one record, preserve prior evidence and verify that
the later consolidation covers it. Readiness checks the most recent delivered
bytes of each required record and suspends review on subsequent changes.

## Recovery and transfer

Use `"$lab/controller" --host "$host" status` to inspect the last persisted
operation without a new observation. Its verification time describes the
grant. It cannot authorize action. Capture results and failures in a private
host log. The ledger contains metadata and hashes, never record bodies.

| Durable phase | Safe next step |
|---|---|
| `planned` | Inspect the local ref and recovery state. Record an existing acceptance. Resume editing only after proving the writer did not accept and is idle. |
| `accepted` | Verify the shared branch after authorized synchronization. Keep the local receipt even if replay changed the ID. |
| `published` | Recheck current shared evidence before the first simulated delivery. |
| `sending` | Use `control --key "$key" reconcile`. A retried `deliver` also performs lookup only. Missing, inaccessible or conflicting evidence keeps the operation pending. |
| `delivered` | Reuse the matching receipt. The cursor and receipt were persisted together. |

Corruption, missing expected state, or an incompatible ledger blocks effects
and cursor changes. Restore and reconcile against independent evidence with
the old writer stopped. Never remove the lock or initialize a replacement
directory as a retry. The example deliberately has no automatic reset,
takeover of unresolved work, forced resend, retention policy or distributed
failover. For an external destination require a durable idempotency key and
receipt lookup, or leave uncertainty for an operator.

For a new routine tree or owner, stop the old writer and reconcile every
receipt. Inspect the new checkout with fresh evidence, then use
`control --replaces "$old_binding" --approve "$new_preview" authorize`.
Only a settled stream at the same target can transfer. The controller verifies
the entire delivery chain, binds the new physical checkout and carries the
proven coverage forward under its state key. The previous grant ceases to
apply. Changing only a support file or rewriting a link during a move also
requires explicit authorization.
