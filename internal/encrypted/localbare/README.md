# Synthetic local bare transport

Use generated data only. Ordinary builds support Darwin arm64 and Linux
amd64 or arm64. This adapter has no endpoint discovery, network operation,
credential handling, key handling or permission store.

## Persistent test reservation

Call `CreatePersistent(ctx, dir, b)` once and keep the returned `Identity`
outside the reservation in protected controller storage. Later processes
use `OpenPersistent(ctx, dir, b, pin)` to obtain an `outergit.Transport`.
The signatures match `Create` and `Open`. Pins are specific to their mode.
Persistence allows reopening across processes. The controller remains
responsible for freshness and crash recovery.

Choose an existing, empty, dedicated 0700 directory owned by the caller.
Use a clean absolute path without symlinks. The directory and its ancestors
must contain neither `.git` nor `HEAD`. Ancestors must belong to root or
the caller. Group or world writable ancestors require the sticky bit.
The adapter checks the location again on each operation. Quarantine uses
a private directory inside the locked reservation so object links stay on
the same filesystem. Leftover quarantines block reuse.

## Connecting two clients

The original lab functions require a fresh, empty, owner-only (0700) direct
child of `/private/tmp` on Darwin or `/tmp` on Linux. Use the canonical
spelling. The harness owns cleanup, including after failed initialization.
Keep the reservation until **both** clients
have finished. Give the second controller the exact directory, binding and
32-byte identity through trusted lab state outside the repository. Never
derive them from the advertised ref or a file in the reservation.

```go
// Harness setup, once per disposable destination. b is a pinned
// outergit.Binding with a nonzero Destination, Ref and Format.
labRoot := "/tmp"
if runtime.GOOS == "darwin" {
    labRoot = "/private/tmp"
}
dir, err := os.MkdirTemp(labRoot, "engram-e4-*")
if err != nil {
    return err
}
defer os.RemoveAll(dir) // only after the second client is done
pin, err := localbare.Create(ctx, dir, b)
if err != nil {
    return err
}

tx, err := localbare.Open(ctx, dir, b, pin)
if err != nil {
    return err
}
publisher := outergit.Client{Binding: b, Transport: tx, Verify: verifyPublisher}
a, err := publisher.Create(ctx, a1, prepareAuthorization)
if err != nil {
    return err // retain the exact attempt and reconcile any uncertain result
}
// The controller independently observes A1, verifies its target and
// deadline, and records possible exposure before permitting release.
pair, err := publisher.Advance(ctx, a.Tip, prepareRelease, p1, d1)
if err != nil {
    return err
}
if !pair.PairAttempted() || !pair.ExactReadback {
    return outergit.ErrUncertain
}

// Independent client, including after dropping all sender-side caches.
// floor comes from independent controller evidence, never from this store.
rx, err := localbare.Open(ctx, dir, b, pin)
if err != nil {
    return err
}
reader := outergit.Client{Binding: b, Transport: rx, Verify: verifyReceiver}
tip, err := reader.Receive(ctx, floor, beginReceive)
if err != nil {
    return err
}
// Continue the controller's checks before accepting anything at tip.
```

The callbacks, envelopes and protected floor belong to the controller.
Use `outergit.CommitID` to bind D1 to P1. Use `Observe` for side-effect-free
inspection only. The controller verifies all signatures, wire semantics,
channel, membership, exposure, freshness and authorization. It handles
restrictions, private receipts, recovery, decryption and the inner audit.
A successful Git read alone grants no authority.

## What this adapter checks

- The reservation contains only `outer.git`. A pin binds the controller's
  binding, path, device, inodes, birth times and initial Git configuration
  and HEAD bytes. Each operation checks ownership, permissions and the
  physical layout under an advisory directory lock. No redirects, symlinks,
  multiply linked files, alternate databases, hooks, packed refs, extra refs,
  logs, overlays or ambient Git settings are admitted. Git runs with an
  explicit environment, disabled protocols and no inherited repository.
- The files backend has one exact loose branch and loose objects only.
  Ref names use ASCII letters, digits, dot, underscore, hyphen and slash
  within the lab subset of `refs/heads/`, at most 512 bytes and 240 per
  component. The branch and all object files must be absent for creation.
  Both SHA-1 and SHA-256 are supported as Git object formats.
- The only input supported by `CompareAndSwap` is the synchronous
  `*bytes.Reader` handed off by `outergit.Client`. Unknown readers cannot
  guarantee cancellation. The adapter bounds and inflates every PACK v2
  entry before Git checks the checksum and unpacks it in a fresh private
  bare directory. No deltas, tags, thin bases, trailing bytes or repeated
  objects are allowed. The read-only candidate combines the old reachable
  closure with **all** unpacked objects. The existing `outergit` reader
  checks raw IDs, exact closure, shape and linkage before installation.
- Git performs one `update-ref --no-deref` with the exact previous ID, or
  all zeros for A1. Only P1/D1 can advance A1, in one update to D1. Later
  updates add one child. A stale contender can be refused under the lock
  before starting Git. Only a started conditional operation sets
  `CASAttempted`. Retain possible exposure even on rejection. No retry.
- Readers request the current tip only. They follow bounded raw edges
  and return batch frames for reachable objects only. A dangling object
  consumes the storage budget and cannot supply a missing pack entry.
  Callers use `outergit.Client` to validate the frames and stabilize the
  observation. Failures use `outergit.Failure` or context errors.

## Limits and assumptions

Each operation has a 30-second ceiling or the caller's shorter deadline.
The laboratory store bounds its whole snapshot to 4,096 objects, 512
commits, 96 MiB of expanded object data and 128 MiB of compressed loose
files. The persistent scoped store uses the first three limits per
read page and bounds each incoming pack independently. Its physical
inventory includes unreachable files. Publication checks the new closure
against the authenticated parent before installation. The existing
reader follows direct parent links across page boundaries under a
stable reference. Both modes enforce 32 MiB per blob, 2,048 bytes per
tree, 512 bytes per commit and 97.5 MiB per input pack. Directory
enumeration, temporary storage and memory copies cost extra.
These are application limits. There is no OS resource sandbox or secure
erasure guarantee.

Use the system Git with `--no-lazy-fetch` support. Direct invocations use
`/Library/Developer/CommandLineTools/usr/bin/git` on Darwin and
`/usr/bin/git` on Linux. Before opening or advertising, configure a stable
PATH resolving to that executable or `/usr/bin/git`, and a private TMPDIR.
The outergit client prepares packs separately with its own Git lookup.

Linux requires `statx` birth times, directory locks and hard links on a
trusted local filesystem. The host check admits the ext family, XFS, Btrfs,
tmpfs and overlayfs when the required capabilities are available. The
operator must ensure the backing storage is local.

Trust the host, its local filesystem and system Git. The harness must be the
exclusive owner and all participants must use the adapter. The lock does
not protect against a hostile same-UID process racing filesystem calls.
The pin cannot detect coherent rollback, deletion of all mutable state or a
different view served elsewhere. Keep a separate trusted checkpoint.
A crash or interruption during installation can leave unreachable files,
a lock or a quarantine. Never infer non-delivery from an error. Reconcile
the exact intent independently and discard damaged fixtures. There is no
automatic repair, durable journal or real-service guarantee.

Run `go test -race ./internal/encrypted/localbare` on the lab host.
The tests use opaque framing fixtures, including an independently scanned
positive control, rejected transfers and lost acknowledgments. Cryptographic
interoperability and complete restoration belong to the separate E4 harness.
