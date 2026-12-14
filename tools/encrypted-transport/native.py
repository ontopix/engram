"""Optional synthetic age probe. The caller must independently verify both tools."""

import argparse
import base64
from contextlib import contextmanager
import os
from pathlib import Path
import re
import resource
import secrets
import subprocess
import sys
import tempfile

import git_samples
from lifecycle import consume
from primitives import Rejected, Unavailable, digest, require
from samples import ACTORS, STORIES, build, ring, signers, text
from verify import CONTROL, audit, keyring


VERSION = "v1.4.0"
AGE_SHA256 = "07af3c9eb6db71ff3a59ab89a08fa7af08bd80bbf4d8295b1c5fe0a61de2dc81"
KEYGEN_SHA256 = "950cb06b5860ead929d6723d71e9aa126ff6a70f49ed3c7084a1e416dd78f152"


def canonical(token, size):
    require(len(token) == (size * 8 + 5) // 6 and re.fullmatch(rb"[A-Za-z0-9+/]+", token),
            "age-encoding")
    raw = base64.b64decode(token + b"=" * (-len(token) % 4), validate=True)
    require(base64.b64encode(raw).rstrip(b"=") == token, "age-encoding")


def envelope(data, count):
    """Gate the closed header shape only. Authentication belongs to age."""
    require(0 < count <= 257 and len(data) <= CONTROL, "native-budget")
    header = data.split(b"\n", 2 * count + 2)
    require(len(header) == 2 * count + 3 and header[0] == b"age-encryption.org/v1"
            and header[-2].startswith(b"--- ")
            and len(header[-1]) >= 32, "age-envelope")
    canonical(header[-2][4:], 32)
    seen = set()
    for i in range(count):
        kind, space, arg = header[2*i + 1].rpartition(b" ")
        require(space and kind == b"-> mlkem768x25519" and arg not in seen, "age-stanza")
        canonical(arg, 1120)
        canonical(header[2*i + 2], 32)
        seen.add(arg)


def binary(path, sha):
    path = Path(path)
    if (not path.is_absolute() or not path.is_file() or not os.access(path, os.X_OK)
            or not re.fullmatch("[0-9a-f]{64}", sha)):
        raise Unavailable("provider")
    if path != path.resolve(strict=True):
        raise Unavailable("provider-path")
    if path.stat().st_size > 64 * 1024 * 1024 or digest(path.read_bytes()) != sha:
        raise Unavailable("provider-pin")
    return path


@contextmanager
def private_pipe(data):
    # This focused probe needs at most three public recipients or one
    # identity. Refuse small pipe capacity instead of blocking on a write.
    require(0 < len(data) <= 3 * 1960, "native-budget")
    read, write = os.pipe()
    try:
        try:
            os.set_blocking(write, False)
            if os.write(write, data) != len(data):
                raise Unavailable("pipe-budget")
        finally:
            os.close(write)
        yield read
    finally:
        os.close(read)


def recipient_list(recipients):
    require(0 < len(recipients) <= 3 and len(set(recipients)) == len(recipients)
            and all(re.fullmatch("age1pq1[a-z0-9]{1952}", r) for r in recipients),
            "native-recipients")
    return ("\n".join(recipients) + "\n").encode()


