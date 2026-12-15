# Scoped encryption in the reference CLI

**Experimental on synthetic data.** The CLI profile is `engram-scoped/v1`.
[The earlier whole-store proposal](proposals/encrypted-transport.md) describes
a separate laboratory protocol. Do not mix their repositories.

## What gets encrypted

A managed checkout holds readable Markdown, assets and Git history. A
second, dedicated repository holds signed publications. It never needs a
checkout of the memory. Authorization comes from the accepted files and
signatures. A grant to push Git objects cannot by itself add a new key.

Consider this store.

```text
.engram/pubkeys/a.pub
.engram/pubkeys/b.pub
README.md
notes/.engram/pubkeys/c.pub
notes/README.md
notes/one.md
notes/more/README.md
sibling/README.md
```

| Files | Effective keys |
| --- | --- |
| Root, sibling and their configuration | A, B |
| All of notes including more and the public declarations there | A, B, C |

Engram looks up the nearest scope for each file. A scope starts at a
directory where the inherited set grows. Content with the same scope
travels together. A change to `notes/one.md` does not create an individual
`one.md.age` object on GitHub.

1. The root keys receive a Git bundle covering the entire accepted
   history on first publication and a verified increment on each advance.
   The bundle contains the original objects, paths, authors and messages.
2. Each additional scope receives a separate encrypted snapshot of its
   own regular files. Deeper scopes with additional keys have their own
   snapshots. Keys inherited from above also open those snapshots. A
   subtree export joins the authorized pieces and removes the requested
   directory prefix. It contains no Git database.
3. Each box gets a fresh hybrid age data identity. Its private key and the
   earlier data keys for the same continuous scope are wrapped together
   for the effective public keys. An admission therefore can unlock old
   ciphertext without changing earlier Git publications. Subtree snapshots
   start when that scope first exists. A removed scope cannot supply an
   export for an arbitrary earlier layout.
4. The signature covers the destination, exact branch, channel, sequence,
   parent Git ID, previous signed record digest, new root list and digest
   of the complete framed payload. A first publication requires an independent
   public key and commit pin for new readers. Every successor must be signed
   by a member of the previous root, including a change that removes its
   own signer. Full readers compare the declared root with the reconstructed
   accepted tree at every step.

A and B can clone, edit and publish the full store. C can export `notes`
and its descendants. C cannot clone the complete history or publish a
partial checkout. Anyone controlling a root private key can change the
membership. A writer can deliberately copy sensitive text into a shared
file. Review descriptions, maps, references and attachments before adding
a key. Previously downloaded plaintext and keys cannot be recalled.
For the byte layout, see the [wire notes](../internal/encrypted/controller/README.md).

## Before running a trial

Use one environment per identity. Keep the environment home, provider
directory, exchange files and clone parent outside Git in directories
owned by the caller with mode `0700`. Use physical absolute paths with no
symlink components. On macOS resolve `/tmp` to `/private/tmp`. Keep the
unlock key outside the environment home, shell arguments and Git. The
private state and backup are authenticated ciphertext. Local checkouts,
exports and temporary reconstruction files contain plaintext.

Use the system Git in `/usr/bin` and a trusted private temporary directory.
Linux requires a recent Git with `--no-lazy-fetch`, local filesystem birth
times, `/proc/self/fd` and executable file descriptors. Provision the
[verified native age pair](../internal/encrypted/ageprovider/EXPERIMENT.md)
and [standalone Ed25519 helper](../tools/ed25519check/README.md). Their
directories must be private and executables must have mode `0500`. Check
the helper digest through a separate trusted channel. Run the trial with
generated data first.

```sh
umask 077
ulimit -c 0
export PATH=/usr/bin:/bin:/usr/sbin:/sbin
export ENGRAM_AGE_DIR="$private/age"
export ENGRAM_ED25519_HELPER="$private/ed25519check"
export ENGRAM_ED25519_SHA256="$approved_helper_digest"
tools/scoped/rehearse.sh "$absolute_engram_binary"
```

The [rehearsal](../tools/scoped/README.md) creates and removes a disposable
workspace. It exercises local Git services. It never contacts GitHub.
The [two-host pilot](../tools/scoped/github-pilot.md) requires its own
authorized, empty remote and two independently provisioned environments.

## Example with a dedicated store

Use a fresh, private managed checkout without remotes or other worktrees.
Choose separate absolute paths for `exchange`, `home_a`, `home_b`, `home_c`
and `clone_parent`. Create the homes and exchange directory with mode
`0700`. Each environment supplies its own independent 32 random byte
unlock key. In these examples `unlock_a`, `unlock_b` and `unlock_c` are
paths to disposable test inputs. Each command reads exactly 32 raw bytes
followed by EOF. Use a protected secret source for unattended use.

```sh
engram encrypted identity --home "$home_a" --out "$exchange/a.pub" <"$unlock_a"
engram encrypted identity --home "$home_b" --out "$exchange/b.pub" <"$unlock_b"
engram encrypted identity --home "$home_c" --out "$exchange/c.pub" <"$unlock_c"
```

Exchange only the public files over a channel where you can confirm
their fingerprints. An existing root member places the reviewed files in
the store, checks the effective set and accepts the proposed changes.
Check the entire index before committing. Use a store with `notes/`
already present and with its own map.

