# Standalone Ed25519 point validator

Ordinary Darwin arm64 and Linux amd64/arm64 builds expose
`wire.SodiumLabValidator(ctx, absolutePath, sha256Pin, timeout)` and
[`labsign.NewNative`](../../internal/encrypted/labsign/README.md).
The `ed25519lab` tag selects the real-helper integration tests. Build
`check.c` separately. No Go package links to libsodium, and neither
provider installs dependencies at runtime.

## What this checks

With no arguments, the helper takes exactly one 32-byte Ed25519 point
followed by EOF on stdin. With `--batch`, stdin starts with a two-byte
big-endian count from 1 to 1,024, followed by that many 32-byte points
and EOF. One ASCII verdict covers the whole request. Any invalid point
rejects the whole batch. A helper pinned before the batch extension can
reject the option with status 2 and empty output. In that case the
adapter checks every point individually using the same verified private
image and the same deadline. Rebuild and independently pin the new helper
to use a single subprocess per batch.

A successful process returns a single ASCII
`1` for acceptance or `0` for rejection, without an LF. Invalid input exits
with status 2. Initialization, version or output failures exit with status 3.
The adapter treats bad process status, stderr, any other stdout, missing or
changed providers and timeouts as `wire.ErrCapability`. Only a clean negative
verdict maps to `wire.ErrKey`. No provider diagnostics cross the boundary.

