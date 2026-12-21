# Experimental GitHub transport

`githubgit` connects `outergit.Transport` to one dedicated GitHub repository
over system SSH or Smart HTTP over TLS. It handles Git object transfer
and a conditional update of one branch. The caller owns the encrypted profile, signatures, recipient
selection, journal, protected checkpoints and recovery. The transport never
opens the inner repository or reads `.engram/pubkeys/`.

## Use

```go
// url and branch are exact, independently approved controller inputs.
canonical, ok := githubgit.CanonicalRemote(url)
if !ok {
    return outergit.ErrInvalid
}
b := outergit.Binding{
    Destination: sha256.Sum256([]byte(canonical)),
    Ref:         branch, // for example, "refs/heads/main"
    Format:      gitraw.SHA1,
}
tr, err := githubgit.Open(ctx, url, b, false)
if err != nil {
    return err
}
client := outergit.Client{Binding: b, Transport: tr, Verify: verifyLine}
tip, err := client.Receive(ctx, protectedFloor, beginReceive)
if err != nil {
    return err
}
// Complete the controller's checks before recording acceptance at tip.
```

`Open(ctx context.Context, url string, b outergit.Binding, allowCreation bool)
(outergit.Transport, error)` validates the binding and pins a local agent
socket or HTTPS credential without connecting. Each method rechecks the supplied binding.
Each SSH connection checks the socket and authenticates the host afresh.

- Supply exactly `git@github.com:OWNER/REPO.git` or
  `https://github.com/OWNER/REPO.git`. The digest covers the first form
  for both transports, including case and suffix. Reject credentials in
  the URL, explicit ports, escaped paths, queries and fragments. The owner uses 1–39 ASCII
  letters, digits or single internal hyphens. The repository name uses
  1–100 ASCII letters, digits, dots, underscores or hyphens and cannot end
  in a dot or a second `.git` suffix.
- Use one SHA-1 `refs/heads/*` branch, at most 512 bytes, with nonempty
  components up to 240 bytes from the same repository alphabet. No leading
  or trailing dot, double dot or `.lock` suffix. SHA-1 identifies Git
  objects. The controller must authenticate the record and payload bytes.
- For an existing destination always pass `false`. A missing branch stops
  the operation. For creation pass `true` only after an independent manual
  check that this exact destination is newly provisioned, dedicated and
  empty, including hidden refs and objects. Keep other writers out during
  provisioning. Reopen with `false` after creation.

Use the profile's outergit publisher with a durable prepare callback. The
adapter accepts a canonical root or one direct child, including data at
the root, and preserves the original two-commit P1/D1 operation after A1.
The controller and outergit client enforce the profile's valid transitions.
Only the bounded synchronous `*bytes.Reader` pack handoff is supported.
Retain intent and possible exposure on every uncertain outcome. Reconcile
independently before another attempt. Local closure and a successful Git
reply alone cannot establish a durable receipt.

## Host requirements

Supported targets are Darwin arm64 and Linux amd64/arm64. Use a trusted
host, local filesystem and system Git. Git runs from
`/Library/Developer/CommandLineTools/usr/bin/git` on Darwin and
`/usr/bin/git` on Linux.

### HTTPS

