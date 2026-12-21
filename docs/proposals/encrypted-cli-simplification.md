# Simpler custody, one command set and local configuration

| | |
| --- | --- |
| Status | Accepted; implemented in 1.0.0-rc.14 with the deviations in §14 |
| Revision | 2026-12-21 |
| Baseline | Engram 1.0.0-rc.13 (`feat/encrypted-product`, 27820a4) |
| Target | Engram 1.0.0-rc.14 |
| Wire profile | `engram-scoped/v1`, **unchanged** |
| Related | [Scoped encryption guide](../scoped-encryption.md), [CLI §10.5](../cli/README.md#105-encrypted-transport-experimental), [encrypted transport proposal](encrypted-transport.md) |

## 0. Summary

rc.13 makes the operator manage an *encrypted home*: a private directory
that holds the identity, a sealed trust checkpoint and the temporary
workspaces.
It also requires a 32-byte raw unlock key on standard input and adds a
parallel `engram encrypted` command set. This proposal keeps the
cryptography, the scopes, the wire format and the trust model. It changes
how the operator holds the key and which commands they run.

1. **The private key is a file.** `--private-key FILE` replaces `--home DIR`.
   That file is the only thing outside the memory that the operator keeps.
2. **The private key file can be encrypted, but does not have to be.** A
   password can be given through the CLI (an environment variable name or a
   file) or typed at a prompt. Without a password the file is plaintext.
3. **One set of commands.** `engram sync`, `pull`, `push`, `clone`, `status`,
   `commit` and `doctor` work the same way with or without encryption. The
   encrypted mode is selected by the state of the checkout and by
   `--encrypted`, `--private-key` and the password options.
4. **No workspace in a user directory.** Temporary files go to one private
   per-operation directory under the system temporary root. Engram removes
   that directory when the operation ends and sweeps leftovers from dead
   processes.
5. **No trusted state outside the memory.** The sealed checkpoint goes
   away. A full clone gets its trust anchor, rollback detection and
   reconciliation from its own accepted history and from the remote. Only a
   plain destination record and a disposable cache stay in the clone.
6. **A simpler local configuration.** `~/.config/engram/` holds a
   hand-editable `config.yaml` with preferences that grant no authority,
   and one command-written `trust.json` with the authorizations of every
   clone (hook trust, synchronization grants, default key). This replaces
   `hook-trust-v1.json`, `sync-grants-v1.json` and the proposed
   `encryption-v1.json`.

Publications made by rc.13 and rc.14 are byte-compatible. Only local custody,
local configuration and the CLI change.

## 1. Motivation

| Problem in rc.13 | Effect |
| --- | --- |
| `--home` bundles three things: the identity, a sealed trust checkpoint and the scratch space | The operator must create, protect, back up and never copy a directory whose layout they should not need to know |
| The secret is a 32-byte binary value on stdin, distinct from the private key | Two secrets: the encrypted identity file and the unlock bytes. Binary input fits badly in secret managers (base64 + decode) and in prompts |
| Encryption of the identity is mandatory | No way to use an already protected environment (a secret manager, a dedicated VM) without inventing an unlock key |
| `engram encrypted push/pull/sync/status/recover` duplicates `push/pull/sync/status/doctor` | Two mental models, two sets of docs. Scripts and skills must know which store uses which transport |
| Temporary entries (`quarantine-*`, `engram-outer-*`, `.securestate+*`, `identity/.pending`) appear inside the home | They show up in backups of the home. Leftovers after a crash may contain plaintext and must be cleaned by hand |
| Local configuration is one file per concern, never pruned, with no place for preferences (§7.1) | Encryption would add a third registry. Deleted clones leave authorizations behind |

## 2. Goals and non-goals

Goals:

- One secret artefact under the operator's control: the private key file.
- Optional protection of that file with a password, and a password supply
  that also works in unattended runs and never blocks an agent.
- The same verbs and output contract for plaintext and encrypted stores.
- No temporary data in operator-chosen directories, and automatic cleanup.
- One place for preferences and one for authorizations, with a rule that
  preferences never grant authority.

Non-goals:

- No change to `engram-scoped/v1`: records, signatures, boxes, rings,
  chapters and limits stay as they are.
- No change to the guarantees for writers. The independent `--pin` and
  `--root-key` at first contact, root-signed membership changes and
  rollback detection all remain. Rollback detection now comes from the
  accepted history instead of a separate checkpoint (§4).
- No change to the declaration format (`.engram/pubkeys/<name>.pub`) or to
  scope resolution.
- No new production claim. The profile stays experimental.

## 3. The private key file

### 3.1 Contents

A private key holds the two private components that rc.13 already stores
inside `identity/identity`: the hybrid age identity (ML-KEM-768 + X25519)
and the Ed25519 signing seed. The public declaration is derived from it, as
today.

**Plaintext form.** One ASCII line with a final LF, mode `0600`:

```text
engram-privkey-v1 <AGE-SECRET-KEY-PQ-1…> <64 lowercase hex digits: Ed25519 seed>
```

**Password-protected form.** Three ASCII lines, mode `0600`:

```text
engram-privkey-v1-sealed
pbkdf2-sha256 <iterations> <salt, base64>
<base64 of nonce || AES-256-GCM(plaintext form) || tag>
```

- Key derivation uses PBKDF2-HMAC-SHA256 from the Go standard library with
  600 000 iterations and a 16-byte random salt by default (decision D2).
  The parameters stay in the file so they can be raised later; a file with
  fewer than 100 000 or more than 10 000 000 iterations is refused.
- The AEAD additional data is the first two lines, so the header cannot be
  swapped.
- The decrypted content must be a valid plaintext form, otherwise the
  result is a `trust` error.

Both forms keep the rc.13 rule that signing and encryption keys are
independent: neither key is derived from the other or from the password.

### 3.2 Supplying the password

Engram looks for a password only when the file is in the sealed form. It
uses the first source that is present:

| Order | Source | Use |
| --- | --- | --- |
| 1 | `--private-key-password-env NAME` | The **name** of an environment variable that holds the password. Same pattern as `ENGRAM_HTTPS_TOKEN_ENV`. Works with `opx` and `op run`: `MEMORY_KEY_PASSWORD=op://Vault/Item/password` in `.env.op` |
| 2 | `--private-key-password-file FILE` | A file of mode `0600` holding the password (final LF stripped). `-` reads standard input |
| 3 | `ENGRAM_PRIVATE_KEY_PASSWORD_ENV` | Default for option 1, so scripts do not repeat it |
| 4 | Interactive prompt | Read from `/dev/tty` without echo, only when a terminal is available and `--no-input` is absent |
| — | None of the above | The command fails at once with `trust` (exit 2) and a message naming the options. It never waits for input without a terminal, so agent runs fail fast |

A literal `--private-key-password VALUE` is deliberately left out of the
table. A value in argv is visible in `ps`, shell history and agent
transcripts. Decision D1 records whether to offer it anyway.

The variable name follows the token-name rule from CLI §2.2:
`[A-Z_][A-Z0-9_]{0,127}`, with names starting with `ENGRAM_` or `GIT_` and
the name `LC_ALL` reserved. Engram removes the variable from the
environment of every child process it starts (git, ssh, age).

### 3.3 Checks on the key file

These checks are closer to what `ssh` does than to the rc.13 home checks:

- The file is a regular file owned by the effective user, with no group or
  other permission bits (`0600` or `0400`), and has one link.
- It cannot sit inside the selected store or inside any Git worktree or
  repository. Engram rejects it so that the key cannot be added to a commit
  by mistake. This also applies when `~/.config` is a dotfiles repository
  (§7.7).
- Symlinks in the path are resolved and the result must pass the same
  checks. The rc.13 ancestor-by-ancestor walk is not required here: once
  the file is opened, it is read whole and authenticated (sealed form) or
  parsed strictly (plaintext form).
- A plaintext key on a path that Engram can tell is backed up or synced
  (for example iCloud Drive) produces a warning, not an error.

### 3.4 Key commands

`engram key` covers the identity lifecycle. It replaces
`encrypted identity`, `public`, `keys` and the identity forms of
`backup` and `restore`.

```text
engram key new --out FILE [--pub FILE] [--password-env NAME|--password-file FILE|--no-password]
engram key public --private-key FILE [--out FILE]
engram key password --private-key FILE [--password-env NAME|--password-file FILE|--no-password]
engram key list [--path DIRECTORY]
engram key import --home DIR --out FILE [password options]
```

- `key new` creates a key pair. With a terminal and no option it asks for
  the password twice. Without a terminal it requires `--password-env`,
  `--password-file` or an explicit `--no-password`, so that a plaintext key
  is never written by accident. It writes `FILE` with exclusive creation
  and mode `0600`, staged as `.FILE.engram-XXXXXX` in the same directory.
- `key password` adds, changes or removes the password. It re-seals the file
  in place through the same atomic replace.
- `key list` is the former `encrypted keys`. It reads public declarations
  only.
- `key import` is the one-time migration from an rc.13 home (§10).

Backing up the identity becomes copying the key file. A sealed file can be
copied anywhere: it is useless without the password.

## 4. No trusted state outside the memory

rc.13 keeps a sealed checkpoint (`scoped-v1.state`) in the home. rc.14 drops
it. In a full clone the accepted inner history already records everything
the clone has integrated, and that history is the memory itself. The private
key file is then the only thing the operator keeps outside the memory.

### 4.1 Where each part of the checkpoint comes from

| rc.13 checkpoint member | rc.14 source |
| --- | --- |
| Original root signer and pin (the trust anchor) | `--pin` and `--root-key` at first contact (`clone`, `export`, or enrolment with `push --new-empty`). After that, the signers with authority are the root declarations in the accepted tree, as every successor record is already checked against them |
| Last verified outer commit and record digest (rollback and fork detection) | The accepted inner history. A remote whose verified chain does not contain the clone's accepted head is behind or forked, and the command fails with `conflict`. Keys used for encryption always come from the accepted tree, never from the remote, so a remote that is behind cannot widen the set of readers |
| Publication in flight | The conditional ref update on the exact parent. After an interruption, the next command reads the remote. If the clone's commits are in the verified chain, the publication landed. If not, it publishes again under the same condition, so at most one of the two attempts can land |
| Clone installation or replay in progress | The existing `.git/engram/replay/` and `recovery/` journals and the destination staging sibling of `clone` |
| Verified prefix and queue base | Recomputed from the remote chain and the accepted history. Kept in the cache of §4.2 for speed only |

### 4.2 What remains in the clone

```text
<git-dir>/engram/encrypted/
├── destination        remote URL and ref of the outer repository (plain JSON)
└── cache/             verified correspondences between outer and inner commits
```

- `destination` is written at enrolment and by `clone`. It holds no secret
  and grants nothing: every record is signed over the destination hash and
  checked against the accepted history. If it is missing, encrypted
  commands ask for `--remote` and `--ref` again.
- `cache/` records outer commit IDs, their record digests and the inner
  commit each one corresponds to, for publications already verified. It
  only saves time. It can be deleted at any moment, and a missing or
  inconsistent cache triggers a full verification from the genesis, which
  needs the original `--pin` and `--root-key`. The cache has the same trust
  level as the local repository it sits in: whoever can rewrite it can also
  rewrite the plaintext history.
- Neither file is sealed, and there is no key derived from the private key.
- `engram status --encrypted` reports the current `pin` (the verified
  outer tip) so that the operator can record it elsewhere.

### 4.3 Subtree readers

A reader that only runs `export` has no inner history of its own, so it has
no memory of what it saw before. It stays stateless:

- `--pin` is required on every `export`. Engram refuses a remote whose chain
  does not extend that pin.
- The result reports the new pin. A reader that wants rollback detection
  passes the last pin it saw as the next `--pin`. Where it stores that value
  is up to the reader's own tooling.
- A reader that passes an old pin accepts that it cannot tell a stale view
  from a current one. Since it only reads, the risk is lower than for a
  writer.

### 4.4 Review reservation

rc.13 kept its checkpoint *"separate from both Git repositories"* on
purpose ([encrypted transport §7.1](encrypted-transport.md)). The only case
found that this section does not cover is a coordinated attack: an
adversary rewrites the clone's plaintext refs and the remote serves an older
chain at the same time. An adversary who can rewrite the plaintext
repository can already read the whole memory, so this proposal accepts that
case. A reviewer familiar with the rc.13 threat model must confirm, before
implementation, that no other case relies on the checkpoint (decision D11).

## 5. One command set

### 5.1 How the mode is chosen

The **checkout** decides whether a network command uses encryption. The
flags only supply the identity or make the expectation explicit. Engram
never falls back from encrypted to plaintext.

| Checkout | Flags | Result |
| --- | --- | --- |
| Plain: no declarations, no encrypted marker | none | Plain transport, unchanged from rc.12 |
| Plain | `--private-key` or `--encrypted` on `pull`/`sync` | `usage`: the checkout is not bound to an encrypted destination. Enrol with `push --encrypted --new-empty` |
| Keyed (accepted declarations), not yet published | none | `trust`: plaintext publication of a keyed history is refused (the rc.13 veto). The message names `--private-key` |
| Keyed, not yet published | `push --encrypted --new-empty --remote URL --ref REF --private-key K` | First encrypted publication. Creates the marker and the destination record |
| Marked (`engram-encrypted-v1`) | none, no default key | `trust` (exit 2): this checkout uses encryption, give `--private-key` |
| Marked | `--private-key K`, or a default key (§5.3) | Encrypted transport |
| Any | `--encrypted` | Asserts encrypted mode. The command fails if it would run in plain mode. For scripts that must never send plaintext |

### 5.2 Common options

| Option | Meaning |
| --- | --- |
| `--private-key FILE` | Identity for this invocation. Implies encrypted mode |
| `--private-key-password-env NAME` | See §3.2 |
| `--private-key-password-file FILE` | See §3.2 |
| `--encrypted` | Assertion; see §5.1 |
| `--no-input` | Never prompt. Also implied when there is no terminal |

Environment defaults: `ENGRAM_PRIVATE_KEY` for `--private-key` and
`ENGRAM_PRIVATE_KEY_PASSWORD_ENV` for the password variable name.

### 5.3 Default key

So that `engram sync` and `engram commit --sync` really are the same command
on an encrypted clone, a key can be configured at two levels:

```text
engram config encryption set --private-key FILE [--password-env NAME]   # this clone
engram config encryption show
engram config encryption unset
```

- **Per clone:** the command above writes the `encryption` member of the
  clone's entry in `trust.json` (§7.5). Choosing which key signs for a clone
  is an authorization, so it is written only by this command.
- **For the user:** `encryption.private-key` and `encryption.password-env`
  in `config.yaml` (§7.4) apply to every marked clone without a per-clone
  setting.
- Both levels store the **path** of the key and the **name** of the
  password variable. They never store the key or the password.
- Explicit flags override it.
- An rc.11 synchronization grant on a marked clone then runs encrypted
  sync after `commit`, under the same rules as plaintext sync. It still
  needs the password source to be available in that invocation.

### 5.4 Mapping from rc.13

| rc.13 | rc.14 |
| --- | --- |
| `engram encrypted identity --home H --out P` | `engram key new --out K --pub P` |
| `engram encrypted public --home H --out P` | `engram key public --private-key K --out P` |
| `engram encrypted keys --store S --path D` | `engram -s S key list --path D` |
| `engram encrypted push --home H --store S --remote R --ref F --new-empty` | `engram -s S push --encrypted --private-key K --remote R --ref F --new-empty` |
| `engram encrypted push --home H` | `engram push --private-key K` |
| `engram encrypted pull --home H [--continue\|--abort]` | `engram pull --private-key K [--continue\|--abort]` |
| `engram encrypted sync --home H [--drain\|--watch D]` | `engram sync --private-key K [--drain\|--watch D]` |
| `engram encrypted clone --home H --remote R --ref F --pin P --root-key A --to T` | `engram clone --encrypted R T --ref F --pin P --root-key A --private-key K` |
| `engram encrypted export … --path D [--revision O]` | `engram export --encrypted R T --ref F --pin P --root-key A --private-key K --path D [--revision O]` |
| `engram encrypted status --home H [--queue]` | `engram status --private-key K [--queue]`: adds an `encryption` object to the usual result |
| `engram encrypted recover --home H` | `engram doctor --recover --private-key K` |
| `engram encrypted backup --home H --out F` | Copy the key file |
| `engram encrypted backup --checkpoint` / `restore --checkpoint` | Removed; see §8 and decision D4 |
| `engram encrypted backup --pending` / `restore --pending` | `engram backup --pending --private-key K --out F` / `engram restore --pending --in F --to T --private-key K` |
| `engram init --key-home H` / `commit --key-home H` | `engram init --private-key K` / `commit --private-key K` |

Positional arguments follow the plaintext commands. Options that apply only
to encrypted mode (`--pin`, `--root-key`, `--new-empty`, `--drain`,
`--watch`, `--queue`) produce a `usage` error in plain mode.

After the first contact every encrypted invocation reads the remote and ref
from the clone's destination record (§4.2). `--remote` and `--ref` are
needed only at enrolment, clone and export.

### 5.5 Results

- JSON command names become the plaintext ones (`sync`, `pull`, `clone`…).
- Encrypted results add `"transport": "encrypted"` and an `encryption`
  object carrying the metadata that `encrypted.*` returns today (pin, queue,
  batches, state).
- Plaintext results gain `"transport": "plain"`.
- Error categories and exit codes are unchanged. `capability` keeps naming
  the failing stage, with the new stage `private key` replacing
  `encrypted home`.

### 5.6 Examples

```sh
# Once per person or machine
engram key new --out ~/.config/engram/keys/albert.key --pub albert.pub

# Enrol a store that already accepted its declarations
engram push --encrypted --private-key ~/.config/engram/keys/albert.key \
  --remote git@github.com:OWNER/REPO.git --ref refs/heads/main --new-empty

# Another member
engram clone --encrypted git@github.com:OWNER/REPO.git ~/memory \
  --ref refs/heads/main --pin "$pin" --root-key albert.pub \
  --private-key ~/.config/engram/keys/bea.key

# Day to day, once a default key is configured
engram config encryption set --private-key ~/.config/engram/keys/bea.key \
  --password-env MEMORY_KEY_PASSWORD
opx engram sync
```

## 6. Temporary files

### 6.1 Are they all needed?

| rc.13 entry | Needed? | rc.14 |
| --- | --- | --- |
| `quarantine-*/` in the home | Yes, as a workspace: outer Git databases, quarantined bundles, mapped history. It may hold plaintext | Moves to the operation workspace (§6.2) |
| `quarantine-*/engram-outer-*` | Yes: Git needs a real repository directory to receive and verify packs | Inside the operation workspace |
| `engram-ssh-*` (SSH control socket) | Yes, for one connection per command | Inside the operation workspace |
| `page-*`, `objects-*` | Yes for large histories. They are already unlinked right after creation, so they are visible only for an instant and disappear when the process dies | Inside the operation workspace. Linux uses `O_TMPFILE`, so they never have a name |
| `.securestate+*` | Only for the sealed checkpoint | Disappears with it. The destination record and the cache (§4.2) use the same-directory staging of every atomic write (`.NAME.engram-XXXXXX`), because a rename across filesystems is not atomic |
| `identity/.pending` | Only because the identity is written into a directory | Disappears. `key new` and `key password` stage `.FILE.engram-XXXXXX` beside the key for the duration of one write |
| `.engram-export-*`, `.engram-review-*` beside `--to` | Yes: the destination appears complete or not at all, through a rename on the same filesystem | Unchanged. They are removed on failure and swept as in §6.4 |

So the workspace entries can all move to one place. The staging siblings
cannot move, because atomicity requires the same directory. They exist only
for the duration of one write and become sweepable.

### 6.2 Operation workspace

Each invocation that needs scratch space creates exactly one directory:

```text
<temp root>/engram-<uid>/                 0700, created on first use and checked on every use
<temp root>/engram-<uid>/op-<random>/     0700, one per invocation
    lock                                  held with flock for the life of the process
    outer-*/  quarantine/  ssh/           as needed
```

- The per-user parent defeats name squatting in shared sticky directories
  such as `/var/tmp` and `/tmp`. Engram creates it with `mkdir 0700`. It
  refuses it if it exists with another owner, other permissions or as a
  link, and then falls back to a fresh random name.
- `op-<random>` is created with `mkdtemp`.
- The workspace is passed explicitly through the `outergit.WithScratch`
  context that rc.13 already has. Nothing falls back to another directory.

### 6.3 Choosing the temporary root

| Order | Root | Notes |
| --- | --- | --- |
| 1 | `--tmp-dir DIR` or `ENGRAM_TMPDIR` | For sandboxes and isolated environments. This is the case that motivated using the home in 8c77bb1 |
| 2 | macOS: `$TMPDIR` | Already per-user and `0700` (`/var/folders/…/T/`). The system removes unused entries |
| 2 | Linux: `$XDG_RUNTIME_DIR` when it exists and has room for the budget | Per-user, `0700`, tmpfs, removed at logout |
| 3 | `/var/tmp` | Survives reboots, so the sweep matters. Large histories fit better than in a RAM-backed `/tmp` |

The workspace budget (1/16 of the available space) is computed on the
selected root. If the root has too little space, the command fails with
`capability` and names the stage `temporary storage`. It never switches
silently to another root.

### 6.4 Cleanup

- **Normal exit and handled errors:** the workspace is removed (`RemoveAll`)
  before exit.
- **SIGINT and SIGTERM:** the handler cancels the context, waits for child
  processes and removes the workspace.
- **Crash or SIGKILL:** the next Engram invocation sweeps
  `engram-<uid>/op-*` directories whose `lock` is not held. It does the same
  for stale `.NAME.engram-*` staging files and `.engram-export-*` /
  `.engram-review-*` siblings whose lock is not held.
- **Diagnosis:** see §6.5. Nothing is kept by default.
- The temporary root can be set with `tmp-dir` in `config.yaml` (§7.4).

Required invariant: **nothing in the workspace is ever needed for
recovery.** Everything that `doctor --recover`, reconciliation or `pull
--continue` relies on must already be in the accepted history, in the
checkout's own recovery records, in the remote or in a destination staging
sibling. That
is what makes the sweep safe. This contradicts the rc.13 advice to "preserve
the home for diagnosis", and the implementation must audit every current
use of the home before deleting anything (§11, phase 2).

### 6.5 Debug mode

A global `--debug` flag, or `ENGRAM_DEBUG=1` for runs launched by agents
and scripts, keeps the evidence of one invocation:

- At exit, successful or not, the workspace is renamed from `op-<random>`
  to `debug-<UTC timestamp>-<random>` in the same per-user parent. The sweep
  never deletes `debug-*` directories.
- Staging siblings left by a failed write (`.NAME.engram-*`,
  `.engram-export-*`, `.engram-review-*`) are **not**
  moved, because moving them could cross filesystems. They are excluded
  from the sweep while a `debug-*` directory records their paths in
  `debug-*/staging.txt`.
- Engram writes `debug-*/trace.log`: the stages reached, timings, the git,
  ssh and age commands run (arguments only, never their input), exit
  statuses, and the error that ended the run.
- The only place the path appears is stderr:
  `engram: debug files kept in <path>; they may contain plaintext memory`.
  JSON results never carry paths (CLI §3.3). They gain `"debug": true`.
- Kept files can contain decrypted memory and ciphertext. They never contain
  the private key, the password or the HTTPS token. Engram does not write
  those to disk in any mode, and
  `trace.log` redacts environment values.
- `engram doctor --clean-debug` removes every `debug-*` directory and the
  staging siblings they list. `engram doctor` reports how many exist and
  their total size, so they are not forgotten.
- Debug mode changes nothing about recovery. `doctor --recover` never reads
  a `debug-*` directory, so the §6.4 invariant still holds.

## 7. Local configuration

### 7.1 What exists today

```text
~/Library/Application Support/engram/   (os.UserConfigDir on macOS)
├── hook-trust-v1.json     hook trust, for every store
├── sync-grants-v1.json    synchronization grants, for every clone
└── stores/<sha>/          default clone destinations (data, not configuration)
```

| Problem | Effect |
| --- | --- |
| One file per concern, although every concern is per clone | Removing everything for one clone means editing several files. rc.14 would add a third (`encryption-v1.json`) |
| Entries are never pruned | A deleted clone leaves its grants behind, and no command reports them |
| Configuration and data share one directory on macOS | `stores/` holds whole clones beside authorization files |
| No user preferences | Defaults such as the temporary root or the default key exist only as flags or environment variables |
| Two ways to identify a clone | Hook trust uses the store's physical identity. Grants also use the `.git` identity, the branch and the checkout identifier |

### 7.2 Layout

```text
$XDG_CONFIG_HOME/engram/          default ~/.config/engram on every platform
├── config.yaml                   preferences: hand-editable, grant no authority
├── trust.json                    authorizations: command-written, per clone
├── trust.json.lock
└── keys/                         optional default location for private keys

$XDG_DATA_HOME/engram/stores/     default ~/.local/share/engram/stores
└── <sha256(url)>/                default destination of `engram clone URL`

<clone>/.git/engram/              per-clone operational state (unchanged, plus encrypted/)
```

- macOS also uses `~/.config` and `~/.local/share`, not
  `~/Library/Application Support`. This is what `gh`, `git` and most CLIs
  do, and it lets the operator keep configuration with their dotfiles. See
  decision D8.
- `ENGRAM_CONFIG_DIR` and `ENGRAM_DATA_DIR` override both bases for tests
  and isolated environments.
- Nothing else belongs here. Locks and temporary files go to the operation
  workspace (§6). The destination record and the cache go to the clone
  (§4.2).
  Secrets are never stored, except for a key file the operator chooses to
  keep in `keys/`.

### 7.3 Preferences and authorizations

The two files follow one rule: **what Engram reads from `config.yaml` can
never grant authority.** Authority (running store code, publishing over the
network without being asked, choosing the signing key of a clone) exists
only in `trust.json` and is written only by explicit commands.

| | `config.yaml` | `trust.json` |
| --- | --- | --- |
| Written by | The operator, by hand or with an editor | Engram commands only (`hooks trust`, `config sync grant`, `config encryption set`, and their revocations) |
| Format | YAML, closed set of keys | Strict JSON, closed schema |
| Scope | User-wide defaults | One entry per clone |
| Can it authorize anything? | No | Yes |
| Wrong or unknown content | `usage` error naming the key | Every authorization is refused until it is repaired. A malformed file never means "unrestricted" |

So an agent that can edit `config.yaml` can change preferences, but it
cannot make a hook run or a clone publish.

### 7.4 `config.yaml`

```yaml
version: 1
harness: claude-code
tmp-dir: /var/tmp
encryption:
  private-key: ~/.config/engram/keys/albert.key
  password-env: MEMORY_KEY_PASSWORD
```

| Key | Meaning | Overrides it |
| --- | --- | --- |
| `version` | Format version. Required, `1` | — |
| `harness` | Default harness for `engram setup` when the project's `engram.yaml` names none | `engram.yaml`, `--harness` |
| `tmp-dir` | Temporary root (§6.3) | `ENGRAM_TMPDIR`, `--tmp-dir` |
| `encryption.private-key` | Default key for marked clones without a per-clone key. `~` is expanded | Per-clone key, `ENGRAM_PRIVATE_KEY`, `--private-key` |
| `encryption.password-env` | Name of the variable that holds the password | Per-clone setting, `ENGRAM_PRIVATE_KEY_PASSWORD_ENV`, `--private-key-password-env` |

- Precedence is: flag, then environment, then the per-clone setting in
  `trust.json`, then `config.yaml`, then the built-in default.
- Unknown keys are an error, so a typo is never silently ignored.
- `debug` is deliberately not a key. A permanent debug mode would keep
  decrypted memory on disk after every command. `--debug` and
  `ENGRAM_DEBUG` stay per invocation.
- Keys that would grant authority are never accepted, whatever their name:
  hook trust, synchronization, remotes, credentials and HTTPS tokens.
- The file is optional. Its absence means built-in defaults.
- `engram config show --user` prints the effective values and where each one
  came from.

### 7.5 `trust.json`

The file joins the two current registries. Its members keep the names they
have in `internal/hooks/registry.go` and `internal/syncgrant/registry.go`,
so that migration is mechanical.

```json
{
  "version": 1,
  "clones": [
    {
      "checkout": "8b1f0c6e9d2a4f3b7c5e1a0d9f8e7c6b",
      "store":   { "path": "/Users/me/project/.memory/memory",      "file_id": "dev-inode:1000010:4a7c21" },
      "git_dir": { "path": "/Users/me/project/.memory/memory/.git", "file_id": "dev-inode:1000010:4a7c35" },
      "added_at": "2026-12-21T10:42:00Z",
      "hooks": [
        {
          "sha256": "3e1d…a9f0",
          "hooks": [
            { "path": ".engram/hooks/prepare-changeset/10-normalize.py",      "interpreter": "python3", "sha256": "77c2…01be" },
            { "path": "journal/.engram/hooks/prepare-changeset/20-catalog.js", "interpreter": "node",    "sha256": "c9a0…5d13" }
          ],
          "trusted_at": "2026-12-21T10:45:12Z"
        }
      ],
      "sync": [
        {
          "branch": "refs/heads/main",
          "remote": "origin",
          "remote_ref": "refs/heads/main",
          "url": "git@github.com:OWNER/memory.git",
          "max_attempts": 3,
          "granted_at": "2026-12-21T10:46:03Z"
        }
      ],
      "encryption": {
        "private_key": "/Users/me/.config/engram/keys/albert.key",
        "password_env": "MEMORY_KEY_PASSWORD",
        "set_at": "2026-12-21T10:47:30Z"
      }
    }
  ]
}
```

**Clone identity.** An entry applies only when all three parts match:

| Member | Meaning | What it rules out |
| --- | --- | --- |
| `checkout` | The random identifier in `<git-dir>/engram/sync/checkout-id` | A new clone created later at the same path |
| `store.path`, `store.file_id` | Canonical store path (symlinks resolved) and the physical identity of the directory | A moved store (different path), a copied or recreated one (different `file_id`) |
| `git_dir.path`, `git_dir.file_id` | The same for the Git directory | A substituted or linked `.git` |

A `cp -r` carries the checkout identifier but cannot carry the inode, so a
copied clone inherits no authorization. `init` and `clone` create the
checkout identifier. rc.12 creates it only on the first synchronization
grant.

**`hooks`.** Each element is one complete trusted set: the digest of the
ordered set and the path, interpreter and digest of every program. Several
sets can be kept, so returning to an earlier set needs no new grant. `hooks
revoke HOOK` removes every set that contains `HOOK`. The file stores
digests, never program bytes. This keeps Appendix C's requirement that
trust "distinguish the store, complete store-relative logical path, and
exact bytes of every program". The checkout identifier makes the binding
stricter, which the appendix allows, so the core specification needs no
change.

**`sync`.** One grant per local branch, with the exact destination. A
changed remote URL stops synchronization with `destination-changed`, as
today. `max_attempts` keeps its default of 3 and its limit of 10.

**`encryption`.** Optional. The per-clone default key of §5.3.

**Storage rules.**

- Mode `0600`, at most 4 MiB, written atomically (same-directory staging,
  `fsync`, `rename`) under `trust.json.lock`.
- Refused inside a store or its Git directory, as both registries are
  today (`ErrConfigInsideStore`, `ErrInsideStore`).
- Unknown members, duplicate clone entries or a wrong `version` make the
  file malformed. A malformed file blocks every authorization and is
  reported by `engram doctor`.
- No secrets: no tokens, keys or passwords. A reader learns which clones
  exist, which hook sets were approved and where each clone publishes.

### 7.6 Pruning

- `engram doctor` reports entries whose path no longer exists or whose
  `file_id` or checkout identifier no longer matches.
- `engram config prune [--dry-run]` removes those entries. It never removes
  an entry whose clone still matches.
- Revoking everything for one clone: `engram config revoke` inside the
  clone removes its entry, which covers hooks, grants and the default key.

### 7.7 `keys/`

- `engram key new` without `--out` writes to
  `$XDG_CONFIG_HOME/engram/keys/<name>.key`, sealed by default (§3.4).
- If that directory is inside a Git worktree, which is common when `~/.config`
  is a dotfiles repository, `key new` refuses the default location and asks
  for `--out`. Using any key file inside a repository is refused anyway
  (§3.3).
- The directory is optional. A key can live anywhere that passes §3.3.

### 7.8 Migration from rc.12 and rc.13

On the first rc.14 command that needs `trust.json`, under its lock:

1. If `trust.json` is absent and either `hook-trust-v1.json` or
   `sync-grants-v1.json` exists, in the new or the former configuration
   directory, Engram converts them.
2. Hook grants are matched to clones by store identity. When the store
   still exists and matches, its checkout identifier is created if missing
   and the grants move into its entry. Grants for stores that no longer
   exist or no longer match are dropped and listed in the result.
3. Synchronization grants move into the entry with the same checkout
   identifier.
4. The old files are renamed to `*.migrated-rc14` and never read again.
   `engram doctor` reports them until they are deleted.
5. Clones in `~/Library/Application Support/engram/stores/` stay where they
   are, because their hook trust is bound to their path. Only new default
   clones go to `~/.local/share/engram/stores/`.

`engram config migrate --dry-run` shows the same conversion without
writing anything.

## 8. Backups and recovery

| Need | rc.14 |
| --- | --- |
| Lose the machine, keep the identity | Restore the key file. Clone again with an independently recorded pin and the root key |
| Keep a recent minimum to resist rollback after a reinstall | Record `pin` from `engram status --encrypted` through a trusted channel. Pass that pin when cloning again. Engram refuses a remote whose chain does not extend it |
| Unpublished accepted commits on a machine you are about to lose | `engram backup --pending` / `engram restore --pending`, unchanged in behaviour |
| Interrupted publication or installation | `engram doctor --recover --private-key K` |

Checkpoint archives (`backup --checkpoint`) are removed. They protected one
case: a restored identity accepting a lower pin than one the lost machine
had seen. The recorded pin covers that case without an extra archive and
its digest. Decision D4 records whether to keep them anyway.

## 9. Security analysis

| Aspect | rc.13 | rc.14 | Assessment |
| --- | --- | --- | --- |
| Private key at rest | Always sealed with an external 32-byte key | Sealed with a password (PBKDF2-SHA256), or plaintext if the operator chooses | Weaker by choice. The default is to seal, plaintext needs an explicit `--no-password`, and the key is refused inside a repository |
| Secret entry | Raw binary on stdin | Variable name, file or prompt | Better fit for `opx` and `op run`. Prompts never block agents |
| Password strength | Not applicable (random 256 bits) | Depends on the operator, with PBKDF2 iterations as the cost factor | `key new` refuses passwords under 12 characters and suggests a generated one |
| Rollback detection, writers | Sealed checkpoint in the home | The accepted inner history | Equivalent, except for a coordinated rewrite of the plaintext refs and the remote (§4.4) |
| Rollback detection, subtree readers | Sealed checkpoint in the home | The `--pin` passed on each `export` | Weaker unless the reader passes its last pin |
| Trust anchor after first contact | Sealed checkpoint | Root declarations in the accepted tree | Equivalent: rc.13 already authorized every successor against them |
| Interrupted publication | Sealed in-flight record | Conditional update on the exact parent, then an inclusion check | Equivalent: at most one attempt can land |
| Binding to one checkout | One home per checkout | Plain destination record in the clone | Same isolation, without a directory to prepare |
| Who can grant authority | Hook trust and grants in two registries outside the store | One `trust.json` outside the store, written only by commands. `config.yaml` can never grant authority | Same boundary. An agent that edits `config.yaml` gains nothing |
| Copied clone | Hook trust follows the store identity, grants also the checkout | Every authorization requires the checkout identifier and both physical identities | Stricter: no authorization survives `cp -r` |
| Plaintext in scratch space | Inside the home; leftovers persist | Per-operation workspace, removed and swept | Better: smaller exposure window and no manual cleanup |
| Accidental plaintext publication | `engram push` refuses keyed or marked checkouts | Same refusal. `--encrypted` adds an assertion | Unchanged |
| Password in the environment | Not applicable | Visible to processes of the same user that can read the environment | Documented. Engram strips the variable from child processes |

Accepted residual risks: a plaintext key file is only as safe as its
filesystem and its backups. An operator who stores the password next to a
sealed key has a plaintext key.

## 10. Compatibility and migration

- **Wire:** no change. rc.13 and rc.14 peers read and write the same outer
  repository.
- **CLI:** the `engram encrypted` namespace is removed in rc.14, with no
  aliases. The feature is experimental and only used with synthetic data.
  Decision D3 covers keeping deprecated aliases for one release.
- **Local migration:** `engram key import --home DIR --out FILE`. It reads
  the rc.13 32-byte unlock key from stdin (the last place where stdin
  carries key material), opens `identity/identity`, writes the key file
  (sealed if a password source is given), and writes the destination record
  into the bound clone from `scoped-v1.state`. The rest of the checkpoint is
  discarded. The command prints the last verified pin so that the operator
  can record it. The home is left untouched so that the operator can verify
  the result and delete it.
- Homes restored with `--checkpoint` (state-bound identities) are imported
  the same way. The binding bytes are discarded.
- **Configuration:** `hook-trust-v1.json` and `sync-grants-v1.json` are
  converted into `trust.json` on first use, and the configuration base moves
  from `~/Library/Application Support/engram` to `~/.config/engram` on
  macOS (§7.8). Existing default clones stay where they are.

## 11. Implementation plan

| Phase | Change | Main code |
| --- | --- | --- |
| 1 | Key file format, password sources, `engram key` commands | new `internal/encrypted/keyfile` (replaces `keyvault` custody), `internal/cli/model.go`, `parser.go` |
| 1 | Remove the sealed checkpoint: anchor from the accepted tree, rollback detection from the accepted history, reconciliation by inclusion, destination record and cache | `controller/session.go` (`Request.Home` → `PrivateKey`), `controller/checkpoint.go`, `controller/queue.go`, `datajournal`, `securestate` (removed from this path) |
| 2 | Audit every use of `req.Home` as scratch space; enforce the §6.4 invariant | `controller`, `bundle`, `outergit/scratch.go`, `githubgit/operation.go`, `localbare` |
| 2 | Operation workspace, root selection, signal cleanup, sweep | new `internal/optemp` |
| 3 | Mode selection and shared verbs; remove `encrypted.*` dispatch | `internal/commands/{push,pull,sync,clonesync,initialize,acceptance}.go`, `doctor`, `status` |
| 3 | `engram export`, `backup --pending`, `restore --pending` | `controller/export.go`, `controller/pending.go` |
| 4 | `config.yaml`, `trust.json`, `config encryption`, `config prune`, `config migrate`, `config show --user`; checkout identifier at `init` and `clone` | new `internal/userconfig` (merging `internal/hooks/registry.go` and `internal/syncgrant`), `commands/{runtime,hooks,clonesync,initialize}.go`, `transport/location.go` (data root), `doctor` |
| 5 | Docs and rehearsals | `docs/scoped-encryption.md`, `docs/cli/README.md` (§10.5 split into §10.1–10.4, a new section for keys, and the configuration section), `docs/operator-guide.md` (hook trust, synchronization, backup and restore), `docs/release-notes.md`, `tools/scoped/rehearse.bash`, `tools/scoped/github-pilot.md` |

## 12. Acceptance criteria

1. `tools/scoped/rehearse.bash` passes using only `--private-key`, with a
   sealed key in one environment and a plaintext key in another.
2. Publications made by rc.13 can be cloned and extended by rc.14, and the
   reverse, in the local transport rehearsal.
3. With no terminal and no password source, every encrypted command
   fails within one second with `trust`, exit 2.
4. After each command in the rehearsal, including injected SIGKILL
   between phases, no `op-*` directory remains once the next command
   has run. No staging sibling remains once its owner has exited and the
   next command has run.
5. `engram push` on a marked or keyed checkout without a key refuses to
   publish, and `--encrypted` on a plain checkout fails.
6. A key file inside the store, inside any Git repository, group-readable
   or a hard link is refused.
7. A remote reset to an older signed publication makes `pull` and `sync`
   fail with `conflict` on a clone that integrated a later one. Deleting the
   cache only makes the next command slower. Deleting the destination record
   makes it ask for `--remote` and `--ref`. A pin that the remote chain does
   not extend is refused by `clone` and `export`.
8. `engram key import` migrates a rehearsal home, and the migrated identity
   publishes into the same outer chain.
9. With `--debug`, a failed rehearsal step leaves exactly one `debug-*`
   directory that survives the next command, contains a `trace.log`, and
   contains no private key, password or token (checked by scanning for the
   known test values). `doctor --clean-debug` removes it.
10. The password variable does not appear in the environment of any child
   process (checked with a fake `git` wrapper in tests).
11. A host with rc.12 `hook-trust-v1.json` and `sync-grants-v1.json` keeps
   every grant whose clone still matches after the first rc.14 command,
   reports the dropped ones, and never reads the old files again.
12. A `cp -r` of a trusted, granted clone runs no hook and does not
   synchronize automatically.
13. No value in `config.yaml`, including unknown keys, makes a hook run, a
   clone publish or a remote change. Unknown keys fail with `usage`.
14. `engram config prune` removes the entries of a deleted clone and keeps
   every entry whose clone still matches.
15. A publication interrupted after its conditional update (injected
   SIGKILL) is either found in the remote or published again by the next
   `sync`, never both.

## 13. Open decisions

| ID | Question | Recommendation |
| --- | --- | --- |
| D1 | Offer a literal `--private-key-password VALUE`? | No. Offer `-env`, `-file` and the prompt. If it is added anyway, print a warning on every use and refuse it when `CI` or no terminal is detected |
| D2 | KDF for sealed keys: scrypt (`golang.org/x/crypto`, a new dependency) or PBKDF2-SHA256 (standard library)? | **Decided for rc.14: PBKDF2-SHA256, 600 000 iterations.** The repository admits no new direct dependency (AGENTS.md). The parameters are in the file, so a later release can move to a memory-hard KDF without breaking existing files |
| D3 | Keep `engram encrypted …` as deprecated aliases for rc.14? | No: experimental feature, synthetic data only. Point to the mapping in §5.4 instead |
| D4 | Keep checkpoint backups? | No. A pin recorded through a trusted channel covers the same case (§8) |
| D5 | Default temporary root on Linux when `$XDG_RUNTIME_DIR` is too small: `/var/tmp` or fail? | `/var/tmp`, with the per-user parent and the sweep |
| D6 | Should `engram key new` default to a sealed key when no terminal is present? | Require an explicit choice (`--password-*` or `--no-password`). Never write plaintext by default |
| D7 | Store the per-clone default key (§5.3) in rc.14 or later? | rc.14. Without it, `engram sync` is only the same command up to its flags |
| D8 | Use `~/.config` and `~/.local/share` on macOS instead of `~/Library/Application Support`? | Yes, honouring `XDG_CONFIG_HOME` and `XDG_DATA_HOME`. Requires the migration in §7.8 |
| D9 | Accept a hand-edited `config.yaml` at all? | Yes, with a closed set of keys, unknown keys rejected and no key that grants authority |
| D10 | Offer `keys/` as the default key location? | Yes, refused when the configuration directory is inside a Git worktree |
| D11 | Remove the sealed checkpoint (§4)? | Yes, after the review in §4.4 confirms that no other case relies on it |
| D12 | One `trust.json` or one directory per clone? | One file. A directory per clone only helped pruning, which the stored path already covers |

## 14. What rc.14 implements

This section records how 1.0.0-rc.14 implements the proposal and where it
deviates from it.

| Part | rc.14 |
| --- | --- |
| §3 Private key file | As proposed, with PBKDF2-SHA256 instead of scrypt (D2). `engram key new`, `public`, `password`, `list` and `import` exist. A sealed key needs `--private-key-password-env`, `--private-key-password-file` or a terminal; `--no-input` and the absence of a terminal fail with `trust`. The password variable is removed from the process environment once read |
| §4 No trusted state | **Partly.** The home is gone, but the sealed checkpoint is not: it moved to a private per-clone state directory, `$ENGRAM_STATE_DIR`, `$XDG_STATE_HOME/engram` or `~/.local/state/engram`, under `encrypted/<SHA-256 of the clone's physical path>/`. It is sealed with a key derived from the private key (HKDF-SHA256, info `engram-scoped/v1/local-state`), so the key file alone opens it on any machine. Checkpoint backups are removed (D4). Losing the directory costs a new `clone` with an independently recorded pin. Deriving the anchor, rollback detection and reconciliation from the accepted history instead is deferred until the review in §4.4 (D11 stays open) |
| §5 One command set | As proposed. `engram encrypted …` is removed without aliases (D3). The checkout decides the mode: a marked clone never falls back to plaintext and without a key fails with `trust`. Encrypted results are `{"transport": "encrypted", "encryption": {…}}`; plaintext results are unchanged (no `transport` member yet). `status` merges the ordinary result with `transport` and, when a key is available, `encryption` |
| §5.3 Default key | Key resolution is `--private-key`, then `ENGRAM_PRIVATE_KEY`, then the clone's setting in `trust.json`, then `config.yaml` |
| Clone and export | `clone --encrypted URL PATH` and `export --encrypted URL PATH` require `--ref` and `--pin`. A failed clone without a recovery record removes its state directory; an export never keeps one |
| `key import` | Reads the rc.13 unlock key from standard input, writes the key file and re-seals the home's checkpoint into the new state directory of the clone it names. The home is only read. A state-bound (restored) identity loses its binding |
| §5 `restore --pending` | Runs on the active clone (`-s STORE`), whose state holds the verified base; `--to` is the new review directory |
| §6 Temporary files | As proposed: one private workspace per operation, removed on exit and on SIGINT/SIGTERM; `--debug`/`ENGRAM_DEBUG` keeps it with a trace; `doctor --clean-debug` |
| §7 Local configuration | As proposed, with these differences: a password variable cannot start with `ENGRAM_`; `file_id` is stored as a SHA-256 digest; `trust.json.lock` is an advisory lock waited on for up to 10 s; the automatic migration leaves `trust-migration-rc14.json` so `doctor` can report dropped grants; each hook set records `trusted_at` |
| `stage-github-root` | Takes `--private-key FILE [--private-key-password-env NAME] --state DIR` |
