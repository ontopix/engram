# Scoped encryption rehearsals

For an existing private GitHub repository that still contains plaintext,
see the [offline preparation and cutover checks](stage-github-root/README.md).
The standard `--new-empty` flow remains exclusive to fresh destinations.

## Local smoke test

Use Bash 3.2 or newer on macOS or Linux, Git, Python 3.6+ (standard library)
and a trusted Engram executable with `clone/export --encrypted --root-key`
and private key files (`engram key`, 1.0.0-rc.14 or later).
Set the provider paths and the independently verified helper digest.

```bash
export ENGRAM_AGE_DIR=/absolute/path/to/age-bin
export ENGRAM_ED25519_HELPER=/absolute/path/to/ed25519check
export ENGRAM_ED25519_SHA256='<verified lowercase SHA-256>'
tools/scoped/rehearse.bash /absolute/path/to/engram
ENGRAM_REHEARSE_SHA256=1 tools/scoped/rehearse.bash /absolute/path/to/engram
```

The script creates a private temporary directory, disposable Git author,
four synthetic private key files (one sealed with a password) and a
local directory remote. It passes A's
original public key and first publication pin directly to the other environments. It
uses no network or user store and removes its workspace on exit.

`PASS` requires inherited fingerprints, three explicit trust denials for C
(full clone, root and sibling exports), a verified `notes/` export without
the prefix, and A pulling B's new commit. It also checks a copied key file,
an unauthorized local change, late admission, historical exports across
scope changes, revocation and the decompressed outer Git inventory.
This exercises one host only.

## Checking a host-approved proxy

The normal GitHub transport tests use only loopback sockets. To check a
platform's authorized network route before provisioning any secrets, build
the optional probe separately. Use the second command only with approval
for one public GitHub read from this environment.

```sh
go test -c -tags engram_proxy_probe -o "$scratch/route.test" ./internal/encrypted/githubgit
ENGRAM_HTTPS_PROXY_ENV=HTTPS_PROXY "$scratch/route.test" \
  -test.run '^TestPublicGitHubProxyRoute$' -test.v -engram-public-proxy-read
```

Set the selector to the exact variable name the host provides. The test
uses the encrypted transport's proxy selection and TLS configuration.
It sends one unauthenticated discovery GET for the public `git/git`
repository and checks the service header and advertised HEAD. It never
resolves a token, follows redirects, fetches a pack or sends an update.
The test binary is separate from the CLI. A pass leaves a private
repository trial with a limited credential and real POSTs outstanding.

## Comparing independent observations

These two source-checkout tools exercise continuity of the public
`engram-scoped/v1` history. They run offline. Use a trusted Python 3.9+
interpreter, system Git with `--no-lazy-fetch` and libsodium 1.0.21 or
later at a trusted location. The Ed25519 adapter lives in
`tools/encrypted-transport/primitives.py`. Use a trusted absolute
`SODIUM_LIBRARY` path if libsodium is outside its default locations.

For a disposable rehearsal, use the same provider variables as in the
smoke test. The script provisions a temporary local service. It presents
two different signed children of the same original publication to two
writers and compares their observations. An existing writer must
reject the rollback and the other branch while keeping its waiting
change. The control deliberately uses a copied key file in a separate,
empty user environment: a fresh clone refuses the other branch at the
writer's latest pin, while the common ancestor alone admits it.
(Checkpoint backups, which this rehearsal used to restore a protected
observation, were removed in 1.0.0-rc.14.)

```sh
python3 -I -B tools/scoped/fork_rehearsal.py /absolute/path/to/engram
```

For an existing synthetic pilot, obtain a private bare capture of the
**outer** repository through an approved connection. Use a fresh,
operator-created bare database with one direct branch, its reachable
objects only and no external object stores. The directory must be
physical, owned by the operator and private (0700). Keep the capture
unchanged throughout the audit. Never accept a repository configuration
or executable from a peer. Check the capture with `git fsck --strict`.

