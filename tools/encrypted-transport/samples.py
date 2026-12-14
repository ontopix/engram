"""Section 8 and a separate failed admission / full handover history."""

from contextlib import ExitStack, contextmanager
from dataclasses import dataclass

import git_samples
from primitives import Signer, digest, require, verifies
from verify import Binding, audit, keyring


TARGET = "8d1edccc50170f8792ad17a816f498642a8e20ea66e24cbe42ba0829d6cacfc7"
DEADLINE = 2000000000
EXPIRES = 2100000000
ACTORS = ("north", "south", "r", "east", "new-r", "epoch1", "epoch2", "epoch3", "discarded")
WRITERS = ("north", "east")


@dataclass(frozen=True)
class Policy:
    epoch: int
    writer: str = "north"
    recovery: str = "r"
    reader: str = ""
    abandoned: bool = False


# A string indicates a publication by that writer. A Policy always starts
# with A. The abandoned target has no corresponding P anywhere in this line.
STORIES = {
    "worked": ("sha256", "sha1", "0123456789abcdef" * 2, (
        Policy(1), "north", Policy(1, reader="south"), "north", Policy(2), "north")),
    "handover": ("sha1", "sha256", "fedcba9876543210" * 2, (
        Policy(1), "north", Policy(1, reader="south", abandoned=True),
        Policy(2, abandoned=True), Policy(2), "north",
        Policy(3, writer="east", recovery="new-r"), "east")),
}


def text(*lines):
    return ("\n".join(lines) + "\n").encode("ascii")


def file_lines(files):
    return b"".join(text(f"file {name} {len(blob)} {digest(blob)}")
                    for name, blob in sorted(files.items()))


def directory(channel, revision, policy, recipients, keys):
    members = [(recipients[policy.writer], "writer", keys[policy.writer].hex())]
    if policy.reader:
        members.append((recipients[policy.reader], "reader", "-"))
    members.sort(key=lambda m: digest(m[0].encode()))
    epoch = policy.epoch
    key = "discarded" if policy.abandoned and epoch > 1 else "epoch" + str(epoch)
    return text("engram-access/v1-draft.2", f"channel {channel}", f"revision {revision}",
                f"epoch {epoch}", f"recipient {recipients[key]}",
                f"expires {EXPIRES}", f"recovery {recipients[policy.recovery]}",
                f"members {len(members)}", *("member " + " ".join(m) for m in members))


def ring(channel, revision, epoch, identities):
    return text("engram-keyring/v1-draft.2", f"channel {channel}", f"revision {revision}",
                f"epoch {epoch}", *(f"key {i} {identities[i]}" for i in range(1, epoch + 1)))


class Opaque:
    """Explicit test doubles. These bytes provide no encryption or recipient proof."""

    recipients = {name: "test-" + name for name in ACTORS}

    def policy(self, channel, revision, proposal, raw):
        if revision == 1:
            return {"access.age": b"abc", "keys.age": b"xyz"}
        # Include the directory digest so different proposals get different targets.
        return {"access.age": b"opaque-access-" + digest(raw).encode(),
                "keys.age": f"opaque-keys-{revision}-{proposal.epoch}".encode()}

    def data(self, epoch, raw):
        return b"opaque-data-" + digest(raw).encode()


@contextmanager
def signers():
    with ExitStack() as stack:
        secrets = {}
        for role in ("admin", *WRITERS):
            secrets[role] = Signer()
            stack.callback(secrets[role].close)
        yield ({name: signer.public for name, signer in secrets.items()},
               lambda role, i, raw: secrets[role].sign(raw))


def build(story, public, sign, ranges, codec):
    outer, inner, channel, steps = STORIES[story]
    binding = Binding(channel, "refs/heads/synthetic", outer, public["admin"])
    frames, clear = [], {}
    revision = epoch = data_count = 0
    active = "-"

    def append(kind, author, payload, target="-", deadline="-"):
        parent = frames[-1].oid if frames else "-"
        previous = frames[-1].record_id if frames else "-"
        raw = text("engram-encrypted-git/v1-draft.2", f"channel {channel}",
                   f"ref {binding.ref.encode().hex()}", f"outer {outer}",
                   f"sequence {len(frames) + 1}", f"parent {parent}", f"previous {previous}",
                   f"kind {kind}", f"revision {revision}", f"epoch {epoch}", f"policy {active}",
                   f"target {target}", f"deadline {deadline}", f"files {len(payload)}")
        raw += file_lines(payload)
        signature = sign(author, len(frames), raw)
        require(verifies(public[author], raw, signature), "detached-signature")
        frames.append(git_samples.frame(git, raw, signature, payload, parent))

    with git_samples.repository(outer) as git:
        for step in steps:
            if isinstance(step, Policy):
                raw = directory(channel, revision + 1, step, codec.recipients, public)
                payload = codec.policy(channel, revision + 1, step, raw)
                target = digest(file_lines(payload))
                # Nothing from the proposed payload is given to Git for A.
                append("authorize", "admin", {}, target, DEADLINE)
                if step.abandoned:
                    continue
                revision += 1
                epoch = step.epoch
                clear[len(frames)] = raw
                append("policy", "admin", payload)
                active = frames[-1].record_id
            else:
                base, tip, bundle = ranges[data_count]
                data_count += 1
                header = text("engram-data/v1-draft.2", f"channel {channel}", f"policy {active}",
                              f"writer {digest(public[step])}", f"operation {data_count:032x}",
                              f"inner {inner}", f"base {base}", f"tip {tip}",
                              f"bundle {len(bundle)} {digest(bundle)}", "")
                clear[len(frames)] = header + bundle
                append("data", step, {"parts/00000000": codec.data(epoch, header + bundle)})
    return binding, frames, clear


def framing(binding, frames, clear, ranges):
    def open_policy(parsed):
        latest = next(r for r in reversed(parsed) if r["kind"] == "policy")
        # Only symbolic tokens ever enter the framing harness. Never serialize
        # a ring, including when generating fresh detached signatures.
        identities = {i: f"TOKEN{i}" for i in range(1, latest["epoch"] + 1)}
        lookup = {v: f"test-epoch{k}" for k, v in identities.items()}
        raw = ring(binding.channel, latest["revision"], latest["epoch"], identities)
        epochs = keyring(raw, latest, lookup.__getitem__)
        return epochs, set(Opaque.recipients.values()), clear.__getitem__

    return audit(frames, binding, open_policy, clear.__getitem__, [b for _, _, b in ranges])