[libsodium's point validation documentation](https://doc.libsodium.org/advanced/point-arithmetic#point-validation)
specifies canonical encoding, curve membership, exclusion of small order
and **membership in the main subgroup**. It also documents a problem with
older versions. The helper requires [1.0.22](https://github.com/jedisct1/libsodium/releases/tag/1.0.22-RELEASE)
in both the headers and linked library and follows the official
[initialization guidance](https://doc.libsodium.org/usage).

Main subgroup membership is an **additional local restriction** on A and R.
The negative test uses the upstream
[`not_main_subgroup_p` vector](https://github.com/jedisct1/libsodium/blob/1.0.22-RELEASE/test/default/core_ed25519.c#L14-L17).
An implementation of draft.2 could admit a canonical point of mixed order
that this helper rejects. Interoperability requires independent agreement
on the stronger point rule or a reviewed validator matching the draft
exactly. E0 remains open. This experiment changes no wire bytes.

Go's `crypto/ed25519.Verify` still checks the exact record and signature,
including R and S, using the equation without cofactor multiplication.
The helper never receives a signature, message, private key or directory.
The experiment includes [RFC 8032 §7.1](https://www.rfc-editor.org/rfc/rfc8032#section-7.1)
tests 1 and 2, fresh unsigned public keys, invalid encodings, a signed
A1/P1/D1 chain with dummy payloads, and failure cases for the provider.
These checks do not establish ciphertext validity or authorization to deploy.

## Darwin installation

Use the repository root, an already installed local libsodium and a trusted
toolchain. Review the source and verify the installation independently.
The original arm64 Tahoe run used Apple clang 21.0.0 and Go 1.26.3. The
Homebrew receipt identified a stable `homebrew/core` bottle. The cached
bottle matched the [published Homebrew metadata](https://formulae.brew.sh/api/formula/libsodium.json)
for 1.0.22 on `arm64_tahoe`. Its static library and all 77 headers matched
the installed bytes. These are provenance observations for this build.

| Artifact | SHA-256 |
| --- | --- |
| Homebrew arm64 Tahoe bottle | `665929906297818edf15955cf4e4faefca7d717271c9fa448291989d2511d266` |
| Installed `libsodium.a` | `0c25cec8efa8a123ba91224c310fea1b9c2b34b1b6d6c10b2df19434343d6cce` |

Use a private working directory outside the checkout. Link the archive
explicitly to avoid selecting the dynamic library.

```sh
set -eu
umask 077
test "$(pkg-config --modversion libsodium)" = 1.0.22
archive="$(pkg-config --variable=libdir libsodium)/libsodium.a"
/usr/bin/shasum -a 256 "$archive"
lab="$(mktemp -d "${private_parent:?supply physical path}/engram-ed25519check.XXXXXXXX")"
helper="$lab/ed25519check"
/usr/bin/cc -std=c11 -O2 -Wall -Wextra -Werror \
  -I"$(pkg-config --variable=includedir libsodium)" \
  tools/ed25519check/check.c "$archive" -pthread -o "$helper"
chmod 0500 "$helper"
/usr/bin/otool -L "$helper"
/usr/bin/nm "$helper" | grep '_crypto_core_ed25519_is_valid_point'
/usr/bin/shasum -a 256 "$helper"
```

Verify the single `/usr/lib/libSystem.B.dylib` dependency and the linked
point-validation symbol. Record the approved executable digest separately
from the checkout and executable. Compiler or SDK changes can change the
digest.

## Linux installation

Build on Linux x86-64 or AArch64 using a trusted native toolchain with
`cc`, static libc, make, binutils, GNU coreutils, tar, gzip and standard
Unix build utilities. The [offline script](build-linux.sh) uses the upstream
[1.0.22 release](https://github.com/jedisct1/libsodium/releases/tag/1.0.22-RELEASE)
tarball. Prepare it separately from the build. No Engram process fetches or
builds anything.

The release asset SHA-256 is
`adbdd8f16149e81ac6078a03aca6fc03b592b89ef7b5ed83841c086191be3349`.
On 2026-12-15 the release digest and detached OpenPGP signature matched
the archive. The signing subkey was
`0C7983A8FD9A104C623172CB62F25B592B6F76DA`, under primary key
`54A2B8892CC3D6A597B92B6C210627AABA709FE1` from the
[upstream integrity instructions](https://doc.libsodium.org/installation#integrity-checking).
To reproduce, provision a dedicated keyring with that verified public key,
download the archive and its signature in a private staging directory and
verify before building.

```sh
set -eu
umask 077
base=https://github.com/jedisct1/libsodium/releases/download/1.0.22-RELEASE
archive=libsodium-1.0.22.tar.gz
curl -fsSLo "$archive" "$base/$archive"
curl -fsSLo "$archive.sig" "$base/$archive.sig"
gpgv --keyring "${sodium_keyring:?supply absolute verified public keyring}" "$archive.sig" "$archive"
```

Choose a **new**, physical, private directory outside Git with trusted
ancestors. Build from the reviewed checkout. Use absolute paths for
`staging` and `lab`. The output location must allow execution and temporary
private subdirectories.

```sh
set -eu
umask 077
mkdir -m 0700 "${lab:?set new private directory}"
sh tools/ed25519check/build-linux.sh "${staging:?}/libsodium-1.0.22.tar.gz" "$lab"
helper="$lab/ed25519check"
readelf -hW "$helper"
readelf -lW "$helper"
sha256sum "$helper"
```

The script verifies the SHA-256 of a private copy before extraction. It
builds static libsodium and links its archive directly. It requires an
`ET_EXEC` image under the 1 MiB limit, rejects interpreter and dynamic
segments, and probes the base point and the all-zero point. The Go adapter
also checks the ELF class, byte order, CPU and executable segment. Review
the build and approve the helper digest independently for each target.
The source archive digest cannot serve as the executable pin.

## Focused tests

Supply the independently approved 64-hex digest in `approved_sha256`.
Never refresh the pin from a candidate at validation time.
Only the tagged tests read these environment variables.

```sh
export ENGRAM_ED25519_LAB_HELPER="$helper"
export ENGRAM_ED25519_LAB_SHA256="${approved_sha256:?supply the independently approved pin}"
CGO_ENABLED=0 go test -count=1 -tags=ed25519lab ./internal/encrypted/wire
CGO_ENABLED=0 go vet -tags=ed25519lab ./internal/encrypted/wire
go test -count=1 -race -tags=ed25519lab ./internal/encrypted/wire
CGO_ENABLED=0 go test -count=1 ./internal/encrypted/wire
```

## Trust and operating limits

Use an absolute physical path under a controller-owned `0700` directory.
The executable must be an owned, single-link regular file, mode `0500`, at
most 1 MiB. All ancestors must belong to root or the effective user. Shared
writable ancestors require the sticky bit. Symlinks, Git worktree markers,
and bare repository markers are rejected. Keep detached Git storage, ACL
grants and untrusted mounts away from this tree. The controller protects
the path and pin from same-user interference.

Supply a fresh point audit per command or standalone audit. Every call rechecks the managed path,
permissions, current SHA-256 and native format. Up to 1,024 successful
point verdicts are retained per validator. A repeat can skip starting a
child after these checks. Rejections and capability failures are never
cached. Concurrent misses may run independently. On a miss the adapter
executes a fresh private copy of the exact hashed bytes under the managed
directory with an empty environment and working directory `/`. There is
no PATH lookup, ambient temporary directory or alternative verifier.

Use a positive per-request timeout of at most five seconds. Expiry cancels
the child and blocks acceptance. Local filesystem calls are synchronous
and cannot be interrupted by this timeout. The experiment trusts the OS,
loader, toolchain, same-user processes and private storage. It provides
no isolation against a compromised host.
