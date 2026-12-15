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

Require a passing test with both update lines and both summaries. The
`budget` lines contain phase names, timings and aggregate counts only.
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
- A one-record import budget fails on the second data range. Cancel a new
  receive after recording its in-progress marker. Reopen protected state,
  check the original observation and absence of new receipts, deny install,
  check empty quarantine, source and outer head. Discard this blocked host.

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
Other experiments shared the host. This run took 468.28 s and the last
sampled self RSS high-water mark was 129.44 MiB.

| Six commits, 29 objects | Median ms | p95 ms | PATH Git calls per sample | Checkout bytes |
| --- | ---: | ---: | ---: | ---: |
| Plain clone and audit | 504 | 512 | 43 | 539,526 |
| Encrypted receive and install | 17,685 | 20,862 | 341 | 538,848 |

| Update | Epoch | Members | Stanzas | Bundle B | Ciphertext B | PACK sent B | Handoff received B |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Before grant | 1 | 2 | 1 | 969 | 3,058 | 3,819 | 579,492 |
| After grant | 2 | 3 | 1 | 970 | 3,059 | 3,782 | 665,951 |

The grant sent four A objects and six P objects with zero new data records
and zero historical bundles. The directory occupied 11,703 bytes and the
ring 6,584 bytes. Policy history verification took 7,174 ms and the
isolated ring probe 42 ms. Rotation also uploaded zero historical bundles.

Section 7 still needs service-level transfer totals, peak scratch and
process-tree resource measurements, independent workload sweeps, replay,
guarded publication, recovery and release-grade distributions and budgets.
This sample provides no release or production approval.
