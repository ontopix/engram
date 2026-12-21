# Shared-memory acceptance lab

For the local encrypted transport experiment, use the separate
[encrypted rehearsal and two-machine checklist](encrypted.md). The
commands on this page operate on plaintext managed repositories.

Run from the source checkout on Linux or macOS with Git, Python 3.9+ and two
trusted CLI builds. The lab accepts executable paths only. It never uses an
operator remote. Every run creates separate homes and clones, a disposable
bare Git remote, and an independent verifier.

```sh
python3 tools/shared-pilot/lab.py /path/to/rc11 --baseline
python3 tools/shared-pilot/lab.py /path/to/engram --peer /path/to/rc11
python3 tools/shared-pilot/lab.py /path/to/engram --reader /path/to/engram-reader
```

A accepts a capture locally with a stable operation key. B publishes other
evidence by grant. A replays on B's revision. A Git process shim models two
lost replies, one after a successful update and one where the update never
lands. Both also lose the immediate re-observation. The shim uses a synthetic
dispatch trace for the no-update case. This tests the client's uncertainty
boundary and does not simulate transport timing. See the timeout tests in
`internal/syncflow` for the separate deadline checks.

After exit 3, the host keeps the original and replayed commits. It refreshes
the exact branch when supported and resumes the accepted work without a
second capture. The third clone checks both markers exactly once and audits
the history. Each output line is a synthetic receipt. Keep real receipts
outside the memory, keyed by operation and the authorized destination.
Persist intent before accepting, associate the original and replayed commits,
and reconcile the actual record before confirming a delivery. A replay may
satisfy an intent without creating a commit.

## Authorized two-machine GitHub pilot

Use a dedicated **empty test repository** with a single agreed test branch
as its default. Use synthetic data. Keep credentials, hook decisions, grants,
state and receipts in the hosts. Confirm the URL and full ref independently
on both machines. Restrict branch writers to the pilot participants, use
managed commits and linear history, and disable force pushes. The pilot
does not require changing permissions on any production repository.

1. On A, copy `examples/minimal` to a private directory, run `engram init`,
   configure the approved remote, review the entire history and create the
   branch once with `engram push origin BRANCH`. Use an existing branch only
   if its content and lineage are authorized for the pilot.
2. On B, run `engram clone URL DEST`. Configure local Git author identity in
   each checkout. Use separate adapters. Record `engram --format json shared
   origin BRANCH --refresh` on both hosts. Check the same destination, ref
   and read commit. Preserve that observation as the starting receipt.
3. Accept the lab's A and B edits with `commit --no-sync`. Publish B with
   explicit `sync origin BRANCH`. Verify A's cached read stays on the old
   revision and an explicit refresh observes B without moving A's HEAD.
   Synchronize A and repeat the independent checks from a fresh clone C.
4. Repeat with new operation keys and a grant only for B. Revoke the grant
   before handing off ownership. Use a separate, manual clone for protected
   decisions. Revoke a premise from B in a different file and verify that
   `sync origin BRANCH --expect-remote BASE` on that clone stops before
   publication. Keep the pending decision isolated.
5. On the disposable branch only, exercise rejection of an external invalid
   update last. The local automated test constructs a merge whose tree
   remains valid. If branch protection blocks the update, record that
   rejection. Otherwise confirm the agents withhold the snapshot and stop
   integration. Do not repair by rewriting remote history.

Stop on lost edits, unauthorized publication, false confirmation or duplicate
delivery. Disable automatic synchronization, pause dependent effects, keep
all clones and receipts, and reconcile each destination before resuming.
For admissible history, publish corrections forward through managed edits.
An invalid history requires separate operator recovery and a verified lineage.
