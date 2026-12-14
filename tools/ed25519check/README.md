# Standalone Ed25519 public key experiment

Synthetic E0 tests on macOS only. The optional `ed25519lab` Go build tag
exposes `wire.SodiumLabValidator(ctx, absolutePath, sha256Pin, timeout)`.
Default builds exclude the adapter. The CLI has no integration. Build
`check.c` separately. No Go package links to libsodium.

## What this checks

The helper takes exactly 32 raw bytes of public key A followed by EOF on
stdin. It accepts no arguments. A successful process returns a single ASCII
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

Main subgroup membership is an **additional local restriction** on A.
The negative test uses the upstream
[`not_main_subgroup_p` vector](https://github.com/jedisct1/libsodium/blob/1.0.22-RELEASE/test/default/core_ed25519.c#L14-L17).
An implementation of draft.2 could admit a canonical point of mixed order
that this helper rejects. Interoperability requires independent agreement
on the stronger public key rule or a reviewed validator matching the draft
exactly. E0 remains open. This experiment changes no wire bytes.

Go's `crypto/ed25519.Verify` still checks the exact record and signature,
including R and S, using the equation without cofactor multiplication.
The helper never receives a signature, message, private key or directory.
The experiment includes [RFC 8032 §7.1](https://www.rfc-editor.org/rfc/rfc8032#section-7.1)
tests 1 and 2, fresh unsigned public keys, invalid encodings, a signed
A1/P1/D1 chain with dummy payloads, and failure cases for the provider.
These checks do not establish ciphertext validity or authorization to deploy.

## Build and reproduce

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
lab="$(mktemp -d /private/tmp/engram-ed25519check.XXXXXXXX)"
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
digest. Supply that independent 64-hex digest in `approved_sha256` for the
next commands. Never refresh the pin from a candidate at validation time.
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

The adapter requires an owner-only `0700` directory directly beneath
`/private/tmp` and an owned regular `0500` executable up to 1 MiB. On every
call it checks the pin and native image, then executes a fresh private copy
of those verified bytes by absolute path with an empty environment and
working directory `/`. This avoids reopening the source path for execution.
No PATH lookup, agent-provided trust root or fallback is available.

Bind the validator's context to the audit. Each key gets a separate process
and a positive timeout of at most five seconds. Local filesystem calls are
synchronous. The timeout cancels the child and blocks acceptance after
expiry. It cannot interrupt a stalled kernel filesystem call. This lab
trusts the local OS, loader, toolchain, same-user processes and private
temporary storage. It provides no isolation against a compromised host.
Process startup and copying per key have not been qualified for deployment.
