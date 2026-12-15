# Private sealed state

`securestate` accepts opaque bytes on macOS arm64 and Linux amd64/arm64.
The caller seals and authenticates them, reserves distinct state and exchange
names, and supplies any independent evidence needed to detect loss or rollback.

Use a pre-existing, owned 0700 directory on a trusted local volume outside Git.
Pass a clean absolute path with no symlink components. Ancestors must belong
to root or the effective user. Shared writable ancestors require the sticky bit.
Use case-sensitive directories on Linux. The host excludes additional ACL
grants, detached Git storage, untrusted same-account writers and filesystems
without reliable locks, atomic rename and durable sync.

* `Open` waits for an exclusive advisory directory lock until cancellation.
  Always call `Close`. The context only controls acquisition. `Root` returns the
  original path. Keep it out of diagnostics.
* `Read` returns `nil, nil` for absence. A missing file alone cannot prove
  that a name has never been used. `Replace` checks the expected bytes before
  staging and again before publication. A nil expected value requires absence.
  A non-nil empty slice represents an empty file. Nil payloads are rejected.
* `ReadPrivate` requires an existing file. `WritePrivate` only creates a new
  file. Both check the private parent without taking the directory lock.
  Other entries may coexist in the same home.
* Names contain 1–80 ASCII letters, digits, dots, underscores or hyphens.
  Exclude `.`, `..`, `.git` and combinations that form Git directory markers.
  Files must be owned, regular, 0600, single-link and at most 9 MiB.

A write flushes and verifies a private sibling, renames it atomically, flushes
the directory and verifies the published file. Creation requires exclusive
rename. macOS requires `F_FULLFSYNC` and Linux uses `fsync`. A process exit
can leave private `.securestate+` staging files. They are never adopted.

`ErrConflict` indicates a failed comparison or creation race. `ErrUncertain`
requires reconciliation before retry, including when a directory flush
fails after publication. A visible value alone does not establish durability.
The lock serializes cooperating writers. The package provides no transaction
across files or protection against writers that bypass the lock.
