# Two-machine GitHub pilot for scoped encryption

**Prepared, awaiting an authorized external trial.** Use disposable
synthetic text, test identities and a dedicated private repository.
Follow the [operator guide](../../docs/scoped-encryption.md) and
[transport requirements](../../internal/encrypted/githubgit/README.md).
Do not repurpose an existing memory remote.

## Provisioning

1. Obtain explicit approval for both machines, a new empty GitHub repository
   and one test branch. Record the approved endpoint and branch privately.
   Require a single conditional branch, no other refs or services writing
   to it. Verify the SSH host key and agent on SSH hosts. For HTTPS use
   the explicit token grant on a host without an SSH agent. Keep repository
   spelling and case identical across both transports.
2. Build the same commit on both machines. Record host, Git version,
   verified provider digests and CLI revision. Run the local rehearsal
   on each host. Abort on any error or unexplained skipped check.
3. Give writer A on host one, writer B on host two and a separate,
   isolated subtree environment C distinct private key files
   (`engram key new`), each outside any repository and, where it is
   sealed, with its own password. C must have no access to A's or B's key
   file, user state directory, checkout, temporary directory or
   credentials. Verify the three fingerprints out of band.
4. Initialize a private test store for A. Use unique synthetic markers
   in root, sibling, notes, a nested directory, an attachment and an
   earlier commit. Include a deleted file in history. Make A and B root
   members. Place C only under `notes/.engram/pubkeys/`.

## Acceptance record

Retain the actual result and a private evidence reference for each row.
Stop on disagreement. Never copy secrets, content or private paths to CI.

| Exercise | Required result |
|---|---|
| A creates the channel | One new signed outer commit with only record, signature and opaque numbered parts. An ordinary plaintext push is denied. |
| B receives the independently transferred root public file and pin | A fresh clone reproduces all inner commits and reachable objects. A substituted initial key or pin leaves no checkout. |
| C requests a view | Root clone, root export and sibling export fail. The notes export matches all intended files, with no sibling, parent map or Git objects. |
| Two concurrent writers | Exactly one direct child wins. Reconcile any uncertain attempt before a new sync. Compare signed ancestry out of band and verify the combined edits on both hosts. |
| Mixed transports | A creates over HTTPS without an agent. B clones and writes over SSH without a token. A pulls and publishes over HTTPS. Both hosts and a fresh HTTPS clone agree on the final history. |
| Admission, split and removal | A newly admitted root recovers an older revision. Historical exports retain the original directory layout. After removal the old key cannot open the next packet. |
| Connectivity failure | Interrupt a synthetic attempt before or after dispatch. A retained pending state blocks further sends. Recovery requires exact evidence. An unchanged parent alone is inconclusive. |
| Independent comparison | Both hosts confirm the same signed heads. A rollback of a known checkpoint is rejected. Conflicting views require stopping both writers. |
| Confidentiality inspection | Inspect decompressed external objects and diagnostics for every synthetic marker, path, inner ID, message and private key. Record visible timing, box sizes and public signing metadata. |
| Writer recovery | After a confirmed write, retain a copy of the writer's private key file and the latest pin independently. Advance the other writer, then remove the writer's checkout and user state directory and clone again with the copied key file and the retained pin. Verify both observations and the complete checkout before enabling the replacement. |
| Cost and recovery | Measure elapsed time, memory, process and disk peaks, packet growth, backup restoration and clean acquisition. Report host-specific limits and failures. |

After each round, retain the two pins outside the test channel. A pin
identifies a signed observation. Record local integration and pending
work separately. Use the source checkout's
[offline comparison](README.md#comparing-independent-observations)
on a fresh capture and retain the signed record digest with the result.
Repeat after restoring the writer. If either point is missing, keep both
environments and pause publication. An earlier common ancestor cannot
resolve which of two later views is current.

The pilot ends with a review of the evidence. Keep any unsettled
obligation and both independently retained pins. Retiring the test channel,
issuing release tags and migrating real stores require separate decisions.