Set `ENGRAM_HTTPS_TOKEN_ENV` to the name of the secret variable to use
for this command, following the [CLI contract](../../../docs/cli/README.md#22-https-credentials).
Use a private process environment controlled by the host. A missing grant
stops initialization. No agent, credential helper or global Git configuration
is involved. The adapter sends Basic authentication only to the exact
`https://github.com` origin. It uses HTTP/1.1 with TLS 1.2 or newer and
the system's trusted certificate roots. Protect that trust store and the
process environment. There is no automatic proxy discovery or redirect handling.

An optional `ENGRAM_HTTPS_PROXY_ENV` names the variable holding the
host-approved proxy URL. The name is case-sensitive, uses ASCII shell
identifier syntax, has at most 128 characters and cannot use the token
variable or a Git or Engram prefix. Unset the selector for direct access.
Empty or invalid settings fail before any connection. The proxy origin
accepts `http://` or `https://`, an ASCII hostname or IP address, an
optional decimal port from 1 to 65535 and an optional trailing slash.
Credentials, escaped components, zone IDs and alternate paths are rejected.

The transport fixes this choice at open. It connects only to the named
proxy, including when `NO_PROXY` names GitHub. Go's HTTP transport creates
a CONNECT tunnel to `github.com:443` before sending Git requests. For an
HTTPS proxy the client checks the proxy certificate too. The GitHub
Authorization header is sent only inside the verified tunnel. A failed
tunnel never falls back to direct access. The proxy can see the target
host, timing and sizes. A TLS-intercepting proxy trusted by the host
can also inspect the inner HTTP exchange, including the GitHub token.

The adapter discovers refs with `GET /OWNER/REPO.git/info/refs?service=git-…`.
It verifies the media type, service preamble, complete advertisement and
end of the response before authorizing a pack. Unchanged scoped reads stop
here. A transfer uses one fixed-length `POST /OWNER/REPO.git/git-…` with
the shared Git request and response grammar. An update carries the exact
old ID even when a different connection serves the POST. A missing or
invalid acknowledgment leaves an attempted update uncertain. The adapter
never follows a redirect or replays a POST. The CLI closes its private
connection pool at command exit.

### SSH

SSH runs from `/usr/bin/ssh` with `-F /dev/null`,
strict host checking against the account's independently provisioned
`~/.ssh/known_hosts`, batch public-key authentication and no identity
files, prompts, agent forwarding or proxies. Only `LC_ALL=C` and the
pinned `SSH_AUTH_SOCK` reach the Git service commands.

`Open` disables multiplexing. The CLI uses `OpenOperation` to amortize
authentication over one invocation and one bound destination. Every
exchange rechecks the agent and a new 0700 directory under the system
temporary root. A live control socket must match its original identity.
No ambient SSH master is used. A local exit request closes the master
when the invocation ends. The OpenSSH idle timeout is 12 seconds.
Protect the account during this window. A process with access to the
socket can use the authenticated connection.

Provide an absolute path to a protected, locally controlled agent socket
owned by the effective user. The adapter checks file type and identity.
The operator must exclude agent relays, forwarded sockets and hostile local
processes. SSH authenticates GitHub.

For either transport, the signed repository identifier cannot detect a silent
server-side rename, reassignment, rollback or split view. Independently
check repository identity and keep protected evidence outside Git.

## Checks and limits

- The adapter speaks smart Git v0 directly to `git-upload-pack` and
  `git-receive-pack`. There is no URL rewriting, transport fallback or
  retry. Require the exact branch and at most a matching read-side HEAD.
  Reject additional refs, incompatible formats, unexpected replies,
  diagnostics including move notices, and unsuccessful process exits.
  Diagnostics are discarded. A late warning can arrive after exposure.
- For a scoped advance, verify the full write advertisement before
  calling the controller to record the exact intent. A mismatched
  nonempty tip ends the exchange without issuing an update. Only a
  complete discovery qualifies as a stale parent. On a match, inspect the
  released pack and issue the single conditional update. A controller
  may separately reconcile an attempted CAS against a fresh signed
  observation. The adapter itself never retries an update.
- Creation requires the manual attestation, a completed empty read
  advertisement and an explicit all-zero `capabilities^{}` write
  advertisement. The latter is checked again before the update.
  EOF, a failed process or a flush alone never suffice. Observing an
  existing branch or consuming the creation attempt disables creation on
  that handle. Git cannot independently establish absence of hidden state.
- Request only the exact advertised tip. Full reads send no `have`.
  Scoped incremental reads send one authenticated commit as `have`
  and require an exact `ACK` for it. If the advertised tip is unchanged,
  finish the session without requesting a pack. When the scoped
  transfer exceeds its budget, request the same advertised tip with
  bounded depth. Each deepening request reports the previous shallow
  boundary and requires its exact removal. Verify the raw parent chain
  and all trees of each page, then authenticate forward from the trusted
  prefix or genesis. Never install a shallow checkout. No mode permits
  thin bases or tags. Bound compressed bytes, inflated entries and
  declared delta results before invoking Git. Each pack gets a new private bare
  quarantine with an explicit environment, empty templates, disabled
  hooks and protocols, and no alternates, inherited config or tracing.
  Git verifies the pack checksum and resolves internal deltas. Check
  the complete graph on a full read. On a scoped read the outer client
  joins the returned frames to the sealed prefix and checks exact closure,
  direct ancestry and the absence of duplicates before accepting the tip. All subprocesses and temporary repositories close before use
  of the returned in-memory stream.
- Scoped publication reuses the authenticated parent closure of the
  current observation. The generic publication path downloads the
  exact parent closure independently. Both recheck the parent before
  dispatch. Readback starts at the old parent so the service must
  supply the actual candidate bytes. Reject
  deltas in the outgoing pack, repeated old objects, omissions and
  unreachable objects. Recompute the proposed commit IDs using
  `outergit.CommitID`. Send the inspected pack with one explicit
  old-ID/new-ID/ref command, using all zeros only for creation. Require
  exact unpack and ref success. After the required status flush, accept
  EOF or one additional GitHub flush followed by EOF. This exception
  applies only to successful updates. Empty probes, reads and failed
  updates retain their original framing. The client still requires
  independent readback. This assumes a server that enforces the
  old ID atomically. The CAS covers only the named ref.
- Per call the deadline is 60 seconds or the caller's shorter deadline.
  Limits are 8 KiB per control packet, 97.5 MiB per pack, 4,096 objects,
  512 commits and 96 MiB of expanded object data per page or pack,
  32 MiB per blob, 2,048
  bytes per tree and 512 bytes per commit. The controller places incoming
  and outgoing pack databases in its private per-operation workspace
  under the encrypted home. A missing or replaced workspace stops the
  operation. The SSH control socket and standalone transport tests still
  use `/private/tmp` or `/tmp`. Storage, subprocesses and memory copies cost extra.
  These limits do not provide an OS resource sandbox or secure erasure.
  A crash may leave a quarantine behind.

## Local verification

Run `go test -race ./internal/encrypted/githubgit` and
`go vet ./internal/encrypted/githubgit` on a supported host. Tests use
opaque synthetic envelopes, Git services on disposable bare repositories,
scripted protocol peers, an authenticated loopback TLS Git backend and
an inert Unix socket for inspecting the SSH command. They make no external
connections. They exercise the
transport directly for a data root and child, and the original outergit
client for the authorization, release, update and independent receive
sequence. Loopback proxy tests cover both schemes, denied tunnels,
certificate failures, stale updates and the absence of credentials on
CONNECT. The optional [public route probe](../../../tools/scoped/README.md#checking-a-host-approved-proxy)
requires a separate test build and explicit runtime opt-in.
Use a dedicated synthetic destination to verify actual GitHub behavior
and cryptographic end-to-end recovery separately.
