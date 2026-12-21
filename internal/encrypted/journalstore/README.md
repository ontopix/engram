# Private E5 and E6 journal storage

Local macOS ARM64 experiment for [draft.2](../../../docs/proposals/encrypted-transport.md)
§§2.3, 7.1 and 7.3 and the [implementation plan](../../../docs/proposals/encrypted-transport-implementation-plan.md)
cases K, M and T. Use generated evidence only. Images are private **plaintext**.
Keep secrets, key handles and raw artifacts out of both journals.

## Integration

Provision distinct physical directories and distinct external
`clonejournal.Anchor` slots for administration and data. Never reuse the
acquisition or receipt slot. Use the same directory and slot for every
writer of a given journal and binding, including after process restart.

```go
images, err := journalstore.Admin(adminDir)
if err != nil {
    return err
}
admin.Images, admin.Anchor = images, adminSlot

store, reader, err := journalstore.Data(dataDir, dataSlot)
if err != nil {
    return err
}
data.Store, data.Anchor = store, reader
```

Here `admin` and `data` are otherwise provisioned `adminjournal.Journal`
and `datajournal.Journal` values. Pin the binding and branch independently.
The host provides trusted time, verification, the operation lock across
journals and handoff, and all referenced evidence. The directory lock
covers one storage operation. There is no cross-journal transaction.

Call the journal's `Create` only during explicit fresh provisioning.
After a failure or restart reopen with the original inputs and call
`Read`. A successful read reports historical evidence. Never infer
permission to dispatch or retry from a read, a timeout or a lost reply.
Reconcile an `Unknown` attempt through the data journal.

## Trust boundary

* Each slot must implement durable, linearizable compare-and-swap over the
  complete generation and SHA-256 digest. Only a provisioned, never-used
  slot can return zero. Loss, suspected restoration or uncertainty must
  return an error. Keep it outside Git and the image restore domain. Slot
  callbacks must honor cancellation and avoid reentering the store.
* Use a pre-existing, owned 0700 directory on a trusted local volume with
  ownership enabled. Supply a clean absolute path without symlinks. Use
  separate locations outside repositories, object stores, other journals
  and planned checkout paths. The implementation checks ancestor ownership
  and modes, Git markers, the journal marker and ancestor `state` or `next`
  entries. The host excludes ACL grants, detached stores, unmarked journal
  locations and untrusted same-account writers. Locks are advisory.
* The first write also creates a private format marker containing the role,
  device, inode and directory birth time. This catches accidental directory
  substitution across opens. Local checks cannot authenticate a new slot,
  protect against a compromised controller or detect a coherent rollback
  of both the slot and the directory. A digest alone cannot recover lost
  obligations. Known restoration requires independent reconciliation under §7.1.

## Commit and interruption

Both adapters use the same immutable images. Each file name contains a
20-digit generation, a hyphen and the lowercase SHA-256 of the exact journal
bytes. Writes use exclusive creation, Darwin `F_FULLFSYNC` on files and
directory, and read-back. Scans reject foreign entries, links, non-0600
files, changed identity, bad lengths and digest mismatches. No cleanup,
overwrite, fallback to an older generation or automatic repair occurs.

* **Administration.** `Admin` validates the local inventory. Only
  `adminjournal.Journal` consults the external seal and performs the CAS.
  Complete competing images can coexist at one generation. An identical
  `Put` is safe. `Get` requires the exact seal. A losing image has no
  authority, even when the winning file is missing.
* **Data.** `Data` checks the slot and inventory on open. The returned
  reader loads the slot independently. The store locks the directory
  across validation, persistence and CAS. It checks every image and the
  external seal before and after CAS. The slot is the only commit point.
  Recovery requires exactly one image per generation from 1 through the
  sealed head. A virgin slot requires an empty directory.

| Interruption during data publication | Result on restart |
| --- | --- |
| Before writing any bytes or names | The preceding sealed state remains authoritative. |
| After creating a marker or image, before external acceptance | A partial or unsealed inventory blocks reads and writes. Preserve it for independent recovery. |
| After external acceptance, including a lost reply | An intact, exactly sealed image is readable. Possible exposure survives the restart. |
| Slot unavailable, stale bytes or missing image | The journal remains blocked. Never reset the slot or recreate the journal. |

## Capacity and verification

Per directory, the lab allows **512 images and 64 MiB total image bytes**
plus the small format marker. Each image is nonempty and at most **16 MiB
for administration** or **2 MiB for data**. Losing administrative candidates
and clock advances consume capacity. Every scan hashes all images, retaining
only the requested bytes. At capacity, reads remain possible and new writes
fail. No compaction or garbage collection is provided.

Paths are limited to 1,024 bytes. Storage calls have a two-minute context
budget and wait up to two seconds for the lock. Cancellation is cooperative
and cannot interrupt a blocked kernel call. The tests use disposable local
files, a synthetic owner and abrupt subprocess exit. They exercise process
recovery without establishing power-loss durability or hardware protection.

```sh
go vet ./internal/encrypted/journalstore
go test -count=1 ./internal/encrypted/journalstore
go test -race -count=1 ./internal/encrypted/journalstore
```
