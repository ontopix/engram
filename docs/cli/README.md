# engram reference CLI — Contract v1 (draft)

**Version:** v1
**Status:** Draft
**Revision:** 2026-12-22
**Normative status:** Non-normative with respect to the engram standard

This document defines the observable contract of the reference `engram`
command. Store semantics come from the
[core specification](../spec/README.md) and its normative annexes, especially
the [Git-managed stores annex](../spec/annex-git.md). This contract defines how
the reference CLI exposes those semantics; it does not redefine them.

The CLI handles operations that need whole-store validation, managed history,
or runtime integration. Ordinary reading and content search remain filesystem
operations.

This CLI validates the static format of the routine directories under
`.engram/routines/`, including E309, E406, W905, and managed Git projection.
That validation covers each routine's layout, its `ROUTINE.md` declaration,
the links in its routine Markdown, a declaration's optional `state` name and
its uniqueness within the snapshot, and the routines region of each directory
map. A retired single-file declaration is reported and otherwise ignored.
`routines` lists what a store declares, `fmt` regenerates the routines
regions, and `mv` rewrites inbound links in routine Markdown. The CLI does not
bind, schedule, or execute routines, it never runs or decodes a support file
that is not routine Markdown, and it neither keeps, locates, nor reads
execution state; those controller responsibilities remain external under the
routine declarations annex.

## 1. Command model

```text
engram
├── init
├── clone
├── attach
├── detach
├── setup
├── config
│   ├── attachment
│   │   ├── add
│   │   └── remove
│   ├── harness
│   ├── show
│   ├── sync
│   │   ├── grant
│   │   ├── revoke
│   │   └── show
│   ├── prune
│   ├── revoke
│   ├── migrate
│   └── encryption
│       ├── set
│       ├── show
│       └── unset
├── status
├── shared
├── diff
├── log
├── add
├── check
├── routines
├── fmt
├── new
├── mv
├── schema
│   ├── inventory
│   ├── list
│   ├── show
│   └── copy
├── commit
├── revert
├── hooks
│   ├── list
│   ├── trust
│   └── revoke
├── doctor
├── pull
├── push
├── sync
├── export
├── backup
├── restore
├── key
│   ├── new
│   ├── public
│   ├── password
│   ├── list
│   └── import
└── version
```

Authority is intentionally centralized:

| Commands | Semantic authority |
|---|---|
| `init`, `clone` | Core snapshot/transition rules; Git annex §§2–4, §7, Appendix B |
| `attach`, `detach` | Core §12; Git annex §6 |
| `setup` | Core §11–12; Git annex §§3 and 6 for acquired attachments; skills and adapters annexes |
| `config` | This CLI contract and the non-normative adapters annex; `config sync` is this CLI contract only |
| `status`, `shared`, `diff`, `log` | Git annex §§3 and 5 |
| `check` | Core §9; Git annex §§3 and 8 for managed forms |
| `routines` | Routine declarations annex §§2–3 and §8 |
| `add`, `fmt`, `new`, `mv`, `schema` | Core §§5–8; Git annex §5 for working drafts and staging |
| `commit`, `revert` | Core §8; Git annex §4 and Appendix B |
| `hooks` | Core §8 and Appendix C |
| local Git guard | Git annex §5 |
| `pull`, `push`, `sync` | Git annex §7 and Appendix B |
| `export`, `backup`, `restore`, `key`, and the encryption options of `clone`, `pull`, `push`, `sync`, `status`, `commit` and `doctor` | Experimental encrypted transport under this CLI contract (§10.5) |
| `doctor` | CLI integration checks; Git annex Appendix B for managed recovery |
| `version` | This CLI contract |

The normal managed-write flow is:

1. edit a working draft with file tools or draft helpers;
2. declare the initial candidate with `add` or ordinary compatible Git
   staging;
3. inspect it with `status`, `diff --staged`, and `check --staged`; and
4. prepare, validate, and accept it with `commit`.

