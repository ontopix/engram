# Experimental local key custody

The host supplies 32 random master bytes through a separate private
descriptor. This package borrows the slice. The host clears it after use,
protects the process and keeps the master separate from all backups. Use a
separate master and custody boundary for offline recovery.

## Identity lifecycle

- `Create(ctx, dir, master, age, role)` returns public material. Every role
  has a new hybrid age identity. A member also gets an Ed25519 writer.
  An owner gets a writer and a distinct administrator. Recovery has no
  signing keys. Opening an owner exposes both signing capabilities, so keep
  that vault outside ordinary agent execution.
- `Open(ctx, dir, master, age)` authenticates the complete record and
  derives its public keys. Call `defer keys.Destroy()` after success. Clearing
  Go buffers is best effort. The host controls copies, swap and crash dumps.
- `Backup(ctx, dir, master, age)` authenticates and returns the original
  170 encrypted bytes for a standalone identity. The host handles
  protected export. Keep the owner backup separate from the recovery
  identity.
- `Restore(ctx, dir, master, age, backup)` validates before writing and
  installs those exact bytes under the same rules as creation. It returns
  the restored public material. The original master is required.

The original record contains a role byte, the 77-byte hybrid identity and
two 32-byte signing seed slots. Unused slots contain zeros.

For a member restored with a checkpoint, the high bit of the member
discriminator marks a state-bound installation. The last 32 bytes hold a
fresh random binding instead of padding. These bytes cannot serve as a
signing seed. The controller includes the binding in the authenticated
journal and cache purposes. Existing standalone images retain their
encoding. Older readers reject the marked form. Ordinary backup and
restore cannot convert it to a standalone member. `CheckpointImage`
returns a member image for the authenticated outer archive only.
`RestoreCheckpoint` requires a successful durable state callback before
publishing the member. Two installations from the same backup cannot
exchange their journals. This does not detect rollback of the complete
installation or of the independent backup digest.

The identity AAD is versioned and independent of location so backups
can move. Compare
the role, recipient and signing public keys with independent trusted pins
before use. Another valid image under the same master can be substituted.
The host owns rollback detection, authorization and role history.

## Storage

Use an absolute physical path of at most 1,024 bytes. Supply a dedicated,
empty 0700 directory or a missing direct child of an owned 0700 directory.
The package checks ownership, permissions, ancestors, Git and Engram markers,
links and the entire directory inventory. The trusted host excludes ACL
grants, undiscoverable Git storage, mount aliases and hostile same-user
modification. Provide persistent local storage. Darwin arm64 requires
local ownership enforcement and full flushes. Linux amd64 and arm64 accept
ext, XFS, Btrfs, overlay and tmpfs. The host must verify backing storage
and reserve volatile filesystems for tests.

Publication locks the directory, writes and flushes only ciphertext in
`.pending` at 0600, renames exclusively to `identity`, flushes the directory
and checks the result. A busy lock or unexpected entry blocks the operation.
After interruption or any error, a complete identity may already exist.
Reopen and compare with trusted evidence. Preserve uncertain state for
review and restore into a fresh private directory when necessary.

## Private journals

`Seal(master, purpose, data)` and `Unseal(master, purpose, data)` use a
separate AAD domain and the exact nonblank purpose (up to 4,096 bytes).
Bind the journal type, scope and expected generation unambiguously from
trusted state. Plaintext may be empty or up to 8 MiB. Clear returned
plaintext after use. Both domains use AES-256-GCM with a fresh 12-byte
nonce and 16-byte tag. Count all encryptions under one master across
purposes and identities and stay within the Go AEAD limit of 2^32.

## Directed verification

Set `ENGRAM_TEST_AGE_DIR` to the verified [age provider](../ageprovider/EXPERIMENT.md)
directory. The tagged Darwin arm64 check additionally uses
`ENGRAM_ED25519_LAB_HELPER` and `ENGRAM_ED25519_LAB_SHA256` for the
[pinned point validator](../labsign/README.md). Without the age directory
the native cases skip. Cross-compilation alone gives no native evidence.

```sh
go vet ./internal/encrypted/keyvault
go test -count=1 ./internal/encrypted/keyvault
go test -count=1 -race -v -tags=ed25519lab ./internal/encrypted/keyvault
```
