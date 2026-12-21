# Encrypted transport interoperability lab

Synthetic, local experiments for `engram-encrypted-git/v1-draft.2`, based on
[the proposal](../../docs/proposals/encrypted-transport.md) §§3–6 and 8 and
[the E0 plan](../../docs/proposals/encrypted-transport-implementation-plan.md).
The source revision and document digests are in [vectors.json](vectors.json).
**E0 remains open.** The Python reader runs independently. Separate Go tests
consume its synthetic outputs. No live CLI or remote is involved. Use only generated
test data. Never supply an existing identity, repository or invitation.

## Reproduce the public fixtures

Run from this directory on a disposable POSIX test host with Python 3.9+,
`/usr/bin/git` supporting v3 bundles and both object formats, and a trusted
local libsodium shared library (1.0.21 or later). Python uses only its standard
library, including `ctypes`. Set `SODIUM_LIBRARY` to the verified absolute
library path if needed. No tool is downloaded. The recorded run used Python
3.9.6, Apple Git 2.50.1 and libsodium 1.0.22 on Darwin arm64.

```sh
python3 -B -m unittest -v
python3 -B vectors.py check
python3 -B vectors.py regenerate > regenerated.json
cmp vectors.json regenerated.json
```

`check` regenerates every byte in memory and requires equality with the
checked-in file. `regenerate` reuses only the public signing keys, detached
signatures and original tool attribution. It constructs fresh Git objects
and verifies the signatures against the resulting messages. A different
Git pack encoding may prevent exact reproduction. Never redirect output
over the input. To create a separate independently signed corpus, run
`python3 -B vectors.py fresh > other.json`. Its signatures, dependent IDs
and digests will differ. Neither mode emits a seed, secret identity or ring.
Every signer is generated independently and its secret buffer is cleared
when the experiment ends.

### Reading the fixtures

The committed corpus is **opaque framing**. Actual Ed25519 signatures cover
actual records. The payloads are deliberately invalid as age files. The
private formats are exercised separately with symbolic `test-*` recipients
and in-memory ring tokens. The plaintext sidecars do not prove any
cryptographic relationship to an opaque blob.

| Story | Outer / inner | Actions |
| --- | --- | --- |
| `worked` | SHA-256 / SHA-1 | The nine records of §8. North publishes through I5. South joins as a reader, I6 follows, removal rotates the epoch and I7 follows. |
| `handover` | SHA-1 / SHA-256 | A1/P1/D1, then A → A′ → A″ with two discarded targets, P rotating to epoch 2, D, complete replacement by East and a new custodian at epoch 3, then D by East. |

For the first A in both stories the two exact target lines are in
`target_lines`. They commit to the three-byte blobs `abc` and `xyz`.
SHA-256 over both lines, including both LFs, must equal
`8d1edccc50170f8792ad17a816f498642a8e20ea66e24cbe42ba0829d6cacfc7`.
The native probe also requires age to reject both blobs.

Each story supplies a synthetic binding, public signing keys and an ordered
`frames` array. The fields `record` and `commit` are exact ASCII strings
including their last LF. Decode `signature` and each `payload` value from
lowercase hex. `record_id` is SHA-256 of the concatenated record and raw
signature. `oid` identifies the outer Git commit. Git builds the canonical
trees, and the verifier independently reconstructs them using object headers,
modes, paths and binary object IDs. The per-sequence `expected` array gives
the policy, epoch, revision, pending status, active recipients and inner tip.
P1 is an intermediate step of the P1/D1 pair and cannot be a branch tip.

`synthetic_plaintext` uses one-based sequence numbers. Each data header
includes the separating blank line. Append the hex-decoded bundle. Git
generates I0 through I7 in a fresh bare repository and unbundles the three
ranges into another empty repository. The generator compares **all** object
IDs and raw bytes after each import and checks ancestry. There is no checkout,
network, hook, inherited Git config or accepted ref in the receiving repository.

[negative.json](negative.json) is a portable mutation table against
`worked`. Each row gives the sequence, field, first byte string to replace,
replacement and expected rejection category. `clear` addresses a directory
or a complete data package. Run these cases independently. The unit tests
also sign invalid transitions afresh, including both revoked targets, a
missing rotation, a reader signature and a retired writer. This distinguishes
a state violation from incidental invalidation of an existing signature.

## Cross-check another implementation

For a byte-for-byte round trip, have the other reader decode and re-encode
the chosen story. Retain the supplied detached signatures. Write only the
ordered JSON array in the `frames` representation described above. Run
`python3 -B vectors.py compare worked /absolute/path/to/frames.json`
or choose `handover`. The binding and sidecars come from this lab. An
incoming file cannot provide its own trust anchor. Input is capped at
2 MiB. Duplicate keys, missing or additional fields and mismatches fail.

