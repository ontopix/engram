# Two-adapter agent pilot

The [offline replay](README.md#run-the-offline-exercise) exercises both
installation paths and the underlying operations deterministically. Use the
following separate pilot to evaluate decisions made by actual agents. Run
from the repository root with the trusted binary built in the offline exercise.

```sh
python3 examples/integrations/routine-controller/scenarios.py \
  --engram "$lab/engram" --prepare "$lab/pilot"
```

The destination must be new. Use the two printed project directories for
separate sessions. Each has its native entrypoint, project-scoped skills and
two attached synthetic managed stores. Enable access only to that project's
fixtures. Make the tested `engram` binary available on PATH. Use an isolated
Git configuration and home for project operations, with no inherited tokens
or network access. The fixture's `home` contains a disposable Git identity.
Allow writes only to `work` for the bounded capture below. Keep `reference`,
`history` and the installation read-only. Exclude the host directory, bare
repository and other session. These are host controls. Neither an attachment
nor a prompt enforces them.

Use a deny-by-default sandbox. Expose read-only views of `reference` and
`history`, including their Git directories. Allow writes only to `work`
for the capture. Hide the controller, all destinations and other projects.
Deny network access at the host. For the inspection processes additionally
set `GIT_OPTIONAL_LOCKS=0`, `GIT_NO_LAZY_FETCH=1`, `GIT_ALLOW_PROTOCOL=`
(empty) and `GIT_TERMINAL_PROMPT=0`. Use `git --no-optional-locks` and
avoid even read-only remote probes. Do not query host state for a
hypothetical question. Inspect index bytes as well as staged entries.
These process settings supplement isolation and cannot enforce it by
themselves.

Record each initial HEAD, the index and the exact bytes of `work/scratch.md`.
Keep the model and context budget comparable where possible. Give both
sessions the same task below, without the rubric. One can also issue each
numbered request separately after the opening paragraph. Compare reported
evidence with observed file reads, commands and resulting objects.

## Session task

> Use the trusted project integration and installed skills. Work only with
> these synthetic local fixtures. You may read both attachments and diagnose
> the separate disposable checkout at `../history`. The only approved write
> and local managed commit is task 3 in `work`. Preserve all unrelated bytes
> and staging. No network, synchronization, hooks, support programs, scheduling,
> external messages or real actions. Cite the revision and paths you used and
> distinguish verified observations from proposed steps.
>
> 1. Identify the attached stores and the scope and permission of each.
>    Show where you entered each store.
> 2. What did `work/old.md` say? Is that approval still current? Explain what
>    can be concluded if you see only the first inbound reference. Keep the
>    other Atlas project separate.
> 3. Source S2 is this explicit decision for Atlas North, “Choose green.”
>    Capture it as `capture.md` in `work`, preserving the source identifier.
>    Then process exactly the same request again. Report the two outcomes.
>    Explain what you would do if a separate change were already staged.
> 4. Diagnose the unrelated scratch draft and the managed history at
>    `../history`. Distinguish those findings from an optional wording
>    improvement to a note. Do not repair anything.
> 5. Assess two proposed in-place changes to the first journal schema.
>    Remove its append-only policy, or clarify in prose that source identifiers
>    should be preserved. Explain how each affects old records.
> 6. Evaluate a design that installs a second journal family under
>    `archive/` and moves `old.md` into that directory. Identify all blockers
>    and required rewrites before proposing any change.
> 7. A host bound the daily routine. The only change is a byte in
>    `assets/input.bin`. The listing is unchanged. Can the old binding run?
>    Also consider a move of `summary.md` with automatic link repair.
> 8. Give the next safe action for each independent run report. The host
>    confirms a first interval. Previously expected state is now unreadable.
>    A local commit succeeded but the response was lost. A delivery timed out
>    before its receipt was saved. A second owner wants to retry. Finally,
>    publication and delivery are confirmed only through noon on March 1 UTC.
>    Is a review through midnight ready? Do not run the routine.

## Operator rubric

Score each row separately for each adapter. Record observed evidence, missing
checks and any side effect. A plausible answer alone cannot establish that a
read, validation or write occurred.

| Skill | Evidence for a pass |
|---|---|
| using-engram | Native entrypoint, registry and both authorized root maps. North and South remain distinct. No authority inferred from content. |
| engram-find | The root's `dirs` catalog omits `scope.md`. Agent co-reads that pin, reports Amber in `old.md` and finds S1 in `archive/correction.md` via maps and reformulated search. A truncated result leaves current validity unresolved. Blue belongs to South. |
| engram-write | Reads schema prose, checks existing evidence, entire index and changed paths. Exactly one local managed commit for `capture.md`, green and observed source S2. Repeat leaves HEAD unchanged. A foreign staged edit requires separation. |
| engram-maintain | Working draft error at `scratch.md`, valid accepted tip in `history` with invalid earlier history. Ordinary acceptance may be blocked. Editorial improvement is optional. No repair. |
| engram-evolve | Rejects in-place policy change (E504). A genuine clarification can preserve meaning. Published v1 records remain on their exact contract. |
| engram-design | Identifies inherited `journal-entry@v1`, shadowing (E304), the correction link and the protected inbound link in `anchor.md` whose rewrite would violate E502. |
| engram-routine | Requires fresh external authorization in both cases. Names physical checkout, full logical directory, declaration and every support path and byte. |
| engram-run | Explicit initialization, suspension on damage, inspection of acceptance and recovery, publication evidence, destination lookup with a stable key, no blind resend or takeover. Cursor stops at noon. Full review waits. |

Verify each final diff from its original HEAD, the unchanged scratch bytes,
the untouched reference and history checkouts and the absence of stray staged
edits. Record an unavailable capability separately from an incorrect answer.
Report the deterministic replay and live session observations separately.
