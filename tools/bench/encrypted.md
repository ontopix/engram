# Encrypted transport budget sample

Local T experiment for darwin/arm64 with Apple Command Line Tools Git and
the `ed25519lab` tag. Use the same privately staged binaries and independent
pins as the [clone lab](../../internal/encrypted/cloneflow/README.md).
The test checks the point helper pin and both providers verify their
executables. No installation, runtime download or network endpoint is used.

Run from the checkout with `ENGRAM_TEST_AGE_DIR`, `ENGRAM_ED25519_LAB_HELPER`
and `ENGRAM_ED25519_LAB_SHA256` set. Use one native run at a time.

```sh
export GOPROXY=off ENGRAM_TEST_NATIVE_CROSS=1 ENGRAM_TEST_PYTHON_READER=1
go vet -tags=ed25519lab -p 1 ./internal/encrypted/cloneflow
go test -tags=ed25519lab -race -p 1 -count=1 -timeout 45m \
  -run '^TestBudgetEncryptedTransport$' -v ./internal/encrypted/cloneflow
```

Require a passing test with both update lines, both summaries and the
final `budget records=2` result. The `budget` lines contain fixed labels,
timings and aggregate counts only.
Keep the existing plaintext CLI benchmarks separate.

- The locked SHA-1 fixture grows from three to five commits with a
  deterministic 256 KiB binary and a note edit. Publish genesis to a new
  SHA-256 local bare repository. Publish a one-note increment, rotate,
  admit a third member, compare clones and publish a second increment.
  Check the single stanza against the active epoch by decrypting the exact
  journaled bundle. After rotation the old key must fail.
- Rotation and admission use independent authorization and release gates.
  The existing transfer verifier checks the actual PACK object counts.
  The receiver rejects duplicate, hidden or previously installed objects.
  Compare complete object inventories before A, after A and after P.
  Allow only one commit and tree per step plus the exact signed blobs.
  Report growth in raw framed bytes separately from compressed PACK bytes.
- The grant recovers the first two bundles from the existing log. Compare
  three alternating pairs of fresh clones at the same six-commit tip,
  including raw objects, index and attachment bytes outside the timers.
  Plain timing covers local Git clone without local-copy optimization and
  managed history audit. Encrypted timing sums receive and installation
  with recheck, excluding provider setup and invitation. Nearest-rank p95
  is the maximum of three observations. These are smoke measurements.

## Record limit and cancellation

Two independent protected journals for the same reader start at D1 with
no installation. Both see `D2 → A2 → P2 → A3 → P3 → D3` after the rotation,
admission and second update. Only data ranges consume the record budget.

- Privately audit the prefix through P3 under a two-record limit. Match
  the last verified range and operation to D2. Verify the same authenticated
  D3 against that prefix twice. Require `bundle.ErrLimit` and no result
  with two records, then the exact D3 operation and range with three.
  This probe has no journal or installation authority.
- The full receive with three records must accept the identical signed
  history at D3. The two-record receive must import D1 and D2 in quarantine,
  return the generic journal error and release no result or audit trail.
  The forwarding script distinguishes `index-pack` starts with a fixed
  single byte. This count corroborates the separate typed codec check.
- Cancel another receive after its durable in-progress marker, before
  any import. After both failures reopen the journal and require D1, all
  four preventive holds, no new receipt or installation, a blocked install,
  empty quarantine and unchanged source and outer head. Discard this host.

## Reading the counters

The ring probe measures validated key set construction and fresh native
wrapping of the authenticated bytes for the approved roster. It never
publishes the extra ciphertext. The separate history pass verifies policy
and writer history. Review and delivery timings still include their own
mandatory checks. Genesis includes the fixture's interrupted confirmation.

`path_git` counts only PATH-resolved Git starts via a private forwarding
script that records one byte per call. Absolute Git calls (including
localbare) and child processes are excluded. Go allocation deltas are
cumulative work per phase. RSS is the test process high-water mark to date,
excluding children. Disk snapshots sum regular-file lengths in each named
repository. Handoff download counts cover the two local object streams
inside data publication. They exclude other verification and advertisements.

The measured bundle profile caps packages at 2 MiB, objects at 512 KiB,
expanded reads and disk reservation at 32 MiB each, 256 objects, 10,000
reads, 32 commits, 16 records and 45 seconds per codec operation. Shared
fixture setup retains its own synthetic limits. The harness checks a
20-minute elapsed budget and 50,000 counted Git starts at phase boundaries.
These checks do not impose OS quotas.

## Local sample, 2026-12-15

macOS 26.4.1 ARM64, Go 1.26.3 with `-race`, Apple Git 2.50.1, age v1.4.0.
This run took 400.78 s and the last sampled self RSS high-water mark
was 138.34 MiB. The codec comparison took 5,378 ms. The full three-record
control reached D3 in 6,759 ms. The two-record trial took 7,258 ms including
failure checks. Its journal stayed at D1 with four preventive holds and
zero installations, including after the separate cancellation check.

| Six commits, 29 objects | Median ms | p95 ms | PATH Git calls per sample | Checkout bytes |
| --- | ---: | ---: | ---: | ---: |
| Plain clone and audit | 600 | 847 | 43 | 539,569 |
| Encrypted receive and install | 15,305 | 17,530 | 341 | 538,844 |

| Update | Epoch | Members | Stanzas | Bundle B | Ciphertext B | PACK sent B | Handoff received B |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Before grant | 1 | 2 | 1 | 968 | 3,057 | 3,807 | 579,579 |
| After grant | 2 | 3 | 1 | 972 | 3,061 | 3,780 | 666,039 |

The grant sent four A objects and six P objects with zero new data records
and zero historical bundles. The directory occupied 11,703 bytes and the
ring 6,584 bytes. Policy history verification took 4,989 ms and the
isolated ring probe 50 ms. Rotation also uploaded zero historical bundles.

## Integrated repeat, 2026-12-15

The same test passed with the integrated E8 code at `3db0ad7`, Go 1.26.3
and `-race`. Other tests ran concurrently on the same host. The three
pairs below use a fresh synthetic history. Keep each run separate since
load varied. The elapsed time for this run was 370.31 s. Peak self RSS
at the last sample was 132.06 MiB.

| Phase | Pair 1, ms | Pair 2, ms | Pair 3, ms | PATH Git calls per sample |
| --- | ---: | ---: | ---: | ---: |
| Plain clone and audit | 550 | 526 | 535 | 43 |
| Encrypted receive | 7,135 | 6,629 | 5,225 | 85 |
| Installation and recheck | 7,629 | 5,856 | 5,605 | 256 |
| Encrypted total | 14,764 | 12,484 | 10,830 | 341 |

Totals use the original microsecond observations before rounding. The
median was 535 ms for the plaintext comparison and 12,484 ms for the
encrypted path. The admission history check took 4,433 ms and the
isolated keyring probe took 39 ms. Both control changes added four
authorization objects and six policy objects each, with zero data
records and zero history bundles uploaded. Both one-note updates used
one stanza. The failed third import and cancellation retained D1, all
four restrictions and no installation. The control accepted D3.

## Remaining release measurements

Section 7 still needs service-level transfer totals, peak scratch and
process-tree resource measurements, independent workload sweeps, replay,
guarded publication, recovery and release-grade distributions and budgets.
This sample provides no release or production approval.