class Provider:
    def __init__(self, args, home):
        self.home = home
        self.age = binary(args.age, AGE_SHA256)
        self.keygen = binary(args.keygen, KEYGEN_SHA256)
        for tool in (self.age, self.keygen):
            if self.run(tool, "--version").strip() != VERSION.encode("ascii"):
                raise Unavailable("provider-version")

    def run(self, tool, *args, data=b"", fds=(), negative=False):
        require(len(data) <= CONTROL, "native-budget")
        binary(tool, {self.age: AGE_SHA256, self.keygen: KEYGEN_SHA256}[tool])
        try:
            completed = subprocess.run(
                [tool, *args], input=data, pass_fds=fds, cwd=self.home, start_new_session=True,
                env=dict(HOME=self.home, TMPDIR=self.home, PATH="", LC_ALL="C"),
                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=10)
        except (OSError, subprocess.TimeoutExpired):
            raise Unavailable("provider-process") from None
        if negative:
            require(completed.returncode == 1, "expected-provider-refusal")
            return
        if completed.returncode != 0:
            raise Unavailable("provider-rejected")
        require(len(completed.stdout) <= CONTROL, "native-budget")
        return completed.stdout

    def derive(self, identity):
        require(re.fullmatch("AGE-SECRET-KEY-PQ-1[A-Z0-9]{58}", identity), "native-identity")
        result = self.run(self.keygen, "-y", data=identity.encode() + b"\n")
        require(re.fullmatch(rb"age1pq1[a-z0-9]{1952}\n", result), "native-recipient")
        return result[:-1].decode("ascii")

    def generate(self):
        lines = self.run(self.keygen, "-pq").decode("ascii").splitlines()
        keys = [line for line in lines if not line.startswith("#")]
        require(len(keys) == 1, "native-keygen")
        return keys[0], self.derive(keys[0])

    def seal(self, raw, recipients):
        with private_pipe(recipient_list(recipients)) as fd:
            sealed = self.run(self.age, "-e", "-R", f"/dev/fd/{fd}", data=raw, fds=(fd,))
        envelope(sealed, len(recipients))
        return sealed

    def decrypt(self, sealed, identity, count, negative=False):
        envelope(sealed, count)
        require(re.fullmatch("AGE-SECRET-KEY-PQ-1[A-Z0-9]{58}", identity), "native-identity")
        with private_pipe(identity.encode() + b"\n") as fd:
            return self.run(self.age, "-d", "-i", f"/dev/fd/{fd}", data=sealed,
                            fds=(fd,), negative=negative)


class Native:
    """One ephemeral example. Never serialize this object or a ring."""

    def __init__(self, provider):
        self.provider = provider
        self.identities, self.recipients = {}, {}
        for role in ACTORS:
            secret, public = provider.generate()
            self.identities[role], self.recipients[role] = secret, public
        require(len(set(self.recipients.values())) == len(ACTORS), "native-collision")

    def policy(self, channel, revision, proposal, raw):
        members = [proposal.writer, proposal.recovery]
        if proposal.reader:
            members.append(proposal.reader)
        epoch = proposal.epoch
        keys = {i: self.identities[f"epoch{i}"] for i in range(1, epoch + 1)}
        current = f"epoch{epoch}"
        if proposal.abandoned and epoch > 1:
            current = "discarded"
            keys[epoch] = self.identities[current]
        control = ring(channel, revision, epoch, keys)
        sealed = self.provider.seal(control, [self.recipients[m] for m in members])
        for member in members:
            require(self.provider.decrypt(sealed, self.identities[member], len(members))
                    == control, "native-ring")
        for member in set(("north", "south", "r", "east", "new-r", current)) - set(members):
            self.provider.decrypt(sealed, self.identities[member], len(members), negative=True)
        return {"keys.age": sealed,
                "access.age": self.provider.seal(raw, [self.recipients[current]])}

    def data(self, epoch, raw):
        return self.provider.seal(raw, [self.recipients[f"epoch{epoch}"]])


def proofs(codec, channel, policy, public, sign):
    consumed = set()
    for member, role, active in (("north", "writer", "-"), ("r", "recovery", "-"),
                                 ("south", "reader", policy)):
        recipient = codec.recipients[member]
        writer = public[member] if role == "writer" else None
        challenge = text("engram-enrollment/v1-draft.2", "channel " + channel,
                         "policy " + active, "role " + role, "recipient " + digest(recipient.encode()),
                         "writer " + (digest(writer) if writer else "-"),
                         "expires 600", "nonce " + secrets.token_hex(32))
        sealed = codec.provider.seal(challenge, [recipient])
        opened = codec.provider.decrypt(sealed, codec.identities[member], 1)
        require(opened == challenge, "challenge")
        response = text("engram-proof/v1-draft.2 " + digest(opened))
        if writer:
            response += sign(member, None, response)
        consume(challenge, response, channel, active, role, recipient, writer, 0, 1, consumed)