For independently signed or randomized examples, use the Python functions
from this directory with **synthetic** fixtures.

- `verify.parse_record(raw)` checks the grammar, limits and file manifest.
  `verify.walk(frames, binding)` also checks raw Git objects, both parent
  links, counters, policy targets and every administrator signature. It
  leaves data untrusted.
- `verify.audit(frames, binding, open_policy, open_data, ranges)` takes an
  independent `Binding`, `Frame` objects and exact known synthetic bundle
  bytes in publication order. After the public pass, `open_policy(parsed)`
  supplies a mapping of epoch numbers to derived public recipients, the
  allowed synthetic recipients and a directory opener. Openers receive
  zero-based frame indices. Data is opened only after exactly one current
  writer verifies. The result is a historical test report. Rejections
  use `primitives.Rejected` or its capability subclass `Unavailable`.
- `lifecycle.consume` checks the exact enrollment challenge and response
  with a single-threaded replay set. `lifecycle.Release` models a pinned A,
  independent comparison, exposure before dispatch, uncertain outcomes
  and a distinct incoming verifier receipt. These are local test oracles.
  No public Git timestamp establishes whether a deadline was met.

## Optional native encryption probe

Supply the two independently verified executables by absolute physical path
in a protected directory outside any repository. Only the pinned Darwin
arm64 v1.4.0 pair is supported. A missing, different or unsupported provider
fails explicitly. There is no search, fallback or installation.

```sh
python3 -B native.py --age "$verified_dir/age" --keygen "$verified_dir/age-keygen"
```

The digests match the independent provider experiment at commit
`9c1cbec` (its `internal/encrypted/ageprovider/EXPERIMENT.md` records the
archive verification). This lab checked both local executables against
those pins. It does not repeat the archive signature ceremony.

