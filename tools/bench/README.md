# Local Engram benchmarks

Run from the checkout with Python 3.9+ (standard library), a supported Git with
Trace2, and an executable temporary directory on macOS or Linux. Supply trusted
CLI binaries. Each run uses a private home, synthetic stores and local
`file://` remotes. Only results survive. Use a new output directory each time.

```sh
python3 -B -m unittest discover -s tools/bench
out=$(mktemp -d)
python3 -B tools/bench/bench.py --output "$out/pair" /path/to/baseline /path/to/candidate
```

With two binaries the order alternates each round. Add `--smoke` for one
short round plus profiling, or omit the second binary to save a single run.
Use the same fixtures and machine when comparing a saved baseline to a new run.

```sh
python3 -B tools/bench/bench.py --output "$out/new" /path/to/candidate
python3 -B tools/bench/report.py /path/to/saved-baseline "$out/new"
```

For reproducible builds, run the following in each clean source checkout
with the same Go toolchain and a distinct output path.

```sh
go build -trimpath -buildvcs=false \
  -ldflags "-X github.com/ontopix/engram/internal/version.BuildRevision=$(git rev-parse HEAD)" \
  -o "$out/engram" ./cmd/engram
```

## Reading the results

- Five timed samples per case by default. Each includes CLI startup. Fixture
  preparation, cloning, verification and JSON decoding are outside the timer.
  `environment.json` identifies fixtures, binary hashes and version responses.
  `samples.jsonl` contains raw times, replies, trees, RSS and a separate Git
  profile. `summary.json` includes medians and the first difference per case.
  A nonzero exit indicates a failed invariant, incomplete run or difference.
- `accepted` and `history` run `check` on 10 notes across 1, 10 and 30 commits
  and 50 notes in one commit. One note changes per revision. Asset histories
  also carry an unchanged 1 MiB binary. RSS comes from `wait4` per invocation.
  Multi-command cases use the largest peak and the sum of times per sample.
- `local` runs `new`, `add` and `commit --no-sync` on a fresh 10-note,
  30-commit clone. Copies of that state run explicit `sync origin main` with
  no divergence, a compatible peer commit (`replay`), or a peer push just
  before the first conditional push (`race`). Race times include the Git
  wrapper, peer push and retry backoff. `local+*` adds the paired write.
- Separate probes time divergent `pull` (integration including replay),
  `push` (audit and publication), a full final history check, and a 200 ms
  operation lock timeout including discovery. These cannot isolate internal
  `sync` phases. The extra profile counts top-level Git processes and sums
  Trace2 lifetimes by command, including idle time for persistent readers.
- The report compares local and remote trees and full parsed replies across
  samples, profiles and binaries. Only observed, clock-dependent acceptance
  and replay commit IDs are replaced by roles. Inspect any contract changes,
  including `null` versus `[]`. Compare runs under similar load.