Use the exact original destination string and branch. Supply pins retained
independently by the clients after authenticated operations. Copying
the current tip out of the capture cannot establish continuity.

```sh
umask 077
python3 -I -B tools/scoped/checkpoint.py "$private_bare" \
  --remote "$approved_destination" --ref refs/heads/main \
  --pin "$pin_from_a" --pin "$pin_from_b"
```

On success the private JSON reports the head, digest, publication and
object counts, and the publication number of each supplied pin in argument
order. Keep this output separately from Git and the private key files.
Supply `--pin "$head:$digest"` on later comparisons. The digest covers
the exact head record and its signature. An earlier client can legitimately
be behind if the later history includes its point. A missing point or a
different digest requires investigation before another write.

The reader checks raw Git IDs, exact commit and tree bytes, canonical
records, previous authorizations, Ed25519 signatures, framed payload
digests, hybrid age envelope structure and the captured object inventory.
It never opens an identity or decrypts a packet. It cannot verify
recipient possession, equivalence to the private Git tree, unadvertised
server objects or a rollback of all independently kept evidence. First
contact and any recovery still require a separately trusted origin.
This tool has no authority to advance a controller, merge views or
authorize a retry.

## Scale rehearsal

Use the same provider variables as above and Python 3.9 or later.
The harness generates an isolated managed store with a 4,883,735-byte
synthetic attachment, two root writers, a scoped reader and an initially
untrusted fourth key. It uses system Git fast-import in a separate
temporary repository to generate the long linear prefix. All encrypted
operations use the specified CLI and a private local directory remote.
It never connects to GitHub. All identities and copies are disposable.

```sh
python3 -I -B tools/scoped/scale.py /absolute/path/to/engram --commits 28 --extra-files 440
python3 -I -B tools/scoped/scale.py /absolute/path/to/engram --commits 10000 --exercise-writers
python3 -I -B tools/scoped/scale.py /absolute/path/to/engram --commits 70 --churn-files 500
```

The first invocation spreads the same payload size over more files.
All three invocations publish and clone the full history, add one small
increment outside the extra scope, require growth under 64 KiB in the
decoded outer object inventory and compare the resulting tips and bytes.
The measured growth includes record framing and keyring overhead.

The last exercise replaces 500 small root files per generated commit.
Over 34,000 historical objects must fit in a checkout with fewer than
32,768 physical entries. It verifies the complete restored object set,
the local packs, a subsequent publication and restoration of both the
published history and the same work from an earlier pending archive. This
exercises the installation limit independently of the size of one snapshot.
The workload is bounded to 1,000 changing files and 60,000 generated file
versions. Other object, time and transfer budgets still apply.

To exercise an accumulated history larger than a single Git bundle,
use the standalone history rehearsal with the same providers.

```sh
python3 -I -B tools/scoped/history_rehearsal.py /absolute/path/to/engram
python3 -I -B tools/scoped/history_rehearsal.py /absolute/path/to/engram --rounds 6 --size 4096
python3 -I -B tools/scoped/history_rehearsal.py /absolute/path/to/engram --journal
python3 -I -B tools/scoped/history_rehearsal.py /absolute/path/to/engram --offline
python3 -I -B tools/scoped/history_rehearsal.py /absolute/path/to/engram --journal --offline
python3 -I -B tools/scoped/history_rehearsal.py /absolute/path/to/engram --journal --offline --transient
```

The first two exercises add 40 synthetic commits replacing 560 small
files per commit in each round. The journal exercise generates two
days of 1,000 commits each, appending 192 bytes per commit to the
current day's note. It publishes each day as one bundle. These exercises
generate deterministic versions in temporary Git databases and measure
encrypted publication and recovery. Their timings exclude the cost of
agents individually composing and accepting those historical commits.
The fixture uses repetitive data, so its expanded size greatly exceeds
its compressed size. A second writer misses every round, pulls once,
commits a note, backs up the note, publishes it and verifies a no-op sync.
A clean clone and an isolated pending review must agree with the writer
on the entire history. The script checks actual Git objects, index entries,
file bytes and external plaintext probes. It uses only local transport.
Allow several minutes and free space for multiple independent copies.
Reported child RSS is the maximum for one child process, in the host's
native units. It is not the memory footprint of the process tree.