| Input | SHA-256 |
| --- | --- |
| [age v1.4.0](https://github.com/FiloSottile/age/releases/tag/v1.4.0) | `07af3c9eb6db71ff3a59ab89a08fa7af08bd80bbf4d8295b1c5fe0a61de2dc81` |
| age-keygen v1.4.0 | `950cb06b5860ead929d6723d71e9aa126ff6a70f49ed3c7084a1e416dd78f152` |
| [C2SP age v1, fc7f312](https://github.com/C2SP/C2SP/blob/fc7f312aff098ed080f3dd5a3da4fd820be17a2e/age.md) | `b0a767b91a184c536e8a04002f7bba7521388fee3989f5891e23cc1aaa00232f` |

The probe builds both histories with independent fresh hybrid keys and
randomized encryption. It checks native stanza syntax and counts, hands
authentication to age, derives public recipients from the **opened** latest
ring and compares all recovered directories and packages to the generated
inputs. It checks admission, historical access, revocation, complete custody
change, encrypted possession challenges, unrelated identities, corrupt and
truncated streams, and fresh ciphertext on repeat encryption. Private input
uses pipes. Child processes have an isolated home, no terminal, a cleared
environment and a ten-second timeout. Diagnostics and output on failure
are discarded. Only synthetic ciphertext enters the temporary outer Git
repository. No private identity or decrypted ring is written to a file.

### One native story for another reader

The reader starts `python3 -B native_cross.py --story worked --age "$verified_dir/age" --keygen "$verified_dir/age-keygen"`
from this directory. Use `handover` for the other history. Pass the write
end of a dedicated anonymous pipe as descriptor 3. Close the parent's copy
of the write end after launch. Read exactly 77 ASCII bytes and EOF from
that pipe, with no trailing LF. Keep the identity in memory only. The child
closes this pipe before writing the JSON object to stdout. Drain stdout
before waiting for exit and discard both outputs on failure. Never log
either stream. The reader needs no other identity.

The generator pins the six regular Git blobs in `HEAD:examples/minimal`.
Each inner commit adds a different editorial suffix to the original
`topics/why-files.md` body. The other five files remain byte-identical.
Keys and ciphertexts are fresh for each run. The single JSON story omits
`synthetic_plaintext` and adds the final writer's public `opener` and two
digest maps keyed by one-based sequence strings. `directory_sha256` hashes
the decrypted directories. `data_sha256` hashes the complete decrypted
packages including their header, separator and bundle.

Run `python3 -B test_native_cross.py --age "$verified_dir/age" --keygen "$verified_dir/age-keygen"`
to exercise both stories through a Python subprocess and independently
reopen them from the two streams. This test never prints either stream.

## Cross-checks with the Go readers

The tests run only on synthetic fixtures. The isolated laboratory branch
contains the six Go packages. None is linked into the reference CLI.

| Check | Input and comparison | Boundary |
| --- | --- | --- |
| [Public records and mutations](../../internal/encrypted/bundle/crosscheck_test.go) | 9 + 11 records, exact signed messages, Git IDs, record IDs, detached signatures, policy target and membership changes. All 41 mutations rejected. Python also compares both Go re-encodings. | This pins the opaque corpus and its signing keys. It checks acceptance versus rejection, without demanding the same diagnostic names. |
| [Restrictions on received history](../../internal/encrypted/outergit/crosscheck_test.go) | Six suffix cases against a retained D1. A bad later record cannot erase an authenticated hold. A bad first authorization produces no hold. | In-memory receive callbacks. No persistent host journal. |
| [Native transfer](../../internal/encrypted/bundle/crosscheck_native_darwin_test.go) | New signed and encrypted histories generated by Python. From only the last writer identity and the final ring, Go opens three private directories and three data packages per history. It verifies all cleartext digests, signed contexts, operation IDs, Git closures, managed snapshots and transitions. | Disposable local processes, a trusted test issuer and a fresh private pipe. No host enrollment, network or live publication. |

The opaque corpus has deliberately invalid age payloads and a Git history
that is not a managed store. The Go test maps its symbolic test recipients
to alphanumeric test tokens before private parsing. Native runs use the
original age recipients without translation and the pinned six-file
`examples/minimal` tree. They audit eight inner commits in each object
format, including the first six in one full range and the last two in
separate increments.

Reproduce from the source root. Follow [the point checker build and pin
instructions](../ed25519check/README.md) and [the age experiment](../../internal/encrypted/ageprovider/EXPERIMENT.md)
to set the paths and independently checked digest. The native cross-check
requires Darwin arm64, a trusted Python 3 interpreter at `/usr/bin/python3`,
approved age v1.4.0 executables and the separately built libsodium 1.0.22
helper. Do not copy test identities to disk.

```sh
export ENGRAM_ED25519_LAB_HELPER="${helper:?provide the verified helper path}"
export ENGRAM_ED25519_LAB_SHA256="${approved_sha256:?provide the approved helper digest}"
export ENGRAM_TEST_AGE_DIR="${verified_dir:?provide the verified age directory}"
export ENGRAM_TEST_PYTHON_READER=1
export ENGRAM_TEST_NATIVE_CROSS=1
go test -p 2 -count=1 -tags=ed25519lab -race -v ./internal/encrypted/...
go vet -tags=ed25519lab ./internal/encrypted/...
```

Check that both native stories ran. They require explicit opt-in and are
excluded from ordinary builds. The Go test uses the same restricted set
of prime-subgroup points for A and R as the reference Python experiment.
Only public point bytes enter the external point checker. Go checks the
uncofactored signature equation separately. Both readers use the same
age binary, so these tests establish agreement of the adapters and formats,
without providing an independent implementation of the cipher.

## Interpretation and outstanding E0 gates

- **Ed25519 coverage.** The encoding tests and pure signature tests are
  separate. The latter include [RFC 8032 §7.1](https://www.rfc-editor.org/rfc/rfc8032#section-7.1)
  test 1 and public cases from [ed25519vectors at 30a2d7243a94](https://github.com/FiloSottile/mostly-harmless/blob/30a2d7243a94/ed25519vectors/ed25519vectors.json#L3341-L3348).
  We require `S < L`, use the [libsodium point check](https://doc.libsodium.org/advanced/point-arithmetic)
  on A and R and call pure detached verification. Both points must be
  canonical non-small-order prime-subgroup points. In this subset multiplying
  by 8 is injective, so an accepted equation also satisfies the uncofactored
  equation of [§5.1.7](https://www.rfc-editor.org/rfc/rfc8032#section-5.1.7).
  The filter is stricter than the requested full domain. It also excludes
  [a valid mixed-order case with no residue](https://github.com/FiloSottile/mostly-harmless/blob/30a2d7243a94/ed25519vectors/ed25519vectors.json#L5223-L5230)
  and identity R. This capability gap remains open. Do not treat every
  point rejection as evidence that another reader violates the draft.
- **Limits.** The harness handles at most 128 frames. The native probe caps
  inputs and checked outputs at 2 MiB and uses up to three recipients per
  helper call. The 257-stanza, 256-member, 4,096-epoch and 1 GiB layout
  boundaries have structural tests. There is no native 1 GiB allocation
  test here. The program assumes trusted helper executables and synthetic
  inputs. It cannot guarantee Python memory erasure, path stability,
  host isolation or production resource containment.
- **Independent work remaining.** Reconcile the Ed25519 acceptance domains,
  review the cross-checks, platform and provider capabilities,
  and the F1–F8 adversarial gates. The cross-checks do not establish
  service behavior, durable exposure or retirement journals, trusted time,
  restore protection, independent checkpoints, recovery or migration.
  No result confers live authority or authorizes integration.
