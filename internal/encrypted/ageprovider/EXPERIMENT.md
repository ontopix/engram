# Native age experiment

Experimental `engram-encrypted-git/v1-draft.2` provider for Darwin arm64
and Linux amd64/arm64. The caller supplies distinct recipients after
resolving the inherited union of `.engram/pubkeys/`. This package reads no
repository keys, assigns no roles and grants no authorization. It stores no
identities and has no CLI integration.

## Darwin provenance verified on 2026-12-14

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

## Linux provenance verified on 2026-12-15

For each Linux target, the archive and proof matched the SHA-256 digests
in the [official release metadata](https://api.github.com/repos/FiloSottile/age/releases/tags/v1.4.0).
Both archives passed the Sigsum procedure above. The published `SIGSUM.md`
matched the checksum-database-verified v1.4.0 module. The extracted binaries
reported Go 1.27.0, `CGO_ENABLED=0`, the expected OS and CPU and unmodified
revision `27282b6f4feedd127d810e21e119d1ca61fcbadb` via `go version -m`.
The [compiled pins](pins.go) cover the individual executables.

| Target | File | Bytes | SHA-256 |
| --- | --- | ---: | --- |
| linux/amd64 | age-v1.4.0-linux-amd64.tar.gz | 19429511 | `63d2f666efd5456eff86c956449ecb322f2b6eb6c5a5af4714ebb318650867cd` |
| linux/amd64 | age-v1.4.0-linux-amd64.tar.gz.proof | 1996 | `ceca6514c1e74e3e17de97e17736b0b1cfc59deab9a11bb9ac12ef4b2477f865` |
| linux/amd64 | age | 7020545 | `6626cb0c408c915ed7a0142e07a372407b7026acc851ae9850bdfed17f5707af` |
| linux/amd64 | age-keygen | 4051324 | `bcc001aa922dd062ebc8a83385abac101737e3cab7e7efc316097c374fabb7e3` |
| linux/arm64 | age-v1.4.0-linux-arm64.tar.gz | 17791351 | `2d6f8a8c3eb30f365103993601a71fce71e57eeccf6a4c43c42192f899eab436` |
| linux/arm64 | age-v1.4.0-linux-arm64.tar.gz.proof | 1921 | `a44288eeefa0fa2a03dcd2bab72ad44224964c9511aabbe02c56f64fce43df2e` |
| linux/arm64 | age | 6550664 | `e4421cf4609c8a83ed592883e4db33e52749652dd112278acadd86af89cbebec` |
| linux/arm64 | age-keygen | 3853943 | `d39bd4691bbde42d45650bde691c672ee01fae0462fe719a6ed223441622a523` |

## Installation on Darwin and Linux

Provision the [release](https://github.com/FiloSottile/age/releases/tag/v1.4.0)
outside Engram. The provider performs no runtime downloads or PATH lookup.
Choose `darwin-arm64`, `linux-amd64` or `linux-arm64` for `target`. In a
private staging directory, use a separately verified `sigsum-verify` v0.13.1
and an absolute `age_keys` file containing the two public lines from the
[versioned signing instructions](https://github.com/FiloSottile/age/blob/v1.4.0/SIGSUM.md).
Independently verify these keys before use. Set `verified_dir` to a new
physical absolute path outside Git. Set `archive_sha`, `proof_sha`, `age_sha`
and `keygen_sha` to the four reviewed digests for the same target above.

```sh
set -eu
umask 077
file="age-v1.4.0-${target:?}.tar.gz"
base=https://github.com/FiloSottile/age/releases/download/v1.4.0
curl -fsSLo "$file" "$base/$file"
curl -fsSLo "$file.proof" "$base/$file.proof"
printf '%s  %s\n' "${archive_sha:?}" "$file" "${proof_sha:?}" "$file.proof" | shasum -a 256 -c -
sigsum-verify -k "${age_keys:?}" -P sigsum-generic-2025-1 "$file.proof" < "$file"
mkdir -m 0700 "${verified_dir:?}"
tar -xOzf "$file" age/age > "$verified_dir/age"
tar -xOzf "$file" age/age-keygen > "$verified_dir/age-keygen"
(
  cd "$verified_dir"
  printf '%s  %s\n' "${age_sha:?}" age "${keygen_sha:?}" age-keygen | shasum -a 256 -c -
  chmod 0500 age age-keygen
)
```

On Linux the checksum commands can also use `sha256sum -c -`. The process
owner must own the `0700` directory and both single-link `0500` regular
files. Each ancestor must belong to root or the effective user. Shared
writable ancestors require the sticky bit. Symlinks and Git markers
(`.git`, `HEAD`, `objects`, `refs`) anywhere along the path fail closed.
The host must also exclude detached Git storage, untrusted ACLs and mounts.
Use `ulimit -c 0` in the launching shell. Darwin requires `/dev/fd`.
Linux requires procfs at `/proc/self/fd`. Neither platform needs a
particular temporary directory.

Pass the directory explicitly to `ageprovider.Open(ctx, verifiedDir)`.
It checks both version strings. Each invocation checks the selected
executable's path, ownership, size and digest. Linux launches through
the verified descriptor on fd 3, or fd 4 when fd 3 carries the private
pipe. Darwin launches the checked path. The host must prevent same-user
replacement and modification through launch. See the separate
[Ed25519 installation](../../../tools/ed25519check/README.md).

## Reproduce the focused checks

Run from the checkout. The directory variable is test-only. Without it
the native age tests skip.

```sh
ulimit -c 0
go test -count=1 -skip '^TestNative' ./internal/encrypted/ageprovider
ENGRAM_TEST_AGE_DIR="$verified_dir" go test -count=1 -run '^TestNative' -v ./internal/encrypted/ageprovider
ENGRAM_TEST_AGE_DIR="$verified_dir" go test -count=1 -race ./internal/encrypted/ageprovider
go vet ./internal/encrypted/ageprovider
```

## Original synthetic Darwin observations

These observations describe the initial draft.2 fixtures at base
`76ac8a1bc5683c789e54411a3a246e8dfbf8f0ee`.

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
  source failures and cancellation. The 32 MiB part boundary passed.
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

## Exact envelope limits

`TestNativeStreamBounds` passed on the pinned host with and without the Go
race detector. The synthetic plaintext exercises age framing only. The
keyring cases test the provider's byte budget independently of the policy
grammar, membership requirements and maximum number of epoch keys.

| File kind | Stanzas | Plaintext bytes | Accepted ciphertext bytes | Rejected valid ciphertext bytes |
| --- | ---: | ---: | ---: | ---: |
| Data | 1 | 67,090,837 | 67,108,864 | 67,108,865 |
| SingleControl | 1 | 2,094,997 | 2,097,152 | 2,097,153 |
| Keyring | 1 | 2,094,997 | 2,097,152 | 2,097,153 |
| Keyring | 2 | 2,093,440 | 2,097,152 | 2,097,153 |

Each exact case round-tripped through the provider. Adding one plaintext
byte produces one extra ciphertext byte in all four cases. A test-only call
to the pinned executable generated and authenticated each oversized file.
Provider decryption returned `ErrLimit` and nil output both for that valid
file and for a complete in-budget file followed by an extra byte in a
separate read. Encryption returned the same failure for the listed plaintext
length plus one, the full ciphertext budget as plaintext, and that budget
plus one. A single stanza can also encode data. `StanzaCount` checks generic
framing, while `Encrypt` and `Decrypt` enforce the selected control budget
even for a one-stanza ring.

The header occupies 70 fixed bytes plus 1,557 bytes per stanza.
Add a 16-byte nonce, the plaintext and a 16-byte tag per
64 KiB chunk, with at least one tag. After a full 65,552-byte encrypted
chunk, an additional 1 through 16 bytes cannot form a valid final chunk.
`TestPayloadLengthGaps` caught the old structural check accepting a
65,553-byte payload after the nonce. The corrected check rejects these gaps
after one and two full chunks for 1, 2 and 257 stanzas.

The 64 MiB limit bounds one data envelope. Aggregate memory includes
overlapping buffers during growth, caller-held results and test overhead.
Running the compiled test binary under macOS `/usr/bin/time -l` with
`-test.count=1 -test.run '^TestNativeStreamBounds$'` reported maximum RSS
of 349.3 MiB normally and 1,226.7 MiB with `-race`. These observations
include fixture generation and do not establish a process memory ceiling.

## Integration limits

- Memory clearing is best effort. OS key custody, swap, host isolation
  and production security review remain open.
- Two simultaneous helpers per process, 30 seconds per operation, one second
  for pipe draining, 4 KiB discarded diagnostic limit. The child has a
  two-processor Go scheduler and a soft 64 MiB Go memory target. The in-memory
  output cap is 64 MiB for data, below the 1 GiB draft ceiling. Larger
  packages require a reviewed quarantine strategy. The controller owns
  aggregate CPU, memory, history and disk budgets.
- Use `ValidateRecipient` and `Recipient` for native checks. Verify
  signatures and digests before decryption. Compare the signed stanza count
  with the expected number of distinct recipients. Anonymous stanzas alone
  cannot establish recipient identities. The caller owns authorization,
  release decisions and transport history.