```sh
mkdir -p "$store/.engram/pubkeys" "$store/notes/.engram/pubkeys"
cp "$exchange/a.pub" "$exchange/b.pub" "$store/.engram/pubkeys/"
cp "$exchange/c.pub" "$store/notes/.engram/pubkeys/"
engram -s "$store" encrypted keys --path notes
engram -s "$store" add .engram/pubkeys/a.pub .engram/pubkeys/b.pub notes/.engram/pubkeys/c.pub
engram -s "$store" status
engram -s "$store" commit --key-home "$home_a" --no-sync \
  -m 'Share notes with environment C' <"$unlock_a"
```

For a local test set `remote` to an existing empty physical `0700`
directory reserved for the encrypted transport. For a separately approved
GitHub pilot use exactly `git@github.com:OWNER/REPO.git` for a new empty
dedicated repository. See the [SSH and server prerequisites](../internal/encrypted/githubgit/README.md).
The first writer explicitly attests to the new destination with
`--new-empty`. Never select an existing plaintext repository. Keep the
source under exclusive custody until initialization completes.

```sh
engram -s "$store" encrypted push --home "$home_a" \
  --remote "$remote" --ref refs/heads/main --new-empty <"$unlock_a"
```

Send B and C the exact outer commit ID printed as `pin` and A's **original**
public file independently of the remote. Supply the authenticated copy
as `--root-key` in a private exchange directory. When omitted on first use
the local identity itself is the expected first signer. Each home binds
one remote and branch. Use a fresh destination below a private parent.

```sh
engram encrypted clone --home "$home_b" --remote "$remote" --ref refs/heads/main \
  --pin "$pin" --root-key "$exchange/a.pub" --to "$clone_parent/b" \
  --name "Test B" --email "b@example.test" <"$unlock_b"
engram encrypted export --home "$home_c" --remote "$remote" --ref refs/heads/main \
  --pin "$pin" --root-key "$exchange/a.pub" --path notes \
  --to "$clone_parent/notes-copy" <"$unlock_c"
```

Omitting both author flags installs a checkout for reading. A root member
with a provisioned writer makes ordinary managed local commits. Every
encrypted operation is explicit.

```sh
engram encrypted pull --home "$home_a" <"$unlock_a"
engram encrypted sync --home "$home_b" <"$unlock_b"
engram encrypted status --home "$home_b" <"$unlock_b"
```

To add or remove a pair, edit the corresponding `.pub` declaration and
commit the edit with `--key-home` as shown above. The operator unlocks
the initial root independently. Later changes require an identity in the
accepted root. An authorized hook cannot change the approved declaration
bytes. Ordinary edits use the usual local commit without any unlock key.
Review the effective set at the directory and its
ancestors. A child cannot remove an inherited key. Publish with
`engram encrypted push --home "$home_a" <"$unlock_a"`. A fresh publication
uses new data keys. A removed key retains access to any earlier publication
for which it received material. An old agent may have an in-flight packet
for the earlier set. Coordinate writers before removing a key.

## Recovery and limits

- `encrypted public` writes the same public bytes again. `encrypted backup`
  exports the authenticated private identity. `encrypted restore` requires
  that backup, its original unlock key and a new private home. Verify
  the returned fingerprint independently. A backup does not restore a
  checkout, a pending write or the latest trusted checkpoint.
- After an uncertain transfer, keep the same home. `encrypted status`
  reports the outstanding operation. `encrypted recover` checks inclusion
  of the original signed commit or a competing child on the same conditional
  branch. An unchanged parent leaves the attempt pending. Never blindly
  repeat the transfer. Reconciliation assumes a single service view.
- A failed installation with a protected receipt requires a matching
  installed checkout. Recovery checks the reader receipt, original writer
  identity, prepared configuration and physical marker phase by phase.
  Keep private staging and any existing destination intact for review.
  The command never overwrites an existing destination.
- In a retained conflict `encrypted status` reports `replay`. Review
  and stage the exact resolution. Then use `encrypted pull --continue`
  or `encrypted pull --abort` with the same home and unlock input.
  Both actions are local. A divergent local commit that changes keys
  stops before replay. Preserve that checkout and reapply the reviewed
  change against the updated base with fresh authorization.
- A snapshot containing only descendant declarations can be inspected.
  Such a declaration cannot authorize itself at the root. Start the
  trial with the root key in the first accepted set of declarations.
- The outer repository reveals traffic, sizes, publication count, root
  signing keys, fingerprints and number of age stanzas. The profile does
  not promise anonymity, protection from other processes with access to
  the same plaintext, global freshness, or detection of a coherent rollback
  of both the host and service. Maintain independent trusted checkpoints.
- The current implementation bounds a line to 512 publications, 4,096
  outer objects and 96 MiB of framed content. There are at most 256 scopes
  per publication, 256 identities per effective set, 2 MiB per encrypted
  keyring and 64 MiB per data box.
- The inner audit allows 16 MiB per object and 128 MiB of expanded
  history, including repeated reads of unchanged attachments across
  commits. An unchanged 5 MiB attachment alone costs 130 MiB across 26
  snapshots. Even a small increment can therefore exceed the limit.
  Additional directory scopes also send their full projected files with
  each publication. Measure both costs on an isolated copy before a trial.
  Test a fresh clone and one more publication with the projected workload.
  A successful initial push alone does not establish capacity for ongoing use.
- The local CLI vetoes ordinary publication of marked and keyed histories.
  Direct Git, other tools and older clients do not enforce this veto. Keep
  plaintext checkouts isolated from general Git publishing credentials.
- No production approval is implied. A live GitHub trial across two
  independently controlled machines, actual host recovery, larger histories
  and independent review remain release work.
