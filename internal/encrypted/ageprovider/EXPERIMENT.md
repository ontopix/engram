# Native age experiment

Synthetic evidence for `engram-encrypted-git/v1-draft.2` at base
`76ac8a1bc5683c789e54411a3a246e8dfbf8f0ee`. E0 remains open. This package
is disconnected from the CLI, Git, persistent key storage and authorization.

## Provenance verified on 2026-12-14

- macOS 26.4.1, darwin/arm64, Go 1.26.3 for Engram. Both official binaries
  reported v1.4.0, Go 1.27.0, unmodified revision
  [27282b6](https://github.com/FiloSottile/age/tree/27282b6f4feedd127d810e21e119d1ca61fcbadb).
- [Official release](https://github.com/FiloSottile/age/releases/tag/v1.4.0),
  asset `age-v1.4.0-darwin-arm64.tar.gz`. Checked both asset digests against
  the GitHub release API. Verified the detached proof over the archive with
  [upstream's Sigsum keys](https://github.com/FiloSottile/age/blob/v1.4.0/SIGSUM.md),
  `sigsum-verify` v0.13.1 and policy `sigsum-generic-2025-1` before execution.
  Matched the key list to the Go checksum database verified source module
  `filippo.io/age@v1.4.0` (`h1:1WiolPTPrUqRHJEnqIBkUs31omwmDJTLFwVln7MHorI=`).
  Tools and caches for that check were isolated outside the Engram module.
- [C2SP age v1, revision fc7f312](https://github.com/C2SP/C2SP/blob/fc7f312aff098ed080f3dd5a3da4fd820be17a2e/age.md)
  and [native hybrid recipient code](https://github.com/FiloSottile/age/blob/v1.4.0/pq.go).

| File | SHA-256 |
| --- | --- |
| Archive | `4df1e454ac5385da12332df159e74c1c834cd59aac80dc084d0dcac3a9ce4876` |
| Archive proof | `c77a6a002b19c3858e1cd92358583823435c6992e2b9c6fe4179ab1edf51e917` |
| age | `07af3c9eb6db71ff3a59ab89a08fa7af08bd80bbf4d8295b1c5fe0a61de2dc81` |
| age-keygen | `950cb06b5860ead929d6723d71e9aa126ff6a70f49ed3c7084a1e416dd78f152` |
| C2SP age.md | `b0a767b91a184c536e8a04002f7bba7521388fee3989f5891e23cc1aaa00232f` |

## Reproduce the focused checks

Use a private, controller-owned directory containing the two verified
executables outside any repository. Use its physical absolute path with
no symlink components. The directory variable is test-only. No executable
lookup, installation or download occurs in the provider.

```sh
go test -count=1 -skip '^TestNative' ./internal/encrypted/ageprovider
ENGRAM_TEST_AGE_DIR="$verified_dir" go test -count=1 -run '^TestNative' -v ./internal/encrypted/ageprovider
ENGRAM_TEST_AGE_DIR="$verified_dir" go test -count=1 -race ./internal/encrypted/ageprovider
go vet ./internal/encrypted/ageprovider
```

## Observations

- **Native tests passed.** Fresh keys for two environments, a custodian and
  an epoch derived distinct recipients via `age-keygen -y` on stdin.
  Private identities were 77 uppercase bytes and recipients 1,959 lowercase
  bytes without LF. Wrong checksums, extra lines and duplicate recipients
  failed. Repeated encryptions differed. All three intended identities
  opened the ring. An epoch identity could not open it. The custodian could
  not directly open epoch data. A 257-recipient ring opened for the last
  recipient. Both recipient lists and individual identities passed through
  an inherited pipe on fd 3, with payload on stdin.
- **Authentication tests passed.** A direct probe of age on 220,000
  synthetic bytes with the last ciphertext byte removed emitted 196,608
  plaintext bytes before exiting 1. The adapter returned zero bytes on
  truncation, tampering, trailing input, part reordering, wrong identities,
  source failures and cancellation. The 32 MiB part boundary and exact
  2 MiB ciphertext limit passed. An extra byte over budget failed.
- **Independent structural tests passed.** The binary header must contain
  only `mlkem768x25519` stanzas with a single canonical unpadded Base64
  argument encoding 1,120 bytes, a 32-byte body per stanza and a 32-byte
  header MAC. The gate rejects armor, extra or unknown types in any position,
  password, SSH, plugin and classical modes, duplicate encapsulations,
  malformed encodings and incorrect counts before invoking age. This check
  uses neither `age-inspect` nor the outcome of decryption.
- **Simulated process tests passed.** A test-only child checked pipe
  delivery, isolated working directory, no terminal, no inherited canary
  in arguments or environment, bounded diagnostics, excess output, failure
  after partial output and timeout while a pipe was blocked. Missing or
  substituted binaries failed closed. No check uses real credentials.

## Integration limits

- Only this host architecture and binary pair are enabled. Recheck hashes
  before each execution. The controller must protect the executable path
  against same-user replacement through launch. Require disabled core dumps.
  Memory clearing is best effort. OS key custody, swap and host isolation,
  additional targets and independent security review remain open.
- Two simultaneous helpers per process, 30 seconds per operation, one second
  for pipe draining, 4 KiB discarded diagnostic limit. The child has a
  two-processor Go scheduler and a soft 64 MiB Go memory target. The in-memory
  output cap is 64 MiB for data, below the 1 GiB draft ceiling. Larger
  packages require a reviewed quarantine strategy. The controller owns
  aggregate CPU, memory, history and disk budgets.
- Policy should call `ValidateRecipient` and `Recipient` for native checks.
  Verify signatures and digests before decryption. Retain the signed ring's
  structural count until its directory opens, then compare against members
  plus one custodian. Anonymous stanzas cannot establish the other recipients'
  identities. Enforce role history and retirement separately. Keep prepared
  ciphertext private through authorization and release it only in phase two.
  No signing, custody, release decision or transport history is implemented here.