The exact transition vocabulary is defined once in
[core §8.1](../spec/README.md#81-changesets). Managed acceptance, staging,
concurrency, and recovery follow the
[Git annex](../spec/annex-git.md). A working draft and initial candidate are not
accepted state.

## 2. Global options and discovery

```text
engram [GLOBAL-OPTIONS] COMMAND [ARGS]

GLOBAL-OPTIONS
  -s, --store PATH       Select a store root
      --format FORMAT    text or json; default text
      --no-color         Disable ANSI styling
  -q, --quiet            Suppress ordinary successful human output
      --debug            Keep the operation's temporary files for diagnosis
      --tmp-dir DIR      Select the temporary root
  -h, --help             Show help
  -V, --version          Show CLI version
```

Root help groups commands by workflow and gives each top-level command a short
description:

| Help category | Commands |
|---|---|
| Create, obtain, and connect stores | `init`, `clone`, `attach`, `detach`, `setup`, `config` |
| Inspect state | `status`, `shared`, `diff`, `log`, `check`, `routines` |
| Work on the current draft | `add`, `fmt`, `new`, `mv`, `schema` |
| Accept and undo changes | `commit`, `revert` |
| Manage hooks and trust | `hooks` |
| Synchronize repositories | `pull`, `push`, `sync`, `export`, `backup`, `restore`, `key` |
| Diagnose and inspect runtime | `doctor`, `version` |

In human text mode, invoking `engram` without a command writes the same root
help as `engram --help` to standard error and exits `2`; explicit help writes
to standard output and exits `0`. A recognized command with invalid or
incomplete grammar writes its usage error followed by that command's help. A
recognized group without a valid subcommand writes its group help, including
descriptions of the available subcommands. An unrecognized top-level command
remains a concise usage error rather than dumping the full help screen. A
close misspelling of a top-level command or group subcommand also receives a
deterministic `Did you mean ...?` suggestion.

These contextual help additions are human presentation only. JSON mode always
emits the protocol v1 error envelope without help prose, including when no
command or a required argument is missing.

Global options may appear before or after the command, before an explicit
`--`. Command options appear after the command. Unknown options, duplicate
non-repeatable options, missing values, and forbidden combinations are usage
errors. `-V`/`--version` is an alias for `version` and cannot be combined with
another command. Human help and version output ignore `--quiet`. JSON help is
not part of protocol v1 and is a usage error.

Without `--store`, a store command walks from the current directory toward the
filesystem root and selects the first directory containing
`.engram/root.yaml`. A command that needs a managed store additionally verifies
the Git annex. Discovery never treats an enclosing project repository as the
owner of an independent store.

`--store PATH` selects that exact existing snapshot root. It is accepted by
`status`, `shared`, `diff`, `log`, `add`, discovery-based `check`, `routines`, `fmt`,
`new`, `mv`, `schema list/show/copy`, `commit`, `revert`, `hooks`, `pull`,
`push`, `sync`, `config sync`, and `doctor` without a positional path. It is not
accepted by `init`, `clone`, `attach`, `detach`, `setup`, the other `config`
commands, `schema inventory`, `version`, explicit-path or snapshot-pair `check`,
or positional-path `doctor`. `backup` and `key list` accept it; `export`,
`restore` and the other `key` commands reject it.

Unless a command says otherwise, command paths are relative to the selected
store. Logical paths in output are store-root-relative and use `/`. Host paths
in JSON are absolute and use native platform spelling. The CLI defines no
`ENGRAM_STORE` environment variable. Apart from `ENGRAM_DEBUG`,
`ENGRAM_TMPDIR` (below) and `ENGRAM_HTTPS_TOKEN_ENV` (§2.2), `ENGRAM_*`
names are reserved for the preparation-hook protocol.

A command that needs scratch space creates one operation workspace,
`<temp root>/engram-<uid>/op-<random>/` (mode `0700`, locked for the life of
the process), and removes it before exit, also after `SIGINT` or `SIGTERM`.
The next invocation removes workspaces left by a killed process. Nothing in a
workspace is needed for recovery.

`--tmp-dir DIR`, or `ENGRAM_TMPDIR=DIR` when the option is absent, selects the
temporary root, for sandboxes and isolated environments. Without it the root
is `$TMPDIR` on macOS, and on Linux `$XDG_RUNTIME_DIR` when it exists and has
room for the workspace budget, otherwise `/var/tmp`. The root is resolved to
a physical path. The workspace may use 1/16 of the space available on it; a
root with too little space fails with `capability` naming the stage
`temporary storage`, and the CLI never switches silently to another root.
A per-user `engram-<uid>` directory with another owner, other permissions or
that is a link is refused in favour of a private `engram-<uid>-<random>`.

`--debug`, or `ENGRAM_DEBUG=1`, keeps the evidence of one invocation. At
exit, successful or not, the workspace is renamed to
`engram-<uid>/debug-<UTC timestamp>-<random>/`; it holds `trace.log` (stages,
timings, commands run with their arguments, exit statuses and the final
error; environment values are redacted) and `staging.txt` (staging siblings
a failed write left beside its destination, which later sweeps keep). Kept
files may contain decrypted memory and ciphertext, never the private key,
password or HTTPS token. The path appears only on standard error, in exactly
one line:

```text
engram: debug files kept in <path>; they may contain plaintext memory
```

JSON results never carry it; with debug on, the envelope gains
`"debug": true` (§3). `ENGRAM_DEBUG` accepts `1`, `0` or empty; any other
value is a usage error. Debug directories are never swept: `doctor` reports
them and `doctor --clean-debug` removes them (§11.1).

Text results go to standard output. Common text errors go to standard error
and emit no ordinary standard-output result. `--quiet` suppresses ordinary
successful text, not errors or JSON.

### 2.1 Network and authority boundary

Repository network access is limited to `clone`, `pull`, `push`, `sync`,
`export`, `shared --refresh`, declarative `setup`, `doctor --recover` on an
encrypted clone, and `commit` when synchronization is requested with `--sync` or granted for the
clone ([§10.3](#103-sync)). Setup may clone a configured store only when its
`.memory/<name>` destination is absent. It never fetches an existing store.
Otherwise, local inspection, editing, staging, attachment, acceptance, and
recovery do not fetch or publish implicitly.

The checkout selects the transport (§10.5): an encrypted clone always uses
the encrypted transport and never falls back to plaintext, and a plaintext
clone never uses it. `key`, `backup`, `restore` and `status` are local.

Repository-network Git never prompts and never waits without bound. `ssh`
runs in batch mode, so a passphrase, password, or unknown host key fails the
step instead of reading the terminal, and it abandons a connection that stops
answering keepalives for about a minute. An HTTP transfer slower than 1 KiB/s
for a minute is abandoned. Each network step, which is one clone, fetch,
remote observation, or conditional push, is also stopped after ten minutes.
A step stopped by these limits is a `network` error, never `cancelled`, and
leaves local state as it was before the step. A conditional push stopped after
its update was dispatched remains `indeterminate`, as for any other lost
response.

Read, write, hook-execution, credential, fetch, and publication authority are
separate. Selecting or attaching a store grants none of them. A trusted store
hook is an external program with its own host authority; its authorization
does not authorize synchronization. A synchronization grant authorizes fetch
and publication for one clone and one destination only; it lives in
controller configuration ([§4.7](#47-local-configuration)), never in a store or
its Git configuration, and it grants neither hook trust nor credentials. These boundaries follow
[core §8.5](../spec/README.md#85-trust-and-executor-conformance) and
[Git annex §7](../spec/annex-git.md#7-synchronizer-profile).

### 2.2 HTTPS credentials

Repository-network Git runs without global or system Git configuration,
credential helpers, askpass programs, or terminal prompts, so an `https://`
remote is anonymous unless the operator grants one token explicitly through
the environment:

| Variable | Meaning |
|---|---|
| `ENGRAM_HTTPS_TOKEN_ENV` | Name of the environment variable that holds the token. Unset or empty disables the grant. |
| `ENGRAM_HTTPS_USERNAME` | Username sent with the token. Default `x-access-token`. |

For ordinary Git, the grant applies to `clone`, setup acquisition, `pull`, `push`, `shared --refresh`, and `sync`,
including their remote observations, and only when the selected URL is `https://`.
`ssh://`, scp-form, and `file://` remotes behave exactly as without it. Git is
offered the token only for the URL's exact scheme, host, and port, and HTTP
redirects are refused while the grant is active, so the token never follows a
redirect to another origin.

For those operations Engram passes Git a host-scoped inline credential helper that names the
variable. The token value travels only in the inherited process environment:
it never appears in Git's argument list, in repository configuration, where
`origin` stays the plain URL, in temporary files, or in results, and Git output
used in a diagnostic is redacted. The variable name uses uppercase letters,
digits, and underscores and cannot start with `GIT_` or `ENGRAM_`, which
engram removes from Git's environment. A configured grant whose variable is
malformed, unset, or empty is a `usage` error before any network access; the
message names the variable, never its value.

The [encrypted GitHub transport](#105-encrypted-transport-experimental) uses the
same explicit grant for HTTPS network operations. It sends HTTP Basic
authentication directly to `https://github.com` over verified TLS.
An absent or invalid grant produces a local `capability` failure.
The username must also exclude `:`. Engram refuses redirects and never
automatically switches protocols. Keep
the token separate from the private key file and its password.

Encrypted GitHub commands use a direct connection by default. To require
an authorized HTTP CONNECT proxy, set `ENGRAM_HTTPS_PROXY_ENV` to the name
of a separate variable holding its origin, for example
`ENGRAM_HTTPS_PROXY_ENV=HTTPS_PROXY`. The selection is case-sensitive and
per invocation. No Git proxy configuration or automatic environment
discovery applies. An explicit grant takes precedence over `NO_PROXY`.
An invalid selection, missing value or unsupported proxy URL fails
locally with `capability`. A failed proxy exchange never triggers a
direct connection. The [operator guide](../scoped-encryption.md)
describes the prerequisites.

A location that embeds a password or token, such as
`https://user:secret@example.test/memory.git`, is rejected wherever a
repository URL is accepted, because Git would store it in remote
configuration and repeat it in diagnostics.

```sh
ENGRAM_HTTPS_TOKEN_ENV=MEMORY_TOKEN \
  engram clone https://github.com/owner/memory.git ~/memory
```

The grant is opt-in because the default isolation keeps ambient credentials,
such as keychains, global helpers, and agent-managed logins, out of every Git
process engram starts: a store, a remote, or a trusted hook cannot cause a
credential to be used that the invocation did not name. Preparation hooks,
including those a pull replay runs, omit the variables named by
`ENGRAM_HTTPS_TOKEN_ENV` and `ENGRAM_HTTPS_PROXY_ENV` along with every
`GIT_*` and `ENGRAM_*` variable. Like any environment secret, the
token remains visible to same-user processes that can read the environment of
engram and its Git children. Set it only for the invocations that need it.

### 2.3 Operation lock

Cooperating engram processes on one clone change it one at a time. `add`,
`fmt` (except `--check` and `--dry-run`), `new`, `mv`, `schema copy`, `commit`,
and `revert` (except `--dry-run`), `pull`, `push`, `sync`, `shared --refresh`, and `doctor --recover`
hold an
advisory operating-system lock on `<common-git-dir>/engram/sync/operation.lock`
for their whole run. Linked worktrees of one repository share it. Positional
`doctor PATH --recover` takes it when `PATH` is the root of an existing
checkout; an interrupted `init` or `clone` target keeps doctor's own
exact-target ownership. Read-only commands and dry runs never take it.

A command waits up to 30 seconds for the lock; `sync --lock-timeout DURATION`
sets another bound, at most `10m`, and `0s` tries once. When the wait ends, the
command fails as a `concurrency` error with `reason: "lock-busy"`, and the
message names the holder's process, host, command, and start time. The
operating system releases the lock when its holder exits, so a crashed
process never leaves it held; a leftover lock file is harmless. Durations use
Go syntax, such as `500ms`, `30s`, or `2m`.

## 3. JSON protocol and exit status

With `--format json`, every invocation that reaches protocol output emits one
UTF-8 RFC 8259 object followed by LF on standard output, with no ANSI bytes.
`--quiet` does not suppress it. External-process diagnostics may still appear
on standard error; clients do not parse standard error.

Every response has exactly this envelope:

```json
{
  "version": 1,
  "command": "check",
  "outcome": "issues",
  "exit_status": 1,
  "result": {},
  "error": null
}
```

With `--debug` or `ENGRAM_DEBUG=1`, the envelope has one more member,
`"debug": true`. It is absent otherwise.

`command` is the canonical dot-separated command name, such as `schema.list`
or `hooks.trust`. It is `null` only when parsing fails before a command is
identified. The outcome and process status mapping is:

| `outcome` | Status | Meaning |
|---|---:|---|
| `ok` | `0` | Operation completed successfully; warnings may be present |
| `issues` | `1` | Operation completed and found validation errors, drift, required diagnostic problems, or a resolvable synchronization conflict/rejection |
| `error` | `2` | Usage or operational failure |
| `indeterminate` | `3` | A requested transition could not be completely evaluated, or a remote publication outcome cannot be established safely |

Warnings alone retain status `0`. For a transition, `indeterminate` takes
precedence over individual E5xx identities because the CLI cannot claim a
complete result. An ambiguous local mutation is an operational `error` with
recovery information, not a complete `indeterminate` result.

For outcomes other than `error`, `error` is `null` and `result` has the
command shape in §3.3. A common error normally uses result `{}` and exactly:

```json
{"kind":"repository","message":"..."}
```

An error may also carry an optional stable `reason` that refines its `kind`:

```json
{"kind":"concurrency","message":"...","reason":"lock-busy"}
```

`reason` is absent when no refinement applies. Its values are closed in
protocol v1:

| `reason` | `kind` | Meaning |
|---|---|---|
| `lock-busy` | `concurrency` | The clone's operation lock stayed held for the whole wait (§2.3) |
| `base-changed` | `concurrency` | Guarded publication lost its exact remote base or the local lineage does not extend it |
| `retries-exhausted` | `concurrency` | The remote branch kept moving through every synchronization attempt |
| `local-changed` | `concurrency` | The accepted branch changed outside synchronization while it ran |
| `timeout` | `network` | A network step exceeded its time limit |
| `auth` | `network` | The remote refused or could not obtain credentials |
| `split-destination` | `repository` | The remote's fetch and publication locations differ |
| `destination-changed` | `repository` | The remote no longer resolves to the granted or first-resolved destination |

Clients must accept an absent `reason` for every kind and must not infer one
from `message`.

`message` is unstable human text. `kind` is stable:

| `kind` | Class |
|---|---|
| `usage` | Invalid command grammar, option, or argument value |
| `cancelled` | Caller interruption observed before another causal failure |
| `internal` | Violated CLI invariant or recognized impossible state |
| `capability` | Unsupported platform, Git, specification feature, required object/history availability, or protocol representation |
| `trust` | Missing authorization for the selected preparation-hook set, or a missing, unsafe, unreadable or locked private key |
| `hook` | Hook launch or execution failure, or rejection of hook-produced state under core §8 |
| `network` | Transport, credential, fetch, or push failure |
| `conflict` | Content, preservation, or history conflict requiring caller action |
| `concurrency` | Busy/stale lock, changed captured input, or compare-and-swap race |
| `integration` | Conflict in a CLI-owned launcher, attachment block, binding, or other host integration |
| `repository` | Ineligible local store, repository, ref, index, object, or presentation state |
| `io` | Host filesystem or process I/O failure not classified above |
| `operational` | Operational failure outside the preceding closed classes |

Classification follows the first causal class above; wrapping a failure in a
larger operation does not reclassify it. A completed check with an `E` finding
uses `issues`, not `error`. Warnings remain `ok`.

Protocol paths and refs must have reversible UTF-8 representations. The CLI
never substitutes U+FFFD for their identity. Object IDs are complete lowercase
hexadecimal strings at the repository's declared SHA-1 or SHA-256 width.
Arrays of logical paths and changes use UTF-8 byte order unless stated
otherwise. JSON member order has no meaning.

### 3.1 Shared result types

A logical change is:

```json
{"operation":"modified","path":"people/ada.md"}
```

`operation` is `added`, `modified`, or `deleted`.

A finding is:

```json
{"code":"E401","path":"topics/old.md","detail":"..."}
```

`detail` is optional and non-normative. Finding identity is `(code, path)`.

A validation result is:

```json
{
  "target": "changeset",
  "status": "complete",
  "findings": []
}
```

`target` is `snapshot`, `changeset`, `managed-state`, or `managed-store`.
`status` is `complete` or `indeterminate`; `complete` means that all inputs for
the named target were evaluated, not that accepted history was checked for a
different target. Snapshots are always `complete`. Findings use the normative
aggregation and ordering from
[core §9](../spec/README.md#9-validation).

A Git state is:

```json
{"ref":"refs/heads/main","commit":"0123456789abcdef0123456789abcdef01234567"}
```

`ref` or `commit` may be `null` when that state does not exist.

A commit is:

```json
{
  "id": "0123456789abcdef0123456789abcdef01234567",
  "parents": [],
  "author": {"name":"Ada","email":"ada@example.test"},
  "committer": {"name":"Ada","email":"ada@example.test"},
  "authored_at": "2026-08-07T10:00:00+02:00",
  "committed_at": "2026-08-07T10:00:00+02:00",
  "message": "Update memory\n"
}
```

Identity and timestamp members may be `null` when historical raw metadata
cannot be represented in that field. `parents` preserves raw parent order and
may expose a merge boundary. `message` preserves the complete decoded commit
message. These are Git bookkeeping fields, not record provenance.

A history audit is:

```json
{
  "base": "0123456789abcdef0123456789abcdef01234567",
  "candidate": "fedcba9876543210fedcba9876543210fedcba98",
  "validation": {"target":"changeset","status":"complete","findings":[]}
}
```

`base` is `null` for initialization. Audits are reported root to tip and only
for transitions actually evaluated; absence never implies validity.

A hook description is:

```json
{
  "path": ".engram/hooks/prepare-changeset/20-catalog.py",
  "interpreter": "python3",
  "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}
```

A schema description is:

```json
{
  "type": "note",
  "reference": "note@v1",
  "scope": ".",
  "source": "local",
  "path": ".engram/schemas/note@v1.md",
  "version": 1,
  "description": "..."
}
```

`type` is the logical name; `reference` is its exact `name@vN` spelling.
`scope` is the logical schema scope. `source` is `local` or `inventory`;
inventory entries have `path: null` and `scope: null`. Revision numbers retain
exact precision and arrays sort them numerically.

A supported-specification descriptor is:

```json
{
  "id": "core",
  "version": "v1",
  "revision": "2026-08-07",
  "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}
```

The digest identifies the exact normative source bytes implemented by the
binary. Annex descriptors use their stable annex name as `id`.

### 3.2 Recovery-bearing errors

If an operation may have published local workflow state, changed a remote, or
left recognized recovery-required state, an `error` response replaces `{}`
with this result shape:

```json
{
  "durable": true,
  "local_refs": [
    {
      "ref": "refs/heads/main",
      "before": "0123456789abcdef0123456789abcdef01234567",
      "after": "fedcba9876543210fedcba9876543210fedcba98"
    }
  ],
  "head": null,
  "checkout_changed": false,
  "remote": null,
  "recovery_required": true
}
```

`durable` is true only for a mutation known to have succeeded. `local_refs`
lists known accepted or private workflow-ref updates in chronological order;
`before` or `after` may be `null`. `head`, when non-null, contains `before`
and `after` Git states. `checkout_changed` reports a known index/worktree
change. `remote`, when non-null, contains string `name`, full `ref`, nullable
`before`, and non-null `after`. `recovery_required` says that another managed
write must wait for explicit recovery.

This shape prevents clients from treating an uncertain or partly published
operation as safe to retry. Recovery semantics follow
[Git annex Appendix B](../spec/annex-git.md#appendix-b--atomicity-and-recovery-profile-normative).

Setup is a convergent composite operation. If it fails after completing one or
more ordinary, non-recovery-bearing setup actions, its error response may use
the normal setup result from §3.3 to report those completed actions. If the
failing acquisition or attachment carries recovery evidence, the closed
recovery result above takes precedence.

### 3.3 Complete command results

The following table defines every complete non-error `result`. Presentation
flags do not change JSON shape.

| Command | `result` members |
|---|---|
| `init` | `dry_run` boolean, `root` host path, `accepted` Git state, nullable `files` logical changes, `launcher` (`planned`, `installed`, `unchanged`), `validation` changeset result |
| `clone` | `root` host path, `remote` string, `accepted` Git state, `published` and `reused` booleans, `verified_commits` integer, `validation_scope` equal to `history`, `launcher`, managed-store `validation`, root-to-tip `audits` |
| `attach` | `project`, `store`, `memory_file` host paths; `changed`; managed-store `validation`; root-to-tip `audits` |
| `detach` | `project`, `store`, `memory_file` host paths; `changed` |
| `setup` | `project`, nullable `config_file`, nullable `memory_dir`, `memory_file`, `entrypoint`, and `skills_dir` host paths; `harness`; `dry_run`; `changed`; ordered configured `attachments` with `name`, exact `url`, `store`, `action` (`clone`, `cloned`, `reuse`, `reused`, `rejected`), `validation_scope` (`current` or `history`), nullable validation for that scope, and root-to-tip `audits` only for `history`; ordered `files` with project-relative `path` and `action` (`created`, `updated`) |
| `config.attachment.add`, `config.attachment.remove`, `config.harness`, `config.show` | `project` and `config_file` host paths; `changed`; `config` with integer `version`, optional `harness`, and ordered `attachments` containing exact `name` and `url` |
| `config.show --user` | `config_dir`, `data_dir`, `state_dir` host paths; `preferences` with `path`, `present`, ordered `settings` (`key`, `value`, `source` of `config.yaml`, `environment` or `default`, optional `variable`); `trust` with `path`, `present`, `clones` and `stale` counts |
| `config.prune` | `dry_run`, `changed`, `removed` entries (`store`, `checkout`, `added_at`, `hook_sets` digests, `sync` with `branch`, `remote`, `remote_ref`, nullable `encryption`, `reason`), `kept` count |
| `config.revoke` | `changed` and nullable `removed` entry |
| `config.migrate` | `dry_run`, `needed`, `sources`, `kept` and `dropped` grants (`kind`, `store`, `detail`, optional `reason`), `checkout_created`, `renamed`, `ignored` |
| `config.encryption.set`, `config.encryption.unset`, `config.encryption.show` | `changed` (set, unset) and nullable `encryption` with `private_key` host path, nullable `password_env` name, nullable `set_at`, `source` (`clone` or `user`) |
| `config.sync.grant`, `config.sync.revoke` | `changed` and nullable `grant` |
| `config.sync.show` | nullable `grant`, `status` (`absent`, `active`, `destination-changed`, `split-destination`), nullable `detail` |
| `status` | `mode` (`normal`, `pull-replay`), `accepted`, `candidate_base`, `staged`, `unstaged`, nullable `replay`, nullable `upstream` |
| `shared` | `remote`, `remote_ref`, `destination_id`, `refreshed`, nullable `observed_tip`, `observed_at`, `integrated_tip`, `integrated_at`, `local_ref` string, nullable `local_tip`, `publication`, `recovery`, nullable `read_commit`, `base`, `validation` (§10.4) |
| `diff` | `from`, `to` state selectors, logical `changes`, and `stat` with `added`, `modified`, `deleted` counts |
| `log` | newest-first `commits` |
| `add` | `changed` and the complete resulting `staged` changes |
| `check` | one validation result |
| `routines` | ordered `routines` descriptions, ordered logical `unlistable` routine-directory paths, and ordered logical `retired` declaration paths |
| `fmt` | `dry_run`, `check`, `changed`, and affected logical `paths` |
| `new` | `dry_run`, `changed`, logical `record`, affected `catalogs` |
| `mv` | `dry_run`, `changed`, logical `from` and `to`, rewritten document `paths`, affected `catalogs` |
| `schema.inventory`, `schema.list` | `schemas` descriptions |
| `schema.show` | one `schema` description and exact UTF-8 `content` |
| `schema.copy` | `dry_run`, `changed`, inventory `schema`, destination logical `path` |
| `commit` | `dry_run`, `created`, nullable `commit`, nullable definitive `changes`, nullable `validation`, nullable `sync`; with `--fmt` also `fmt` with sorted regenerated map `paths` (§7.1) |
| `revert` | commit-result members plus source ID `reverted` and ordered logical `conflicts` |
| `hooks.list`, `hooks.trust` | selected `state`, `changed`, set `sha256`, set-level `trusted`, ordered `hooks` |
| `hooks.revoke` | `changed` and ordered digest list `revoked_sets` |
| `doctor` | `validation_scope` (`current` or `history`), ordered `checks`, plus `recovery` with `requested`, `needed`, `performed`, nullable `accepted` |
| `pull` | `state`, `remote`, full `remote_ref`, `before`, `after`, `fetched`, `replayed`, `conflicts`, nullable `changes`, managed-store `validation`, nullable `candidate_validation`, root-to-tip `audits` |
| `push` | `state`, `remote`, full `remote_ref`, `remote_observed`, nullable remote `before`, local `after`, `commits`, nullable `changed`, managed-store `validation`, root-to-tip `audits` |
| `sync` | `state`, `remote`, full `remote_ref`, `attempts`, `before` and `after` Git states, nullable `remote_before` and `remote_after`, `fetched`, `replayed`, `published`, nullable `stop`, nullable managed-store `validation`; with `--recover`, also the `recovery` object of `doctor` |
| encrypted operations (`clone`, `export`, `pull`, `push`, `sync`, `doctor --recover`, `backup`, `restore`, `key list`) | `transport` string `"encrypted"` and an `encryption` object: `profile` string, `state` string, `recovery_required` boolean, optional strings `fingerprint` and `pin`, optional `keys` array of strings, optional `queue` object, `batches` integer, `backup_sha256` string and `pending_commits` integer (§10.5). `doctor --recover` adds these fields to the ordinary `doctor` result, and `encryption` only when the transport was checked. `status` on an encrypted clone adds `transport` and, with a key, `encryption` to its ordinary result |
| `key.new`, `key.public`, `key.password`, `key.import` | `state` string, `fingerprint` string, optional strings `private_key`, `public_key`, `public` and `clone`, optional boolean `sealed` |
| `version` | `cli_version`, ordered `core_versions`, `annex_versions`, `git` capability object, `build` object |

Nested objects are closed in protocol v1:

- a `diff` selector has `kind` (`accepted`, `index`, `working`, or
  `revision`) and nullable `value`; commit-backed selectors use the resolved
  full object ID;
- `status.replay` has Git states `original`, `private`, and `base` (`base.ref`
  is null), string `reason` (`conflict` or `rejected`), and ordered
  `conflicts` paths;
- `status.upstream` has `remote`, full `remote_ref`, nullable `observed_tip`,
  `observed_at`, and `integrated_at`, and nullable integer `ahead` and
  `behind`;
- a sync `grant` has host path `store`, full local `branch`, `remote`, full
  `remote_ref`, exact `url`, integer `max_attempts`, and `granted_at`;
- `commit.sync` has `trigger` (`flag` or `grant`), `outcome`, nullable sync
  `result`, nullable `error` (the common error object), and nullable
  recovery-bearing `mutation` (§3.2);
- `sync.stop` has `cause`, ordered logical `paths` and `records`, nullable
  `source` with `id`, `base`, and `message`, logical `changes`, nullable
  `local_tip` and `remote_tip`, `replay` (`none`, `aborted`, `retained`),
  ordered `next` command lines, and unstable `hint` text;
- each `doctor` check has `name`, `class`, `status`, nullable `path`, and
  nullable `detail`; its `recovery` shape is defined in §11.1;
- a `routines` description has the logical `path` of the routine directory,
  `name`, `cron`, nullable `state`, and `description`;
- `version.git` has nullable string `version` and boolean `supported`;
  `version.build` has string `go`, `os`, and `arch` plus nullable string
  `revision`; and
- remote publication members always use a configured remote name and a full
  `refs/heads/<branch>` ref, never an abbreviated argument.

For read-only modes, `changed` means “would change”; otherwise it means the
effect was published. Path arrays contain byte-changing outputs, are
deduplicated, and use UTF-8 byte order. Schema arrays order by `type` then numeric `version`; specification descriptors order by `id` then `version`.

`commit` and `revert` use `created: false` and `commit: null` for dry-run,
no-op, or validation rejection. A no-op has `changes: []` and
`validation: null`. Before a definitive changeset exists, `changes` is null.
Once a final candidate exists, `changes` and its validation describe that
candidate even when acceptance is rejected.

## 4. Creating and obtaining managed stores

### 4.1 `init`

```text
engram init [PATH] [--schema TYPE_REF]... [--private-key FILE] [--dry-run]
```

Both modes check whether the projected files can represent the complete
managed store. An empty routine support directory is valid in a portable
snapshot but cannot be represented in a Git tree. Initialization returns
`capability` with the path before writing. Review and remove unused empty
directories or supply the intended support files before retrying.

Creates a managed store and its initial accepted commit. Omitted `PATH` means
the current directory; a relative path is resolved from it. The target may be
absent or an existing real directory, but must not already own unrelated Git
administration. An absent target's parent must exist.

The initial candidate contains all existing logical files plus missing
canonical bootstrap files:

```text
README.md
.engram/root.yaml
.engram/schemas/note@v1.md
```

Requested `--schema` values are exact references such as `person@v1` and
copy additional bundled inventory revisions. Bare names are usage errors.
Duplicates collapse. Existing files are never rewritten: a requested
destination must be absent or already byte-identical. Existing pruned or
non-logical bytes remain outside the initial commit.

Before publication, `init` evaluates the complete snapshot and explicit
empty-base transition. Rejection leaves the target unchanged. A successful
real invocation creates a non-bare worktree rooted exactly at the store,
directs `HEAD` to `refs/heads/main`, creates one parentless accepted commit,
installs the owned raw-Git guard, and configures byte-transparent presentation.
Missing Git author identity is an operational error.

`--dry-run` reports the prospective files, validation, accepted ref, and
launcher without writing. Initialization follows
[Git annex §§2–4](../spec/annex-git.md#2-repository-identity-and-presentation)
and Appendix B. It performs no network operation and grants no hook or
synchronization authority.

### 4.2 `clone`

```text
engram clone URL [PATH]
```

Obtains and verifies a managed store before publishing its checkout. Protocol
v1 accepts lowercase `https://`, `ssh://`, and `file://` URLs plus Git's
`[USER@]HOST:PATH` form. It rejects plaintext `http://`/`git://`, `ext::`,
unknown helpers, control characters, and option-like locations before Git
starts. A URL carrying a password or token is rejected under
[§2.2](#22-https-credentials). Local paths use `file://`.

An explicit relative `PATH` is resolved from the current directory and its
parent must exist. With no `PATH`, the destination is
`<data-dir>/stores/<digest>`, where `digest` is SHA-256 of the exact URL
argument and `<data-dir>` is the data directory of
[§4.7](#47-local-configuration) (`~/.local/share/engram` by default, on macOS
too). Clones that rc.13 made under `~/Library/Application Support/engram/stores`
stay where they are. A matching
previous default-destination clone may be reused without fetching; any URL,
identity, upstream, guard, or presentation drift is a conflict. Explicit paths
are never reused implicitly.

Clone selects the remote branch named by its symbolic default `HEAD`, audits
the complete accepted lineage, and publishes only a verified byte-transparent
worktree. It records that URL as `origin`, configures the selected branch's
upstream, installs the owned local guard, and does not copy ambient Git author
identity, trust store hooks, attach a project, or authorize push. Author name
and email must be configured in the cloned repository before a managed
commit. An invalid or indeterminate lineage is reported without publishing a
fresh destination.

The command and declarative `setup` are the only acquisition operations and
therefore require explicit network and credential authority. An `https://`
location authenticates only through [§2.2](#22-https-credentials). Clone follows
[Git annex §§3 and 7](../spec/annex-git.md#3-accepted-history) and the same
atomic publication/recovery guarantees as Appendix B.

### 4.3 `attach`

```text
engram attach STORE [--project PATH] [--memory-file FILE]
```

Records that a project uses an independent local managed store. `STORE` is a
path, not a URL; use `clone` separately for acquisition. The project defaults
to the current Git root, or the current directory outside Git.
`--memory-file` defaults to the project's `MEMORY.md` and must stay below the
project root.

Attach completely audits the store before writing. It owns one versioned,
delimited block in the memory file. Store paths are relative to the project
when the host can represent them that way and otherwise absolute; JSON uses
`/` separators. Attach creates or replaces only that block, preserves all
surrounding bytes, and deduplicates physical store identities. A malformed or
duplicate owned block is an integration error. Concurrent cooperating
attach/detach operations do not lose one another; successful publication is
one atomic file replacement.

The owned block has these markers and semantic content:

~~~markdown
<!-- engram:attachments:v1 -->
# Project memory

This project uses Engram stores for durable agent memory.

Attachments only identify store locations. They do not authorize writes,
hook execution, network access, or synchronization. Before using a store,
read its root README and apply the independently installed `using-engram` skill.

```json
{
  "version": 1,
  "stores": [
    {
      "path": "../memories/shared",
      "readme": "../memories/shared/README.md"
    }
  ]
}
```
<!-- /engram:attachments:v1 -->
~~~

Descriptions of individual stores remain in their root READMEs. The manifest
may name `using-engram`, but it is not the trusted source of that skill.

Attachment grants no authority and does not copy, move, commit, trust,
synchronize, or delete memory. Repository ownership follows
[Git annex §6](../spec/annex-git.md#6-attachments-and-repository-topology).

### 4.4 `detach`

```text
engram detach STORE [--project PATH] [--memory-file FILE]
```

Removes the matching path or physical identity from the CLI-owned attachment
block. The block remains with an empty `stores` array after the last removal so
runtime entrypoints retain a valid target. A missing entry is an unchanged
success. Conflicting duplicate physical identities are an integration error.

Detach uses the same project, memory-file, locking, preservation, and atomic
replacement rules as `attach`. It never deletes the store, changes history,
revokes other permissions, removes installed skills, or edits another
project's attachment.

### 4.5 `setup`

```text
engram setup [--harness HARNESS] [--project PATH] [--memory-file FILE] [--check-history] [--dry-run]
```

Converges declarative project memories and installs a project-scoped agent
integration for `claude-code` or `codex`. The project follows the same
explicit/current-Git-root/current-directory selection as `attach`.
`--memory-file` follows `attach` and defaults to project `MEMORY.md`.

When project-root `engram.yaml` is present it is a strict, single-document YAML
manifest with this shape:

```yaml
version: 1
harness: codex
attachments:
  - name: project
    url: git@github.com:example/project-memory.git
  - name: shared
    url: git@github.com:example/shared-memory.git
```

The top-level object contains only integer `version` equal to `1`, optional
`harness`, and optional `attachments`. Each attachment contains exactly `name`
and `url`. Names are unique, 1–63 byte lowercase ASCII slugs containing letters,
digits, and internal `-`; URLs are unique exact locations accepted by `clone`.
Embedded URL passwords, YAML aliases, merge keys, duplicate mapping keys,
unknown fields, reserved Windows device names, and multiple YAML documents are
rejected. One URL configures the resulting `origin` for clone, pull, and push.
Credentials and publication authority remain external to the file.

`--harness` takes precedence over the manifest for that invocation and never
edits it. After overlay resolution a harness is required. With no manifest,
the established imperative form remains available through an explicit
`--harness` and setup performs no acquisition or `.gitignore` management.

Declarative attachments materialize at `.memory/<name>`. Setup reserves that
directory for manifest-owned stores and maintains a root `/.memory/` exclusion
in `.gitignore`; a non-directory or symlink at that path is a conflict. By
default, a missing store is acquired through guarded publication and recovery
after validating its current accepted managed state; an existing destination
is network-silently reused only when its exact URL, upstream, current accepted
state, store identity, guard, presentation, and cache exclusion still match.
Setup never fetches or pulls an existing store.

`--check-history` additionally requires a complete root-to-tip managed-store
audit for every acquired or reused attachment. The default current-state check
does not dereference accepted ancestors and makes no claim about their snapshots
or transitions. Validation scope is independent of Git clone depth: setup does
not implicitly make a shallow clone.

Only attachments below `.memory/` are reconciled from the manifest. Existing
imperative attachments outside that namespace are preserved. Removing a
manifest entry removes its path from `MEMORY.md` but never deletes its clone,
rewrites its history, or revokes other authority. Re-adding the exact entry can
therefore reuse it. Deleting orphaned clones is outside this command.

Setup preflights the complete manifest, ignore file, attachment registry, and
harness-owned paths before mutation. It writes the ignore rule before acquiring
stores, acquires missing stores one at a time, and publishes the reconciled
attachment block only after every desired store is definitively valid for the
requested validation scope. A later failure may therefore leave a validated
ignored clone for an idempotent retry, but never attaches a store that failed
or only partly completed that validation.

Setup verifies the complete canonical skill manifest embedded in the running
binary, materializes every listed `SKILL.md`, records their trusted installed
digests, and owns one delimited entrypoint block pointing to project
`MEMORY.md`. It preserves unrelated entrypoint bytes and unrelated skills. On
later runs it updates only a skill whose current digest matches the previously
installed manifest; a locally modified skill, malformed owned manifest, path
alias, or malformed entrypoint block is an integration error rather than an
overwrite.

The command is idempotent. Invoking it explicitly authorizes acquisition from
the manifest URLs only for missing stores; it does not authorize pull, push,
hook execution, hook trust, memory writes, or deletion. `--dry-run` reports
planned acquisitions and exact project files without network access, directory
creation, or byte writes; existing configured clones are still verified
locally.

When the selected entrypoint contains the exact CLI-owned legacy
`engram:adoption:v1` block, setup imports its store list into `MEMORY.md` before
replacing that block with the harness pointer. A malformed legacy block is an
integration error; similar user-authored prose is preserved and never guessed
as migration input.

### 4.6 `config`

```text
engram config attachment add NAME URL [--project PATH]
engram config attachment remove NAME [--project PATH]
engram config harness HARNESS [--project PATH]
engram config show [--project PATH]
engram config show --user
```

Edits or inspects the tracked project-root `engram.yaml` consumed by `setup`.
`config show --user` instead shows the user configuration of
[§4.7](#47-local-configuration).
The project follows the same explicit/current-Git-root/current-directory
selection as `attach`. These commands are local and network-silent: they do
not clone or delete stores, reconcile `MEMORY.md`, edit `.gitignore`, install
skills, or run `setup` implicitly.

`attachment add` validates `NAME` and `URL` by the manifest rules in §4.5,
creates a version 1 manifest when absent, and keeps attachment entries ordered
by name. Adding the same name and exact URL is an unchanged success. Reusing a
name for another URL, or a URL for another name, is a conflict. `attachment
remove` removes the entry with that name; a missing name is an unchanged
success and its materialized `.memory/<name>` checkout is never deleted.

`harness` accepts `codex` or `claude-code` and records that default; it does not
offer an implicit unset form. `show` prints the effective manifest as YAML in
human mode and uses the common closed result in JSON mode. When the file is
absent, `show` reports `version: 1` and an empty attachment list without
creating it.

Edits preserve unrelated top-level fields permitted by the active manifest
version, comments, and the existing file permissions. They are idempotent,
serialized by a project-local lock, revalidate the complete strict manifest,
and publish one atomic replacement. Invalid command arguments are usage
errors; a malformed existing manifest is an integration error; a cooperating
editor or changed captured input is a concurrency error; and a name/URL reuse
conflict uses the `conflict` class.

#### Synchronization grants

```text
engram config sync grant [REMOTE [BRANCH]] [--max-attempts N]
engram config sync revoke
engram config sync show
```

A grant authorizes `commit` to run `sync` after every commit it creates in
this clone ([§10.3](#103-sync)). Unlike the other `config` commands, these
operate on the selected store, accept `--store`, and edit no project file.
Grants are stored in the `sync` member of the clone's entry in `trust.json`
([§4.7](#47-local-configuration)), beside its hook trust, and never inside a
repository.

`grant` resolves `REMOTE` and `BRANCH` like `pull`, without network access,
and records the clone's identity, its accepted branch, and the exact
remote name, full remote ref, and URL. The identity includes a random
checkout identifier in the checkout's own Git directory
(`engram/sync/checkout-id`), because a checkout recreated at the same path can
reuse the old path and file-system identifiers; Git never transfers that
file. `init` and `clone` create it, and `grant` creates it for an older clone
that has none. `--max-attempts` (1–10, default 3)
becomes the bound for granted synchronization. A remote whose fetch and push
locations differ cannot be granted. Granting the same destination again is an
unchanged success; granting another one replaces the grant. `revoke` removes
the clone's grant; a missing grant is an unchanged success.

`show` reports the grant and whether it still applies: `active`,
`destination-changed` when the remote configuration no longer resolves to the
granted location, or `split-destination`. A grant that does not apply is
never used; synchronization fails closed instead.

A grant belongs to one checkout. A linked worktree, a fresh clone, a `cp -r`
copy, or another directory moved to the same path has no grant until one is
made for it.

### 4.7 Local configuration

```text
engram config show --user
engram config prune [--dry-run]
engram config revoke
engram config migrate [--dry-run]
engram config encryption set --private-key FILE [--password-env NAME]
engram config encryption show
engram config encryption unset
```

The CLI keeps the operator's configuration and data in three directories, on
every platform including macOS:

| Directory | Default | Override |
| --- | --- | --- |
| configuration | `$XDG_CONFIG_HOME/engram`, else `~/.config/engram` | `ENGRAM_CONFIG_DIR` |
| data | `$XDG_DATA_HOME/engram`, else `~/.local/share/engram` | `ENGRAM_DATA_DIR` |
| state | `$XDG_STATE_HOME/engram`, else `~/.local/state/engram` | `ENGRAM_STATE_DIR` |

On Windows the last fallbacks are `%AppData%\engram`, `%LocalAppData%\engram`
and `%LocalAppData%\engram\state`. A relative value in any of these variables
is an error. The data directory holds default clone destinations
(`stores/<digest>`, [§4.2](#42-clone)).

The configuration directory holds two files that follow one rule: **nothing
read from `config.yaml` grants authority**.

| | `config.yaml` | `trust.json` |
| --- | --- | --- |
| Written by | The operator, by hand | Engram commands only |
| Format | YAML, closed set of keys | Strict JSON, closed schema |
| Scope | User-wide preferences | One entry per clone |
| Unknown or wrong content | `usage` error naming the key | Every authorization is refused (`integration`) until it is repaired |

`config.yaml` is optional:

```yaml
version: 1                          # required
harness: claude-code                # setup default when engram.yaml names none
tmp-dir: /var/tmp                   # temporary root
encryption:
  private-key: ~/.config/engram/keys/me.key   # ~ is expanded
  password-env: MY_KEY_PASSWORD
```

`harness` is used by `setup` when neither `--harness` nor the project's
`engram.yaml` names one. `password-env` names a variable with the rules of
`ENGRAM_HTTPS_TOKEN_ENV`: uppercase letters, digits and underscores, not
starting with `ENGRAM_` or `GIT_`, and not `LC_ALL`. No key can make a hook
run, a clone publish or a remote change: hook trust, synchronization, remotes,
credentials and tokens are not keys, and an unknown key is an error.
`config show --user` prints the directories, every preference with its value
and source (`config.yaml`, `environment` with the variable, or `default`),
and a summary of `trust.json`.

`trust.json` holds every authorization, one entry per clone: its complete
trusted hook sets ([§8](#8-hooks-and-trust)), its synchronization grants
([§4.6](#synchronization-grants)) and its default private key. An entry
applies only when three things match: the checkout identifier in
`<git-dir>/engram/sync/checkout-id`, the canonical store path with the
store directory's physical identity, and the same for the common Git
directory. A moved store, a recreated one, a substituted `.git` and a `cp -r`
copy (which carries the checkout identifier but not the directory identity)
therefore inherit no authorization. The file stores digests, names and
paths, never program bytes, keys, passwords or tokens; a reader learns which
clones exist, which hook sets were approved and where each clone publishes.
It is mode `0600`, at most 4 MiB, replaced atomically under
`trust.json.lock`, and refused inside a store or its Git directory. Unknown
members, duplicate entries, a non-canonical serialization or a wrong
`version` make it malformed.

`config encryption set` records this clone's default private key (stored as
an absolute path) and, optionally, the name of the variable holding its
password; `unset` removes it, and `show` reports the default that applies
below flags and environment: the clone's own (`source: clone`), else
`config.yaml` (`source: user`), else `null`. The key and the password are
never read or stored by these commands.

`config revoke` removes the selected clone's whole entry: hook trust,
synchronization grants and default key. `config prune` removes entries whose
store no longer exists or whose store identity, Git directory or checkout
identifier no longer matches, and never an entry whose clone still matches;
`--dry-run` reports them without writing. `doctor` reports such stale entries
(`config.trust`) and migration leftovers (`config.migration`) as heuristic
rows.

**Migration from rc.13.** The first command that needs `trust.json`, when it
is absent, converts `hook-trust-v1.json` and `sync-grants-v1.json` found in the
configuration directory or in the former one (`~/Library/Application
Support/engram` on macOS; skipped when `ENGRAM_CONFIG_DIR` is set) under the
lock. A legacy file is read only under the rules of `trust.json`: a real,
owner-private regular file in a directory no other account can write; a
symlinked or exposed file makes the migration fail (`integration`) instead of
importing it. Hook grants move to the clone whose store still matches, creating its
checkout identifier; synchronization grants move to the clone whose checkout
identifier and identities still match. Every other grant is dropped and
listed. The old files are renamed to `*.migrated-rc14` and never read again,
and the result is kept in `trust-migration-rc14.json` so `doctor` can report
it until those files are deleted. `config migrate --dry-run` shows the same
conversion without creating checkout identifiers or writing anything; a
legacy registry that reappears beside an existing `trust.json` is reported as
ignored.

## 5. Inspecting state

### 5.1 `status`

```text
engram status
```

Reports the accepted Git state and two unaccepted layers:

- `staged`: the index-declared initial candidate relative to accepted `HEAD`;
- `unstaged`: logical working-draft changes outside that candidate.

Entries identify added, modified, and deleted logical paths. Pruned tool state
is omitted; an ineligible raw index fails rather than being hidden. During an
active pull replay, `mode` is `pull-replay` and `replay` identifies the
original state, current private state, source base, immutable reason
(`conflict` or `rejected`), and current ordered conflict paths. Otherwise
`replay` is null.

`upstream` compares the accepted branch with the last remote tip that `clone`, `pull`,
`push`, `shared --refresh`, or `sync` observed for the branch's upstream, using local objects
only. `ahead` and `behind` count commits; they are null when the observed tip
is not available locally. `observed_at` is when the remote was last observed
and `integrated_at` when its tip was last fully integrated. `upstream` is null
when the branch has no upstream or the remote was never observed. Status does
not contact the remote, so the counts are only as fresh as `observed_at`.

`status` is local and read-only. Its accepted/draft distinction follows
[Git annex §5](../spec/annex-git.md#5-working-drafts-staging-and-git-integration).

### 5.2 `diff`

```text
engram diff [REV-A [REV-B]] [--staged|--cached] [--stat|--name-only]
engram diff --since REV [--stat|--name-only]
```

With no revisions, compares the working draft with the index. `--staged`
(`--cached`) compares accepted `HEAD` with the index and exposes the candidate
that `commit` will prepare. One revision compares that accepted snapshot with
the working draft; two compare accepted snapshots. Staged selection and
revisions are mutually exclusive; `--stat` and `--name-only` are mutually
exclusive. `--since REV` compares that accepted revision with accepted `HEAD`,
ignoring the index and working draft; it is the bounded changed-path view for
reviewing accepted work since a known commit.

A revision is exactly `HEAD` or a full lowercase object ID at the repository's
declared width. It must belong to the linear current accepted ancestry;
abbreviations, other refs, ranges, and revision expressions are not accepted.
Resolution walks commit objects only until the requested endpoint, then
projects the selected endpoint snapshots. It does not project intermediate
commits or inspect history older than the oldest selected revision.

Text output renders content, counts, or names. JSON always returns selectors,
the complete logical change array, and counts. It never emits a partial or
guessed changeset when boundary or raw-index eligibility fails.

### 5.3 `log`

```text
engram log [-n COUNT] [--oneline]
```

Shows the local accepted lineage newest first without fetching. A root ends
normally; a merge commit is emitted as the diagnostic boundary and traversal
stops without choosing a parent. `COUNT` is an integer from 1 through
2147483647. `--oneline` changes only text presentation.

A merge boundary returns `issues`; missing required objects are capability
errors, and malformed local objects are repository errors. Historical author,
committer, timestamps, and message are display bookkeeping, not record
semantics.

### 5.4 `check`

```text
engram check [PATH]
engram check --accepted
engram check --history
engram check --staged
engram check --base BASE --candidate CANDIDATE
```

The forms are mutually exclusive:

- `check [PATH]` validates one portable snapshot. An explicit path is resolved
  from the current directory and requires no Git. Without it, ordinary
  discovery or `--store` applies.
- `--accepted` validates the current accepted managed state: repository shape,
  the raw tip projection and snapshot, and current presentation. It does not
  dereference parent object IDs or claim that accepted history conforms.
- `--history` audits complete managed-store conformance root to tip under the
  Git annex.
- `--staged` evaluates accepted `HEAD` against the index-declared initial
  candidate without running preparation hooks. Unstaged bytes do not affect it.
- `--base` and `--candidate` together evaluate two explicit snapshot
  directories without acceptance or managed-store discovery.

`check` is read-only and has no `--fix`. It returns the shared validation
result; clients use `status`, `(code, path)`, and ordering rather than optional
detail. Authority is [core §9](../spec/README.md#9-validation) and
[Git annex §8](../spec/annex-git.md#8-managed-check-attribution).

Changed-path scoping belongs to `diff --since REV --name-only`, not to
`check`: catalog regeneration, schema scope, links, case collisions, and other
cross-file rules mean that validating only the paths in a Git diff cannot
establish snapshot or changeset conformance. Use the bounded diff to choose
what an agent inspects, and retain complete candidate validation at acceptance.

### 5.5 `routines`

```text
engram routines
```

Lists the routines that the selected snapshot declares. Like `check` without a
mode, it reads the plain files of the store selected by discovery or `--store`
and requires no Git; it reports the working files, not accepted history.

A routine is listed when it is listable under the
[routine declarations annex §8](../spec/annex-routines.md#8-listing-in-the-directory-map):
its directory layout is valid and its declaration produces no E309. A
declaration that cannot be decoded (E108) is not listed either. Text output
is one line per routine, ordered by the UTF-8 bytes of the routine directory
path, with four tab-separated values: that logical path, the `cron` string,
the state name or `-` when the declaration names none, and the description.
JSON returns the same routines as `routines`, with `state` null when absent.

A routine directory that is present but not listable is never guessed at. Its
logical path is returned in `unlistable`, text output adds one
``not listable: PATH (run `engram check`)`` line for it after the listed
routines, and the outcome is `issues`; `check` reports the reason.

A retired declaration, a regular file `.engram/routines/<slug>.md` in the
earlier single-file form, is not a routine and is never listed. Its logical
path is returned in `retired`, ordered by its UTF-8 bytes, and text output
adds one ``retired: PATH (run `engram check`)`` line for it after the lines
above, so that an operator sees why a routine is absent. A retired
declaration does not change the outcome or the exit status; `check` reports
it as the advisory W905. Any other entry of `.engram/routines/` that is not a
routine directory is reported by `check` only. A store that declares no
routine and holds no retired declaration returns three empty arrays and `ok`.

The command is read-only. It neither binds, schedules, nor runs a routine, and
listing one grants no authority to run it.

## 6. Working-draft and staging helpers

`fmt`, `new`, `mv`, and `schema copy` edit only the managed working draft and
never stage, run hooks, or create commits. `add` changes only the index. A
successful helper preserves unrelated working-draft and index bytes; no helper moves
an accepted ref. `--dry-run` computes the same result without mutation.

Mutating helpers coordinate with managed writers through the worktree
rendezvous. On interruption they never claim a complete result; recognized
recovery state is reported through §3.2. These are CLI guarantees over an
unaccepted working draft, not additional store semantics.

### 6.1 `add`

```text
engram add PATH...
engram add --all
```

Stages selected logical working-tree changes. `--all` selects every logical
addition, modification, and deletion and cannot be combined with paths.

Each path is a literal store-relative file or directory, never a Git pathspec,
glob, or revision. A file selects that exact change; a directory or changed
path prefix selects changed files recursively. Duplicate and overlapping
arguments collapse. Paths outside the logical store, reserved/pruned state,
ineligible files, and nonexistent selections are rejected.

Before replacing the index, `add` validates the complete prospective index's
boundary and raw eligibility. It uses the managed deterministic regular-file
modes from Git annex Appendix A. Staging may still produce a snapshot- or
transition-invalid initial candidate; `commit` owns whole-state and transition
acceptance.

### 6.2 `fmt`

```text
engram fmt [PATH...] [--check] [--dry-run]
```

Regenerates only the two machine-owned marker regions of a map: the catalog
region and the routines region. With no paths it selects every logical
content-directory README; a directory path selects only its own README, and a
README path selects itself. Paths are literal, not globs.

`--check` is read-only and returns `issues` when bytes would change.
`--dry-run` reports edits without applying them; when combined, `--check`
controls the exit status. The command does not reformat YAML, rewrite prose,
create missing maps, repair marker grammar, stage, or commit. A valid
`catalog: none` map has no catalog region to regenerate. To regenerate the
regions of the staged candidate as part of acceptance instead, use
[`commit --fmt`](#71-commit).

The routines region is regenerated from the listable routines of the map's
directory and is independent of `catalog`. As with the catalog, `fmt` writes
only between markers that are already there: a map that needs the region and
lacks its two marker lines, or that carries them where the directory declares
no listable routine, is a conflict that names the lines to add or remove. The
author places `<!-- engram:routines -->` and `<!-- /engram:routines -->`, in
that order, where the listing belongs in the map's prose.

### 6.3 `new`

```text
engram new TYPE_REF PATH
  --description TEXT
  [--fields FILE]
  [--body FILE|-]
  [--title TEXT]
  [--dry-run]
```

Creates one record and updates its containing catalog as one helper operation.
`PATH` is a new store-relative `.md` record below an existing real content
directory; it cannot be `README.md`, reserved state, or a schema/config file.
`TYPE_REF` is an exact reference such as `note@v1`, resolved at that
destination. Bare names are usage errors. The command does not select a
revision automatically and permits explicitly requested older revisions.

`--fields` supplies a YAML mapping of additional frontmatter fields and cannot
override `type`, `description`, or use reserved `engram-` keys. `--body FILE`
copies an existing UTF-8 normed-text file; `--body -` reads standard input.
`--title` cannot accompany `--body`. Without a body, the CLI creates an H1
from the title or filename and emits schema-required section headings.

The generated record uses deterministic normed UTF-8 Markdown and validates
all supplied values against the resolved schema. The command never invents
required domain values; missing values reject before publication. It creates
no ancestor content directory, does not stage, and supports `--dry-run`.

### 6.4 `mv`

```text
engram mv FROM TO [--dry-run]
```

Moves one record between distinct literal store-relative record paths. The
source must exist, the destination must be absent, and its content-directory
parent must already exist. Version v1 does not move directories.

Both paths must resolve the record's exact reference to the same schema
scope, logical type, revision and policy. A shared ancestor definition works
across directories. Even identical copies in sibling scopes define independent
families. The text preview names the resolved definition and policy. A change
of contract is a `conflict` that identifies both definitions. Review their
prose and constraints and prepare a deliberate migration of the record and
its links together. `mv` never selects a substitute revision.

As one helper operation, `mv` moves the file, regenerates affected catalogs,
and rewrites inbound wikilinks plus local Markdown link/image destinations
whose meaning would otherwise change. Link sources are records, maps, schema
documents, and routine Markdown: a routine declaration and every support file
whose name ends in `.md`. Other support files are never read or rewritten.
Rewrites preserve labels, titles,
query/fragment suffixes, and every unrelated source byte. Unsupported or
ambiguous source presentations cause a conflict; the command never guesses or
partially rewrites. There is no option to suppress required rewrites.

Both modes check the planned bytes against the accepted snapshot before
editing the working draft. An immutable record (E501) or an append-only
record (E502) can block the move itself or a required link rewrite. The
conflict identifies the protected paths. Keep the original target available
when a historical link must survive, and document any continuation separately.
Links added only in an unaccepted suffix can still change if the entire
accepted prefix survives. Unrelated draft policy violations remain for
`check --staged`. A successful preview does not certify the full changeset.

`paths` reports documents whose non-catalog link bytes change, using final
paths; `catalogs` reports changed README catalogs. `--dry-run` computes the
same arrays without writing. Text output flags changed routine files. In
JSON, treat each entry in `paths` under a `.engram/routines/<slug>/` directory
as the same warning. A controller needs a new external authorization decision
before running a changed accepted routine ([routine declarations §5](../spec/annex-routines.md#5-external-execution-and-authority)).
Rename integrity follows
[core §7.4](../spec/README.md#74-identity-and-renames).

### 6.5 `schema`

```text
engram schema inventory
engram schema list [--at PATH]
engram schema show TYPE_REF [--at PATH]
engram schema copy TYPE_REF [--to SCOPE] [--dry-run]
```

- `inventory` lists the non-normative schemas bundled with the CLI.
- `list` reports every revision in each family visible at `--at`, including
  exact reference, logical name, numeric version, scope, and path.
- `show` requires an exact reference and returns its conforming local
  definition and byte-exact content. It never falls back to another revision.
- `copy` requires an exact inventory reference and installs it as
  `SCOPE/.engram/schemas/<name>@v<N>.md`. Curated source artifact names are
  internal package details, not destination paths.

`PATH` and `SCOPE` are logical content directories and default to the root.
Discovery is all-or-nothing: invalid selected schema state is a repository
error, not a partial list or ancestor fallback. `copy` may create only the
final `.engram/schemas/` directory, rejects an existing destination or
logical-family shadowing across scopes, including different revision numbers,
and never creates an update relationship. The result is an ordinary
local schema governed by [core §6](../spec/README.md#6-types-and-schemas).

## 7. Acceptance

### 7.1 `commit`

```text
engram commit -m MESSAGE [--fmt] [--sync|--no-sync] [--private-key FILE] [--private-key-password-env NAME|--private-key-password-file FILE] [--no-input]
engram commit --dry-run [--fmt] [-m MESSAGE]
```

Accepts the entire staged initial candidate through one managed transaction.
It has no path arguments; selection belongs to `add`. Unstaged and untracked
bytes remain outside the candidate and must be preserved.

A real invocation requires a non-empty UTF-8 `MESSAGE` with no NUL or CR
and no final LF; internal LF is allowed. The stored message adds one final LF.
Git author name and email must be configured and representable. `--dry-run`
needs no message and executes candidate materialization, preparation,
validation, and preservation checks without installing integration, creating a
commit, moving a ref, or changing the index/worktree.

The command audits accepted history, prepares the candidate once with the
trusted applicable base hook set, validates the sealed final candidate and
transition, and accepts only a complete result with no `E` finding. A successful real
invocation creates one single-parent commit (or the initialization root via
`init`), compare-and-swap updates the accepted ref, and safely reconciles hook
output while preserving unrelated draft bytes.

An eligible index equal to accepted `HEAD` is a successful no-op even when the
worktree has unstaged changes. An ineligible index is not a no-op. Validation
rejection imports no hook output.

Without `--fmt`, commit never edits the candidate itself: a catalog or routines
region that no longer matches its regeneration is rejected with `E405` (`E406`
for the routines region) like any other invalid candidate. `--fmt` opts in to
regenerating those regions at commit time, with the same generator as
[`fmt`](#62-fmt), so a caller can stage records and commit without a separate
`fmt` and `add` round trip:

- It regenerates every map of the staged initial candidate whose catalog or
  routines region would change. Since accepted `HEAD` conforms, those are
  exactly the maps the staged changeset affects. It computes them from the
  staged candidate (accepted `HEAD` plus staged changes) only: unstaged edits
  and untracked files never reach a regenerated listing.
- It runs under the writer lock, before preparation hooks, and the regenerated
  maps become part of the initial candidate that hooks, validation and
  acceptance see. A map it cannot regenerate (missing or malformed markers,
  unavailable child metadata) is left as staged, so validation reports the
  underlying finding.
- When a map it would rewrite has unstaged worktree edits, it fails with
  `conflict` before any mutation and names the map; a worktree map already
  equal to the regenerated bytes is not a conflict. Stage or discard the edit
  and retry.
- On acceptance the regenerated maps are committed, staged and written to the
  worktree, which then matches the commit for those paths.
- With `--dry-run` it reports what it would regenerate and validates the
  formatted candidate without writing anything. `--sync`, `--no-sync`, and an
  encrypted clone behave as without `--fmt`; on an encrypted clone the
  formatting happens in the local plaintext acceptance.

With `--fmt` the result adds `fmt`, an object whose sorted `paths` lists the
regenerated maps (empty when nothing needed regeneration); without `--fmt` the
member is absent.

Commit never fetches or pushes on its own authority. After it creates a
commit, it runs [`sync`](#103-sync) when `--sync` is given or the clone has a
synchronization grant ([§4.6](#46-config)), unless `--no-sync` is given.
`--sync` uses the accepted branch's upstream, or the granted destination when
one exists. The grant is read before preparation, so preparation hooks cannot
change whether their own commit is synchronized. The commit is accepted
whatever synchronization reports; `sync` in the result then reports it, and
is null when synchronization did not run. A synchronization that does not
complete with `ok` makes the commit's outcome `issues`, or `indeterminate`
when publication cannot be established. A dry run, no-op, or rejection never
synchronizes. An unreadable grant registry is never taken to mean "no grant":
the commit is still accepted and `sync` reports the registry error.

The transaction and recovery authority is
[Git annex §4](../spec/annex-git.md#4-managed-transactions) and
[Appendix B](../spec/annex-git.md#appendix-b--atomicity-and-recovery-profile-normative);
the hook authority is [core §8](../spec/README.md#8-changesets-and-preparation-hooks).

### 7.2 `revert`

```text
engram revert COMMIT [-m MESSAGE] [--dry-run]
```

Creates a new managed transaction that inverses one non-root, single-parent
commit in the current accepted lineage. It never resets a branch or rewrites
history. `COMMIT` uses the same full-ID/`HEAD` grammar as `diff` revisions.

Revert requires a clean logical index and worktree. It applies the inverse only
where current bytes match the source commit's expected postimage or are
already at the intended result. Every path is evaluated together; any content
or file/directory collision reports all conflicting paths and changes nothing.

Without `-m`, the message is `Revert <full-object-id>`. A conflict returns
`issues`; otherwise hooks, validation, dry-run, acceptance, and recovery follow
`commit`. Policy, link, or snapshot rejection leaves the index and worktree
unchanged.

## 8. Hooks and trust

```text
engram hooks list [--state accepted|working|staged]
engram hooks trust [--state accepted|working|staged]
engram hooks revoke [HOOK...]
```

`accepted` is the default state for `list` and `trust`. `accepted` and
`working` inspect the complete hook inventory in that snapshot. `staged`
compares the accepted base with the index-declared initial candidate and
reports only the applicable base hooks for that frozen initial changeset.
`list` reports the selected set in execution order, including complete logical
path, interpreter, exact file digest, set digest, and local trust state. It
does not execute hooks.

`trust` explicitly authorizes the complete non-empty reported set for this
clone: its checkout identifier, physical store and Git directory
([§4.7](#47-local-configuration)). It creates the checkout identifier of an
older clone that has none. A copied, moved, added, removed, renamed, or
byte-changed set needs a new grant. The empty set needs no code-execution grant
but still needs valid local integration identity. `revoke` removes every
historical grant containing a named hook, or all grants for the store when no
name is given; duplicate names collapse. Each `HOOK` is a complete logical hook
path such as `journal/.engram/hooks/prepare-changeset/10-normalize.py`. For
compatibility, a direct program filename with no `/` denotes the corresponding
root hook only.

Trust lives in the `hooks` member of the clone's entry in `trust.json`
([§4.7](#47-local-configuration)), outside the store and its history.
Repository-controlled marker bytes alone confer no trust. Moving or copying a
repository therefore requires an explicit new local binding and
authorization. An invalid selected hook tree is a repository error and never
produces a partial result or grant. Interpreter availability is checked only
when acceptance launches the hook.

There is no individual-hook execution command. One executor runs the complete
applicable base set or rejects. Exact selection, ordering, invocation, and
trust duties follow [core §8](../spec/README.md#8-changesets-and-preparation-hooks)
and [Appendix C](../spec/README.md#appendix-c--preparation-hook-protocol-normative).

## 9. Automatic local Git integration

`init` and `clone` install a CLI-owned `pre-commit` guard, and `commit` verifies
it before acceptance. The guard rejects unmanaged raw `git commit` and directs
the caller to `engram commit`; it does not parse stores, prepare candidates,
validate, or create commits. An unowned effective hook conflict is never
overwritten or chained.

The guard is interoperability guidance, not a security boundary. Removing or
bypassing it does not make a raw Git commit conforming. CLI-managed Git
operations suppress Git-native hooks so preparation runs exactly once through
the core hook protocol. Raw local reads never lazy-fetch missing objects.

Linked worktrees have separate working drafts, indexes, and worktree rendezvous while
sharing accepted refs as Git defines. Managed coordination follows
[Git annex §5](../spec/annex-git.md#5-working-drafts-staging-and-git-integration)
and [Appendix B](../spec/annex-git.md#appendix-b--atomicity-and-recovery-profile-normative).

## 10. Repository synchronization

### 10.1 `pull`

```text
engram pull [REMOTE [BRANCH]] [--if-stale DURATION]
engram pull --continue
engram pull --abort
```

`REMOTE` is a configured remote name, never an inline URL. With no arguments,
the accepted branch's configured upstream is selected. With only `REMOTE`, the
same short branch name is selected there. `BRANCH` is relative to
`refs/heads/`. The selected URL must satisfy `clone`'s transport grammar.
Pull requires exactly one local URL for the remote. Push uses exactly one local
`pushurl`, or one local URL when no `pushurl` exists; multiple values are a
repository error rather than multiple network effects.

A new pull requires no active replay and a clean logical index/worktree. It
fetches only the selected branch into private workflow state, audits incoming
history, then either reports up to date, fast-forwards, or replays divergent
local commits linearly through managed transactions. It never creates a merge,
runs hooks from already accepted remote commits, or performs an automatic text
merge.

On a replay conflict, no path from that source changeset is partly applied.
The command leaves an explicit staged resolution draft against a private
accepted base and returns `state: "conflict"`. If mechanical application
succeeds but preparation or candidate validation rejects it, the unprepared
initial candidate is left as `state: "rejected"`; rejected hook output is not
exposed. `status`, `diff --staged`, and `check --staged` inspect that draft.

`pull --continue` accepts one complete staged resolution and resumes remaining
source commits; an eligible clean resolution is an explicit no-op resolution.
`pull --abort` performs no network or hook execution and discards only the
resolution draft owned by the active pull, restoring the captured original
branch and clean checkout. Both reject concurrent or unrelated changes rather
than overwriting them. Plain `pull` and `engram commit` are rejected while a
replay is active.

With `--if-stale DURATION` (at most `168h`), pull first checks the clone's own
record of the selected remote. It returns `state: "fresh"` with `fetched: 0`,
without network access, only when that remote tip was fully integrated within
`DURATION`, the audited accepted lineage of the current branch contains that
tip, no replay or recovery is pending, and the draft is clean. The record is
shared by every worktree of the repository, so the lineage check keeps a
worktree that did not integrate the tip from reporting it as fresh. Otherwise
it is an ordinary pull, with its ordinary checks and errors. A fresh result says only that this clone integrated the remote
recently; it does not observe the remote.

Complete states are `up-to-date`, `fast-forwarded`, `replayed`, `conflict`,
`rejected`, `aborted`, and `fresh`. `before` is the original accepted state; `after` is
the state currently named by `HEAD`, including a private replay branch.
`fetched` counts distinct incoming lineage commits examined beyond the local
lineage; `replayed` counts source changesets successfully processed. Candidate
fields are populated only for a currently evaluated rejected candidate.

Pull requires explicit network/credential authority; HTTPS credentials follow
[§2.2](#22-https-credentials). Incoming validation,
exact replay, compare-and-swap, active replay, atomicity, and recovery follow
[Git annex §7](../spec/annex-git.md#7-synchronizer-profile) and Appendix B.

### 10.2 `push`

```text
engram push [REMOTE [BRANCH]]
```

Remote and branch selection matches `pull`. Missing configuration is a
repository error; the CLI does not guess `origin` or a remote default.

Push completely audits the local managed lineage before network access, then
publishes only accepted commits through a conditional fast-forward update.
Version v1 has no force, deletion, merge, or remote-provisioning option.
Creation is allowed only when the selected branch was observed absent.

States are `up-to-date`, `pushed`, `rejected`, and `indeterminate`. A remote tip
outside the audited local lineage is `rejected` with no update. A
compare-and-swap race is a concurrency error and is not retried. If transport
cannot establish whether the remote update succeeded, the complete result is
`indeterminate`, `changed: null`; a later explicit invocation observes the
remote afresh.

Push requires separate credential and publication authority. Local write or
pull authority does not imply it; HTTPS credentials follow
[§2.2](#22-https-credentials). Remote updates follow
[Git annex §7.3](../spec/annex-git.md#73-local-and-remote-updates).

### 10.3 `sync`

```text
engram sync [REMOTE [BRANCH]] [--max-attempts N] [--keep-replay] [--expect-remote BASE] [--lock-timeout DURATION] [--recover]
```

Integrates the remote's accepted history and publishes the local one, as
`pull` followed by `push`, repeating both while the remote moves. Remote and
branch selection matches `pull`. Without arguments, a synchronization grant,
when the clone has one, selects its granted remote and branch, which need not
be the upstream, pins the exact URL and ref, and supplies the attempt bound.

Sync refuses to start, and each attempt refuses to observe or publish, while a
pull replay is active or interrupted, a pull transition is pending, or a
managed transaction needs recovery: a `conflict` error, with no network
access and no remote change. Resolve with `pull --continue`, `pull --abort`,
or `doctor --recover` first. Explicit arguments are the invocation's own authority and ignore the
grant.

`--recover` is an explicit request for `doctor --recover` (§11.1) before the
synchronization, for unattended callers. It takes the same checks and has the
same limits: it recovers only proven, interrupted CLI state, and never
resolves a stopped replay or discards a draft. While a recovery is still
pending, sync does not start: a `conflict` error or the error of the
recovery. Local issues that are not a pending recovery do not stop it. The
result adds the `recovery` object of `doctor`. If sync fails after a repair,
the message says that local recovery completed and the result is the mutation
shape of §3.2 with `durable` true. With `--watch` or `--drain` the recovery
runs once, at the start. It cannot be combined with `--expect-remote`.
Without the option, sync never recovers on its own.

For a decision that depends on a specific shared revision, pass the exact
`base` from [§10.4](#104-shared) to `--expect-remote`. Use an isolated
checkout without a synchronization grant. The option rejects a grant, even
with explicit arguments. It also excludes `--max-attempts` and `--keep-replay`.
It checks the selected destination before contacting it. It skips integration,
checks that the decision extends the expected tip, audits the local lineage,
and requires the same tip through the conditional update. A different
destination fails with `destination-changed`. An absent, changed or divergent
base fails with `base-changed`. Neither case retries or changes local history.
Re-evaluate the sources before making a new decision. An uncertain update
still requires reconciliation. Never run ordinary sync in this checkout to
work around a failed precondition.

Otherwise each attempt follows this sequence.

1. resolves the destination, and requires it to equal the grant and the first
   attempt's resolution. A remote whose fetch and push locations differ is a
   `split-destination` error; a changed one is `destination-changed`;
2. observes the remote tip; a tip equal to the local tip ends with
   `up-to-date`;
3. integrates exactly as `pull` does, with the same audit, replay, hooks, and
   validation;
4. audits the resulting local lineage from scratch and checks the destination
   again; and
5. publishes exactly as `push` does: a conditional fast-forward that never
   forces, deletes, or rewrites. A missing branch stops the attempt, even on
   first observation. Only an explicit `push` can create a branch.

A remote that moved during integration or publication starts another attempt
after a backoff of 200 ms doubling to 2 s, with ±25% jitter. `--max-attempts`
(1–10) bounds attempts; the default is the grant's bound, otherwise 3. When
every attempt is used, sync fails with `concurrency` and
`reason: "retries-exhausted"`; anything integrated so far stays integrated and
nothing unpublished is lost.

| `state` | Status | Meaning |
|---|---:|---|
| `synced` | `0` | Something was integrated, published, or both; the remote names the local tip |
| `up-to-date` | `0` | Nothing to integrate or publish |
| `conflict` | `1` | Integration stopped on a content or history conflict; nothing was published |
| `rejected` | `1` | Integration produced an invalid candidate, a lineage failed its audit, the remote refused the update, or the branch was deleted meanwhile; nothing was published |
| `indeterminate` | `3` | Publication was dispatched and its effect cannot be established |

`attempts` counts attempts made. `before` and `after` are the local accepted
states; `remote_before` and `remote_after` are the first and last observed
remote tips. `fetched` and `replayed` sum `pull`'s counts across attempts, and
`published` counts commits the remote received.

For `conflict` and `rejected`, `stop` explains the stop. `cause` is one of:

| `cause` | Meaning |
|---|---|
| `content` | The same paths changed on both sides |
| `candidate` | The replayed candidate failed preparation or validation |
| `unrelated-history` | Local and remote share no accepted history |
| `local-lineage`, `incoming-lineage` | The local or incoming accepted lineage failed its audit |
| `remote-policy` | The remote refused the conditional update, for example through branch protection |
| `remote-deleted` | The remote branch is absent before or during publication |

`paths` are the conflicting logical paths and `records` the record paths among
the source changes; `source` is the local commit being replayed, with its own
subject line as `message`; `changes` are its logical changes; `local_tip` and
`remote_tip` identify both sides; and `next` lists exact commands that
continue from the reported state.

By default a stopped replay is aborted through the `pull --abort` transition,
so the clone returns to its exact pre-sync accepted state with a clean
checkout, and `stop.replay` is `aborted`. The abort first verifies that the
resolution draft is exactly the one it inspected; if anything changed
meanwhile, nothing is discarded, the replay stays active, and `stop.replay`
is `retained`. With `--keep-replay`, the replay is retained deliberately for
resolution with `status`, `diff --staged`, `add`, and `pull --continue`,
followed by another `sync`, or for `pull --abort`.

Network failures are `network` errors with `reason` `auth` or `timeout` when
those apply, and leave the clone as the failing step found it. If a failure
follows an accepted-ref update, the error uses the recovery-bearing result of
§3.2. Sync takes the operation lock (§2.3) for its whole run;
`--lock-timeout` bounds the wait.

Sync requires the same network, credential, and publication authority as
`pull` and `push`; HTTPS credentials follow [§2.2](#22-https-credentials).
The transitions are those of
[Git annex §7](../spec/annex-git.md#7-synchronizer-profile) and Appendix B.

### 10.4 `shared`

```text
engram shared [REMOTE [BRANCH]] [--refresh] [--export PATH]
```

Resolves the same destination as `sync`, including the grant when invoked
without a remote. The destination identifier is the lowercase SHA-256 of
`engram-shared-v1`, a NUL byte, the exact URL, a NUL byte and the full remote
ref, encoded as UTF-8. Compare it with the operator's independently approved
destination. The identifier carries no permission. The result omits the URL.

A new clone verified through its full history records the acquired upstream
revision for offline use. Reusing an existing checkout and checking only
its current tip never advance that observation.

By default, this is a network-silent read of the clone's advisory observation.
It audits the raw lineage and transitions at that exact object ID. The
controller must protect its own Git administration directory and local
configuration. A cached observation describes one past instant. Require
`--refresh` for decisions that need current evidence. Only that flag acquires
the operation lock, observes and fetches the selected branch, checks for
movement and records the observation. Neither form changes a local or remote
ref, changes the working draft or initial candidate, trusts or runs a hook, or
grants future access. A failed refresh never falls back to cached success.

- `observed_tip` and `observed_at` describe the last observation, including a
  null tip with a time when the branch was absent. `refreshed` reports a new
  observation by this call. `integrated_tip` and `integrated_at` describe the
  last completed integration recorded by the clone. The current worktree may
  be on another branch. Times are UTC RFC 3339.
- `local_ref` and `local_tip` describe local HEAD. `publication` is `confirmed`
  only when that exact tip appears in the audited shared lineage, `unconfirmed`
  when it does not, and `unknown` when comparison was unavailable. A replay
  can replace commit IDs. Check the actual content and the host receipt before
  retrying an action. Historical membership says nothing about current validity.
- `read_commit` is the audited commit available for reading. `base` is the
  destination identifier followed by a colon and that full commit ID. Both
  are null on incomplete or invalid evidence. An absent or unknown branch,
  pending recovery, or indeterminate validation yields status 3. Pending
  recovery sets `recovery` to true, leaves identity strings empty and skips
  observation. Complete invalid history yields status 1. Operational failures,
  including unavailable objects, yield status 2. No failure produces an export.
- `--export` writes all logical files from `read_commit` into a new private
  directory outside the checkout and its Git directories. The parent must
  already exist and be controlled by the caller. Files have no execute bits.
  An existing export is never replaced. Keep the export isolated from writers,
  read maps, pins, schemas and evidence from it, and dispose of it after use.

### 10.5 Encrypted transport (experimental)

```text
engram key new --out FILE [--pub FILE] [--password-env NAME|--password-file FILE|--no-password] [--no-input]
engram key public --private-key FILE [--out FILE]
engram key password --private-key FILE [--password-env NAME|--password-file FILE|--no-password]
engram key list [--path DIRECTORY]
engram key import --home DIR --out FILE [--password-env NAME|--password-file FILE|--no-password]
engram push --encrypted --new-empty --remote URL --ref REF --private-key FILE
engram clone --encrypted URL PATH --ref REF --pin PIN [--root-key FILE] [--name NAME --email EMAIL] --private-key FILE
engram export --encrypted URL PATH --ref REF --pin PIN [--root-key FILE] [--path DIRECTORY] [--revision OID] --private-key FILE
engram pull [--continue|--abort] --private-key FILE
engram push --private-key FILE
engram sync [--drain|--watch DURATION] [--recover] --private-key FILE
engram status [--queue] --private-key FILE
engram commit -m MESSAGE [--sync] --private-key FILE
engram doctor --recover --private-key FILE
engram backup --pending --out FILE --private-key FILE
engram [-s STORE] restore --pending --in FILE --expect-backup SHA256 --to PATH --private-key FILE
```

Every form that takes `--private-key FILE` also takes
`--private-key-password-env NAME`, `--private-key-password-file FILE` and
`--no-input`.

**Private key file.** One identity is one file, created by `key new`. The
plaintext form is one line, `engram-privkey-v1 <AGE-SECRET-KEY-PQ-1…>
<64 hex digits of the Ed25519 seed>` and a final LF. The sealed form
(`engram-privkey-v1-sealed`) encrypts that line with AES-256-GCM under a
PBKDF2-SHA256 key derived from a password (600 000 iterations by
default, recorded in the file). The file must be a regular file owned by
the user, without group or other permissions, with one link, and outside
every Git worktree or repository; otherwise every command refuses it with
`trust`. `key new` and `key password` write it atomically with mode `0600`.
`key new` without a terminal requires `--password-env`, `--password-file`
or `--no-password`, so a plaintext key is never written by accident.

**Password.** For a sealed key the password comes from
`--private-key-password-env NAME` (the name of a variable, never its
value), `--private-key-password-file FILE` (mode `0600`; `-` reads
standard input), `ENGRAM_PRIVATE_KEY_PASSWORD_ENV`, or a prompt on the
terminal without echo. With none of them and no terminal, or with
`--no-input`, the command fails at once with `trust`. Variable names
follow the rule of §2.2. Engram removes the variable from its
environment once read, so no child process inherits it.

**Key resolution.** `--private-key FILE`, then `ENGRAM_PRIVATE_KEY`, then
the clone's setting from `engram config encryption set`, then the user
default in `config.yaml`.

**Mode selection.** The checkout decides. A checkout marked by a first
encrypted publication or an encrypted clone uses the encrypted transport
for `pull`, `push`, `sync`, `status`, `commit --sync` and
`doctor --recover`; without a key these fail with `trust`, except that
`status` still succeeds and reports `transport`, and `doctor --recover`
still performs local recovery. On a plaintext checkout `--encrypted`, `--private-key` or an option that exists
only for encryption (`--pin`, `--root-key`, `--new-empty`, `--drain`,
`--watch`, `--queue`, `--ref`, `--remote`) is a `usage` error there,
except `push --encrypted --new-empty`, which enrols it. `REMOTE`, `BRANCH`
and the plaintext-only options of `pull` and `sync` are `usage` errors on
an encrypted clone, which reads its destination from its private state.
`clone` and `export` use the encrypted transport with `--encrypted`.

**Recovery.** On an encrypted clone `doctor --recover` works in two steps,
with the same result from inside the clone, with `--store` and with a
positional `PATH`. It first performs the local recovery of §11.1, which
needs no key and no network. While local recovery is still pending it
stops there, never with outcome `ok`. Then, with a key, it reconciles an
unconfirmed publication or an incomplete installation. The result is the
`doctor` result plus `transport` and, when the second step ran,
`encryption`. Without a key `encryption` is absent and the transport was
not checked; `--encrypted` makes the missing key a `trust` error. If the
second step fails after a local repair, the error message says that local
recovery completed and the result is the mutation shape of §3.2 with
`durable` true.

`pull` and `sync` never complete an interrupted operation on their own:
recovery stays an explicit request. `sync --recover` (§10.3) is one: it runs
both steps and then synchronizes. Like any encrypted `sync` it needs the key,
and without it changes nothing.

**Blocked operations.** A `conflict` error on an encrypted clone names its
cause and the command that clears it when the cause is known: pending
local recovery, a draft, a pull stopped on a conflict, an unconfirmed
publication, an incomplete installation, another process holding the
operation lock, an `index.lock` held by Git, a checkout that no longer
matches its binding, or another branch. The message never lists paths, branches or destinations;
`engram status` lists the draft locally.

**Local state.** Each encrypted clone keeps a private directory under
`$ENGRAM_STATE_DIR`, `$XDG_STATE_HOME/engram` or `~/.local/state/engram`,
at `encrypted/<SHA-256 of the clone's physical path>/` (mode `0700`,
outside Git). It holds the verified observation, any interrupted
operation and a disposable cache, sealed under a key derived from the
private key; it holds no key material. Losing it costs a new `clone`. A
failed clone without a recovery record and every export remove theirs.
Temporary files go to the per-operation workspace of §2.

**Migration.** `key import` reads the 32-byte unlock key of a
1.0.0-rc.13 home from standard input, writes the key file and seals the
home's state again into the state directory of the clone it names. The
home is only read.

Results contain only the metadata in §3.3. They never include memory
contents, paths other than the key files a `key` command wrote, or secrets.

#### Public keys and inheritance

Edit public declarations under `.engram/pubkeys/` at the store root or at
any directory level and commit them like other files. There are no roles
or separate permission commands. Each declaration is a regular file
directly in that directory named `<name>.pub`, where `<name>` matches
`[a-z0-9][a-z0-9_-]{0,62}`. Its entire content is one ASCII line with
exactly one space between fields and one mandatory final LF, without
quotes. The angle brackets below mark placeholders.

```text
engram-pubkey-v1 <hybrid-age-recipient> <Ed25519-public-key>
```

The hybrid age recipient starts with `age1pq`. The Ed25519 public key is
64 lowercase hexadecimal digits. The fingerprint is the lowercase
hexadecimal SHA-256 digest of the complete line including the LF. The
filename does not enter the digest.

`keys` resolves the union of declarations at the requested directory and
all ancestors up to the store root. A child can add keys. It cannot
override inherited keys by reusing a filename. Identical fingerprints
count once. Reusing either component in a different key pair is an error.
A store with no declarations remains valid in plaintext and returns
`state` equal to `resolved` and `keys` equal to `[]`. If declarations exist,
encrypted publication requires at least one key at the root.

#### Accepted data queue

`status --queue` on an encrypted clone adds a local `queue` object without
contacting the destination. Each accepted commit after the last
authenticated and locally verified base is a queue entry. The accepted
branch and the sealed local state survive process exits. The count excludes uncommitted
work. The queue makes no claim about the current remote tip.

| Field | Meaning |
| --- | --- |
| `queue.state` | `empty` at the local base, `ready` for a verified data suffix, or `blocked` |
| `queue.commits` | Integer count, or null when the count cannot be established |
| `queue.reason` | Present on a block. One of `unbound`, `checkout`, `checkpoint`, `history`, `draft`, `keys`, `membership`, `pending`, `install` or `replay` |
| `queue.remedy` | Optional. The command that clears a block, when one is known. It can be more specific than `reason`: `checkpoint` with `engram doctor --recover` means that an interrupted local operation caused the block |
| `batches` | Number of successfully processed batches in a data worker. Another writer may already have satisfied a batch. |

`sync --drain` checks the queue and, if ready, runs the normal
authenticated synchronization for the accepted suffix. It checks again
after each successful batch until the queue is empty. Concurrent commands
serialize on the clone's private state. An empty queue needs no remote
access. Use an ordinary `sync` or `pull` to acquire remote changes
even when the local queue is empty.

A worker can divide an oversized, verified data suffix at existing Git
commits. Each publication uses a separate conditional update, durable
attempt and readback. The checkout stays at the accepted head. Each
successful update acknowledges only the exact prefix it included. On
interruption, reconcile any uncertain handoff and inspect the queue again.
An intermediate boundary must preserve every previously published
subtree projection byte for byte. An unsafe cut or a commit that does
not fit stops the worker with a capability error. Ordinary push and sync
retain their single-publication behavior.

`sync --watch DURATION` runs the same data worker in the foreground
and checks for more work during a window of 1 second to 5 minutes. An
admitted batch can finish after the window, subject to the ten-minute
command deadline. The worker releases the checkout and private state
between scans. It does not create a service, install a grant or persist
its key. An idle watch waits for a clean checkout if it finds staged
or unstaged work.

Worker results include the final queue and `batches`. The top-level state
is `idle` if no batch was needed, `drained` after processing and finding
the queue empty, or `waiting` if the watch ended with remaining work.
Only `idle` and `drained` establish an empty queue at the last inspection.
A conflict, unverified history, interrupted delivery, change of authority
or key edit stops automatic work. Workers check declarations throughout
both the accepted and incoming suffixes, including changes reverted in
a later commit. Review key changes and use explicit pull or publication.
No data worker stages files, creates notes, resolves a conflict, or
automatically resumes a prior invocation's uncertain handoff.

#### Offline recovery of accepted work

Back up an identity by copying its private key file. rc.14 has no
identity or checkpoint archives; record recent pins independently.

With `--pending`, backup seals the exact data commits after the verified
base for that same identity. It requires a clean checkout, root membership,
a nonempty ready queue and no outstanding delivery, replay or installation.
Every snapshot in the range must preserve all public declarations. The
archive may contain several contiguous encrypted Git bundles. The total
encrypted payload must fit 64 MiB. The authenticated manifest binds the
packet boundaries and complete payload. Single-packet backups retain
their original encoding. Store the
new file in a private directory outside Git. Success returns
`backed-up-pending`. Keep its `backup_sha256` independently.

For pending work, restore requires all three options `--pending`,
`--expect-backup` (64 lowercase hexadecimal digits) and `--to`. First
acquire an independently trusted, clean clone with the original identity,
destination, branch and root signer. Its local queue must be empty and
its verified history must include the archived base. Restore verifies
the file digest, authenticated manifest, packet order, Git objects and
each transition. A failed packet leaves no partial review checkout.
It installs a separate, readable review checkout on branch `recovered`,
with the original commits and no remote. The destination must be absent
under a private parent outside Git. Success returns
`restored-for-review`. Both pending actions return the archive digest and
a positive `pending_commits` count. The returned `pin` describes the active
clone. Neither command changes that pin, integrates data, contacts a remote
or authorizes publication. Review against the latest memory before
accepting any recovered changes.

#### Publication and access

The experimental scoped reader verifies oversized histories in pages.
The outer limits apply to an individual transfer. The reference CLI
also separates each Git bundle's expansion limit from the accumulated
history across bundles. A private, operation-scoped workspace can keep
verified raw Git data on disk. A disconnected writer can import missing
objects in bounded local packs. See the [capacity and recovery
guide](../scoped-encryption.md#recovery-and-limits) for resource budgets.
Each new grant wraps
a bounded window and, when needed, a key for the preceding encrypted
window. Update all participants before the first rollover. A fresh clone
requires the complete validated history and its independent pin.

An ordinary encrypted `sync` may make up to five additional passes with
staggered delays. A stale parent detected before handoff requires a
fresh authenticated observation. For ordinary data, if this invocation
attempted the conditional update and closed its sender, it may also
reconcile that exact attempt by reading the signed branch. Inclusion
confirms publication even under a successor. Only a different signed
direct child of the same parent proves exclusion on a single service
view. A new attempt requires a full check of the incoming changes,
continued authority, unchanged declarations and the same clean local
head. No pack is blindly resent.

An admitted `--drain` or `--watch` batch may make at most sixteen
publication attempts within the same command deadline. After the first
six, a stale advertisement before handoff permits another attempt only
if that pass also integrated a newly verified parent. The worker staggers
these attempts over longer intervals.

After an attempted update whose sender closed within this batch, the
worker may read once to reconcile that exact update. An unchanged parent,
a failed read or ambiguous evidence stops the worker. If a signed direct
competitor won, it must verify the winning history, check every intervening
declaration and integrate the winner before preparing another update.
If the original update is already included under a successor, the worker
verifies and integrates the successor without publishing the update again.
After the last attempt it can still reconcile and integrate, but cannot
send another update. An outstanding local suffix then requires another
explicit drain.

An unresolved handoff left by a previous invocation requires explicit
`doctor --recover`. An unchanged parent cannot resolve a handoff.
A retained content conflict requires local resolution. Creation, key
changes and explicit `push` have no automatic publication retry.

For the first `push`, supply `--encrypted`, `--new-empty`, `--remote` and
`--ref` together on the selected store. `--new-empty` attests that the
operator independently verified a new, empty, dedicated destination. For
a subsequent `push`, omit all four.

For `clone` and `export`, supply an independently confirmed outer repository
commit ID as `--pin`. Use `--root-key FILE` for the independently supplied
original signer's public file. Omission selects the local identity as the
expected first signer. For `clone`, supply `--name` and `--email` together or
omit both. For `export`, `--revision` selects a previously published outer
commit. Both `--pin` and `--revision` take a full lowercase hexadecimal
object ID (40 digits for SHA-1 or 64 for SHA-256). A revision never
replaces the independent pin.

For `key list` and `export`, `--path` selects a relative directory using `/`
separators or `.` for the store root. Use a normalized path without empty,
`.` or `..` components.

The [operator guide](../scoped-encryption.md) describes the experimental
`engram-scoped/v1` provider requirements, destination grammar, local
storage and recovery. GitHub transport uses a SHA-1 outer repository
and accepts SHA-1 or SHA-256 inside it. The local bare transport creates
the outer repository with the inner object format. A subtree export requires explicit
selection of a permitted directory. A clone requires a root key. Both
operations require a new destination under a private parent.

For GitHub, `--remote` accepts exactly `https://github.com/OWNER/REPO.git`
with the [HTTPS grant](#22-https-credentials) or `git@github.com:OWNER/REPO.git`
with an SSH agent. Different clones can use either form for the same
signed history. The exact URL selected by each clone remains bound to
it. Later `sync`, `pull`, `push` and recovery operations use that stored
choice.

`init` and `commit` with declaration changes need `--private-key FILE`. An independently
provisioned root identity authorizes the initial declaration. Subsequent
changes require a member of the accepted root. The authorization is for
the exact captured paths and bytes. Preparation cannot add, replace,
remove or move a declaration. Dry runs consume no key authority.
An existing descendant-only configuration cannot bootstrap a root.
The reference CLI requires at least one root pair after a key change.
An ordinary pull cannot import a key-bearing history into a keyless store.

A retained replay blocks publication. Inspect the draft and staged
resolution before `pull --continue`, or explicitly discard
the replay draft with `pull --abort`. Both forms use the local
state without publishing or observing a new tip. If the queue then
reports `checkpoint`, run an explicit `pull` to verify the
shared base before draining the remaining commits.

## 11. Advisory and runtime commands

### 11.1 `doctor`

```text
engram doctor [PATH] [--check-history] [--recover] [--format text|json]
engram doctor --clean-debug
```

Without a positional path, ordinary discovery or global `--store` applies.
With `PATH`, doctor may inspect an existing target or a known interrupted
`init`/`clone` target before a managed root exists. A missing target with no
recognized controller state is a repository error. Doctor never scans
unrelated controller state.

Doctor reports required integration health and explicitly labeled heuristics.
By default, `repository.shape` validates only the current accepted state and
does not resolve the accepted commit's parent. `--check-history` additionally
requires the complete locally available accepted lineage. The result reports
the selected `validation_scope`; `current` never implies historical
conformance.

Protocol v1 emits each required name exactly once; `heuristic.*` rows occur
only for suspected logical paths, and the two `config.*` rows describe the
user configuration rather than the store:

| Stable `name` | `class` | Condition |
|---|---|---|
| `repository.shape` | `required` | Managed root and current accepted state; complete accepted history with `--check-history` |
| `identity.binding` | `required` | Controller/store physical binding |
| `guard.ownership` | `required` | Owned hook path, guard bytes, executable/version |
| `initialization.state` | `required` | Init state absent, live, recoverable, or inconsistent |
| `acquisition.state` | `required` | Clone state absent, live, recoverable, or inconsistent |
| `recovery.state` | `required` | Managed locks and recovery records |
| `replay.state` | `required` | Pull replay absent, active, or inconsistent |
| `sync.grant` | `required` | Synchronization grant absent, active, or not applicable, with the last remote observation |
| `sync.lock` | `required` | Operation lock free or held, with the holder |
| `presentation.sparse` | `required` | Sparse presentation disabled |
| `presentation.transforms` | `required` | Git config and attributes are byte-transparent |
| `presentation.roundtrip` | `required` | Host path and file-byte round trip |
| `cache.exclusion` | `required` | Repository-local exclusion of `.engram/cache/` |
| `temporary.debug` | `required` | Count and total size of the `debug-*` directories kept by `--debug` (§2); a `warning` while any exist |
| `heuristic.duplicate` | `heuristic` | One possible duplicate record |
| `heuristic.orphan` | `heuristic` | Record without an editorial link from another document, subject to the calendar exceptions below |
| `config.trust` | `heuristic` | `trust.json` readable, with any stale entries that apply to no clone; `error` when it is malformed and blocks every authorization |
| `config.migration` | `heuristic` | Leftover rc.13 registries, `*.migrated-rc14` files and the grants the migration dropped |

Each check has `name`, `class`, `status` (`ok`, `warning`, `error`), nullable
`path`, and nullable unstable `detail`. Required failures return `issues`;
warnings and a coherent live operation remain `ok`. A grant that no longer
matches the clone's remote configuration is a `sync.grant` warning, and an
unreadable grant registry is an error. A held operation lock is `ok` and names
its holder; a lock file whose holder has exited is free. `sync.grant` never
shows the destination URL.

`heuristic.orphan` looks for local links in other records, including
frontmatter wikilinks, and in authored map and schema prose. It excludes
generated catalog and routine listings. Switching between `all`, `dirs` and
`none` therefore preserves the editorial signal. The warning detail mentions
catalog visibility, pinning, references from routine Markdown and self-links
when present. These can explain how someone reaches an uncited record.

Doctor skips this warning for a valid `YYYY-MM-DD.md` matching the record's
`date`, or a `YYYY-wWW.md` or `YYYY-MM.md` whose `period_start` and
`period_end` span that exact ISO week or calendar month, inclusive. These
conventions let a journal use dates for lookup. A date-like filename alone
does not suppress the warning.

`--clean-debug` removes every `debug-*` directory of the current user below
the temporary root (`--tmp-dir`, `ENGRAM_TMPDIR`, or every platform default
root) and the staging siblings their `staging.txt` lists. It discovers no
store and cannot be combined with `PATH`, `--store`, `--recover` or
`--check-history`. Its result has the doctor shape with the single check
`temporary.debug`, whose detail says how many directories were removed.
`doctor --recover` never reads a `debug-*` directory.

`--recover` is an explicit, bounded local recovery request. It acts only on
recognized CLI-owned state after proving that no live owner controls it. It
never guesses through unknown, malformed, foreign, concurrently changed, or
ambiguous state; those remain reported and block writers. Safe recovery is
idempotent, preserves accepted commits and unrelated draft bytes, runs no
store hook, moves no accepted ref, and performs no network access. An index
whose cached stat data was refreshed by another Git process, for example by
the `git status` of a prompt or an editor, still counts as its recorded image.
A different path, mode, object, stage or index mark does not.

`recovery.requested` mirrors the flag; `needed` reflects the initial blocking
state; `performed` is true only when every recognized required action
completed and post-recovery state no longer needs recovery. `accepted` is the
resulting managed Git state, or null when successful cleanup correctly leaves
no store. Transaction and synchronization recovery are governed by
[Git annex Appendix B](../spec/annex-git.md#appendix-b--atomicity-and-recovery-profile-normative).

### 11.2 `version`

```text
engram version [--format text|json]
```

Reports the CLI version, exact supported core and annex descriptors, Git
capability, and build information without discovering or modifying a store.

## 12. Deliberate omissions

Version v1 has no schema profiles, public transaction handle, top-level changeset
family, `engram git` family, individual-hook runner, `check --fix`, synchronization
that a store or repository configuration enables, force or deleting publication,
general destructive reset/checkout,
memory-serving API, required daemon/database/index, or wrappers for ordinary
filesystem read/write/search. `status`, `diff --staged`, `check --staged`, and
`commit` expose the candidate-and-acceptance flow without turning it into a
long-lived session.