With `--offline`, the sender accumulates all ranges with the transport
disconnected. It must reject ordinary plaintext publication, back up
the entire queue and refuse a single encrypted push above its budget.
The data worker must deliver several contiguous batches, report an
empty queue on repetition and leave the original Git head unchanged.
Restore then checks the exact offline archive with no transport.
The separate `--transient` test changes a shared subtree and restores its
original bytes the next day. It requires the worker to stop before
exposing the intermediate version, preserve the queue and leave the
subtree reader's original view intact.

The writer exercise makes two concurrent local commits against the same
base, races the encrypted pushes and requires exactly one winner. It
reconciles the other writer, replays its disjoint edit and compares both
clones. Next it replaces one root key and removes the large attachment.
The old key must be denied. A fresh clone with the new key must preserve
the historical bytes. The scoped reader checks both the earlier and
current directory. This exercises 10,004 inner commits in five accepted
outer publications. It does not simulate 10,004 network pushes.

## Long publication and recovery tests

Exercise the transport lifetime separately from the inner commit count.
With the trusted provider paths and hashes above, run these offline
checks from the source root. The first is opt-in and builds a temporary
signed fixture in bulk. It changes a random 100 KiB attachment per
publication. A real controller performs a fresh clone, publishes the next
change, synchronizes again, reuses the same key in an empty state
directory and verifies an independent cold clone. Fixture construction time
does not measure throughput. The second keeps one writer offline across
a rollover, checks a nested export, then exercises admission and removal.

```sh
ulimit -c 0
ENGRAM_TEST_PUBLICATIONS=1024 go test -timeout=40m -count=1 -v \
  -run '^TestNativeLongPublications$' ./internal/encrypted/controller
ENGRAM_REHEARSE_WINDOWS=1 ENGRAM_REHEARSE_SHA256=1 bash tools/scoped/rehearse.bash "$ENGRAM"
```

## Short multiwriter load test

Use Python 3.9+, the provider variables above and a trusted CLI binary. Each
agent is one synthetic writer with its own private key file, user state
directory and Git checkout on the same host. All writers use the real CLI. There are no model calls.

Run a two-minute local baseline and repeat with a different build.

```sh
python3 -I -B tools/scoped/load.py "$OLD" --agents 10 --rate 10 --duration 2m --burst 2 --out /tmp/engram-before
python3 -I -B tools/scoped/load.py "$NEW" --agents 10 --rate 10 --duration 2m --burst 2 --out /tmp/engram-after --compare /tmp/engram-before/summary.json
```

For GitHub, explicitly request a **new private repository** in the account
authenticated with `gh`. Supply the verified SSH agent socket in `SSH_AUTH_SOCK`
and meet the [SSH prerequisites](../../internal/encrypted/githubgit/README.md).
The script refuses existing names and leaves the new repository in place.
It uses only synthetic data and one branch. Use a fresh name for each run.

```sh
python3 -I -B tools/scoped/load.py "$OLD" --github OWNER/NEW-REPO --agents 10 --rate 10 --duration 2m --burst 2
```

- `--rate` is the **total** number of changes scheduled per minute, assigned round-robin.
  The example schedules 20 changes, two together every 12 seconds. Use
  `--rate 50` for five changes per minute per agent with ten agents.
  Use `--burst 1` for evenly spaced arrivals or `--burst 10` for ten at once.
- Each change creates one `note@v1` record, runs `add`, `commit --no-sync` and
  `sync --private-key FILE` on the encrypted checkout. The synthetic
  root uses `catalog: none` to keep writes independent. Add `--shared` to also append to one shared note, provoking
  content conflicts. For a quick two-writer test, add
  `--agents 2 --rate 60 --duration 2s --burst 2 --shared`.