def readback(codec, binding, frames, clear, ranges, role, count):
    """Audit a complete prefix using only the opener and the latest ring."""
    provider = codec.provider
    keys, parsed = {}, []
    directories, packages = {}, {}

    def decrypt(i, name):
        sealed = frames[i].payload[name]
        epoch = parsed[i]["epoch"]
        raw = provider.decrypt(sealed, keys[epoch], 1)
        require(raw == clear[i], "native-plaintext")
        if name == "access.age":
            envelope(frames[i].payload["keys.age"], raw.count(b"\nmember ") + 1)
            directories[str(i + 1)] = digest(raw)
        else:
            packages[str(i + 1)] = digest(raw)
        return raw

    def open_policy(records):
        parsed.extend(records)
        i = max(i for i, r in enumerate(records) if r["kind"] == "policy")
        raw = provider.decrypt(frames[i].payload["keys.age"], codec.identities[role], count)

        def recover(identity):
            keys[len(keys) + 1] = identity
            return provider.derive(identity)

        recipients = keyring(raw, records[i], recover)
        for e, recipient in recipients.items():
            require(recipient == codec.recipients[f"epoch{e}"], "native-epoch")
        return recipients, set(codec.recipients.values()), lambda n: decrypt(n, "access.age")

    report = audit(frames, binding, open_policy, lambda n: decrypt(n, "parts/00000000"),
                   [b for _, _, b in ranges])
    require(codec.recipients[role] in report[-1]["access"], "native-access")
    return report, directories, packages


def exercise(provider, story):
    codec = Native(provider)
    ranges = git_samples.ranges(STORIES[story][1])
    with signers() as (public, sign):
        binding, frames, clear = build(story, public, sign, ranges, codec)
        if story == "worked":
            proofs(codec, binding.channel, frames[1].record_id, public, sign)
    # The latest ring alone must open the entire prefix, including for a
    # new reader and an incoming custodian without a continuing member.
    readers = ([(5, "south", 3), (9, "north", 2), (9, "r", 2)] if story == "worked"
               else [(8, "north", 2), (11, "east", 2), (11, "new-r", 2)])
    for stop, role, count in [(3, "north", 2)] + readers:
        report, _, _ = readback(codec, binding, frames[:stop], clear, ranges, role, count)

    epoch = report[-1]["epoch"]
    final = frames[-1].payload["parts/00000000"]
    for wrong in sorted({"epoch1", "discarded", "r", "south", f"epoch{epoch-1}"}):
        provider.decrypt(final, codec.identities[wrong], 1, negative=True)
    for bad in (final[:-1], final[:-1] + bytes([final[-1] ^ 1]), final + b"x"):
        provider.decrypt(bad, codec.identities[f"epoch{epoch}"], 1, negative=True)
    require(final != codec.data(epoch, clear[len(frames)-1]), "repeated-ciphertext")
    multi = codec.data(epoch, b"m" * 220000)
    provider.decrypt(multi[:-1], codec.identities[f"epoch{epoch}"], 1, negative=True)
    for dummy in (b"abc", b"xyz"):
        # Deliberately bypass the header gate only for these fixed negative controls.
        with private_pipe(codec.identities["north"].encode() + b"\n") as fd:
            provider.run(provider.age, "-d", "-i", f"/dev/fd/{fd}", fds=(fd,),
                         data=dummy, negative=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("age", "keygen"):
        parser.add_argument("--" + name, required=True)
    args = parser.parse_args()
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    with tempfile.TemporaryDirectory(prefix="draft2-native-") as home:
        provider = Provider(args, home)
        for story in STORIES:
            exercise(provider, story)
    print("Both synthetic histories passed the native age probe")


if __name__ == "__main__":
    try:
        main()
    except Rejected as error:
        sys.exit("Rejected: " + str(error))
    except (OSError, ValueError, KeyError, IndexError):
        sys.exit("Rejected: provider")
