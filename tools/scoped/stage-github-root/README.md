# Preparing a GitHub root offline

This experimental operator tool creates a signed, encrypted Git root in a
local directory. It binds that root to a reviewed GitHub URL and
`refs/heads/main`. It cannot contact GitHub or replace a branch. The
ordinary CLI still requires an empty destination for `--new-empty`.

**Reusing a repository preserves exposure of old data.** Rewriting a
branch can leave plaintext commits available by ID, in clones, caches and
other references. Read [GitHub's guidance on sensitive data](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository#fully-removing-the-data-from-github)
and decide how to handle those copies before authorizing a real cutover.
A clean new clone proves only what that clone received.

## Prepare a disposable rehearsal

Use independent temporary identities for rehearsals. Supply the verified
[providers and private workspace](../../../docs/scoped-encryption.md#before-running-a-trial).
Build from the source checkout with
`go build -o "$private/stage-github-root" ./tools/scoped/stage-github-root`.
Keep the workspace outside Git, with private directory permissions.
Do not give this process an SSH agent socket or a GitHub credential.

1. Audit the source branch and pin its full SHA-1 ID as `plain`. Keep a
   verified, recoverable offline backup of the complete history and drafts.
   Record the GitHub repository's numeric ID, visibility, URL and ref
   inventory independently. The signature covers the URL and branch.
   It cannot detect repository replacement behind the same URL.
2. Use a clean, dedicated managed checkout of that exact history with no
   remotes, no other worktrees and no prior key declarations. Check every
   source file and the reachable object inventory. The checkout needs
   to stay at its final physical location through recovery.
3. Create a fresh, unbound owner identity. Back it up and verify restoration
   using a separate private directory. Protect the unlock input separately.
   Confirm the public file SHA-256 independently, including its final LF.
4. In a single authorized local commit, add only that public file at
   `.engram/pubkeys/owner.pub`. Use `commit --no-sync --key-home` and
   check the index, history and parent. Record the full new SHA-1 ID as
   `accepted`. Add other environments only after cutover and recovery.
5. Reserve a new empty directory owned by the operator with mode 0700,
   outside the home and checkout. Run once with 32 raw unlock bytes on
   standard input from the protected source.

```sh
"$private/stage-github-root" --store "$store" --home "$home" \
  --remote "$github_url" --plaintext "$plain" --accepted "$accepted" \
  --owner "$owner_sha256" --stage "$reservation" <"$unlock"
```

Staging seals a pending intent and marks the checkout before the first
local pack transfer. It reopens the encrypted root, authenticates the
signature and bundled data, and checks the full object closure against
the source. Its receipt contains `candidate` and `digest`. Keep both
outside the reservation. An interruption can leave a marked checkout or a
pending operation. Preserve all artifacts on failure. Do not retry by
clearing state, removing the marker or signing another root.

## Separate operator checks

- Confirm `encrypted status` is pending with no remote pin. Verify the
  reservation with the [independent verifier](../checkpoint.py) using
  the reviewed URL, ref and `candidate:digest`. Check the signer against
  the approved owner and require exactly one root member, one outer
  commit without a parent, and no unexpected objects. The Git repository
  is `$reservation/outer.git`. Never push from the readable checkout.
- For a rehearsal use only a disposable local receiver. Exercise rejection
  of a stale base, exact replacement and a fresh clone over Git transport.
  A hard-linked clone or a copy of the receiving object database can also
  contain obsolete plaintext. Do not promote a rehearsal receipt.
- A real replacement requires explicit owner approval, paused writers,
  reconciled queues, protected credentials, verified backups and an
  independent recheck of repository identity and references. Use an
  exact compare-and-swap on the one reviewed branch with the original
  plaintext tip as the expected old value. Preserve the staged candidate
  on any failure. A changed target requires fresh review.
- After an authorized replacement, obtain a fresh private capture by
  transport. Verify the exact candidate and digest, authorized root,
  ciphertext inventory and history independently. Only then run
  `encrypted recover` from the original marked checkout and home.
  Recheck with `encrypted pull`, `check --history` and
  `encrypted status --queue`. Test a fresh restore and compare the
  decrypted commits, tree and bytes before resuming writers. Retain
  a new checkpoint backup and independent record of its digest.

Run the native controller test with the providers configured using
`go test -race -v -run '^TestNativeOfflineRootStage$' ./internal/encrypted/controller`.
Check that the test ran. It skips when the native providers are unavailable.