- With `--queue`, each writer stores requests in the simulator until it is
  free. It accepts all requests due at the start of its next turn as
  individual commits and calls `sync --drain` once for that
  batch. The CLI's queue begins at local acceptance. The simulator's
  in-memory arrival schedule is separate. A failed worker stops and
  leaves subsequent requests blocked. `since_arrival_seconds` includes
  the time waiting for the writer. `accepted` and `batches` count local
  acceptances and started batches. A batch can finish after the window.
- By default busy agents skip their slot. A failed operation blocks that agent's
  later slots. On sync conflict the harness checks status, reconciles
  pending publication and counts a confirmed result. It retries the same
  commit only when bound without pending work or after confirmed exclusion.
  For a superseded queued transfer with a retry left, the synthetic
  writer explicitly pulls the winning history, rejects any intervening
  changes under `.engram/pubkeys/` and checks the accepted queue before
  retrying. It never creates a replacement note.
  The default is one extra attempt. Use `--retries 0` to disable it.
  A retained replay or uncertain recovery stops that writer.
- The clock starts after seeding and cloning. The trial waits for work
  already in flight at the deadline, then audits a fresh clone using a
  separate identity, `check --history`, `git fsck`, marker bytes and history.
  All keys and checkouts are disposable and removed on exit. Never use
  this harness for a live store.

Exercise the queue with a disconnected destination, restart, concurrent
drains, a pending draft, a temporary key change and an independent audit
using the offline rehearsal. It needs the same pinned providers.

```sh
python3 -I -B tools/scoped/queue_rehearsal.py "$NEW"
python3 -I -B tools/scoped/load.py "$NEW" --agents 2 --rate 10 --duration 2m --burst 2 --queue
```

Exercise recovery of accepted work after deleting a disposable writer's
checkout, encrypted state directory and private key file. The rehearsal
disconnects the local transport during backup and review, checks the exact history of a deleted attachment,
rejects altered archives and key changes, then explicitly accepts two
selected notes and verifies one copy of each from a fresh clone.
The identity backup is a copy of the key file. (The former `--checkpoint`
variant exercised checkpoint backups, removed in 1.0.0-rc.14.)

```sh
python3 -I -B tools/scoped/pending_rehearsal.py "$NEW"
```

Each load test prints the report directory. Use a new directory with `--out` or
let the script choose a temporary one. The `events.jsonl` file records each
scheduled change, agent, relative times and CLI results. The `summary.json`
file records the workload, build, setup, drain, audit and timings. Compare
only matching workloads on the same host and transport. Deltas are new
minus old. Success latency covers the whole change including retries.
Sync latency includes every attempt. Percentiles use nearest rank, so
p95 can be the maximum on small samples.

Measure throughput both inside the window (`ack_per_min`) and including
the drain (`drained_per_min`). A conflict response can occur before a
transfer. A `superseded` recovery proves a competing publication won.
Audit discrepancies are distinct from local work left unpublished.
Exit `0` means every scheduled change was acknowledged and verified.
Exit `2` on a completed run means some changes were skipped or unresolved.
Exit `1` indicates an audit discrepancy or harness failure.

## Interrupted updates

This source-only exercise needs the full Engram source tree. Release
archives include the standalone smoke, queue, scale and load tests above.

Exercise the controller against real local Git upload and receive services
with delayed advertisements and lost replies. Run from the repository root
with the native provider variables above, Go and the pinned modules already
available. A temporary Go build overlay replaces only the SSH launcher with
local Git processes at a single disposable destination. No network or SSH
credentials are used. The default forces six competing children in a single
drain. The extended run forces all sixteen attempts to lose and checks that
the final read keeps the local commit ready without another send.

```sh
python3 -I -B tools/scoped/handoff_rehearsal.py
python3 -I -B tools/scoped/handoff_rehearsal.py --exhaust
```
