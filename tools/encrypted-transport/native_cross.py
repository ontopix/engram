"""One fresh synthetic story on stdout. Its opener identity goes only to pipe 3."""

import argparse
import fcntl
import os
from pathlib import Path
import re
import resource
import stat
import sys
import tempfile

import git_samples
import native
from primitives import Rejected, require
from samples import STORIES, build, signers
from vectors import dump, encode


# Only these regular blobs from the versioned examples/minimal tree at
# 76ac8a1 are eligible. Never enumerate or open files in a checkout.
EXAMPLE = {
    ".engram/root.yaml": "c6af13363ac2fcd50e3c7296ae6f5775c222aaf2",
    ".engram/schemas/note@v1.md": "068f3ecbaa622eba69410ec20a83148978387d80",
    "README.md": "8f88af58759d4628c77538b6a64ed36a985c9d13",
    "topics/README.md": "29249cdadb9e7b11f4c01127b30426e2765c895f",
    "topics/derived-state.md": "d36d3f120357adaf876ea4eb15483244934995d0",
    "topics/why-files.md": "27ee60e84d7ed05ccca6ffe240ed8a04817c33f5",
}
EDITORIAL = "topics/why-files.md"
PIPE = 3


def minimal():
    """Pin paths, modes and IDs before reading any blob, even in a linked worktree."""
    project = "--git-dir=" + str(Path(__file__).resolve().parents[2] / ".git")
    expected = b"".join(f"100644 blob {oid}\t{name}\0".encode()
                        for name, oid in sorted(EXAMPLE.items()))
    with git_samples.repository("sha1") as git:
        require(git(project, "ls-tree", "-r", "-z", "HEAD:examples/minimal") == expected,
                "example-tree")
        return {name: git(project, "cat-file", "blob", oid) for name, oid in EXAMPLE.items()}


def minimal_ranges(fmt):
    files = minimal()
    fixed = {}

    def tree_at(git, revision):
        # The index belongs to the new disposable bare source. Populate all six
        # paths explicitly, rehashing the fixed blobs in the chosen inner format.
        if not fixed:
            fixed.update((name, git_samples.blob(git, raw)) for name, raw in files.items()
                         if name != EDITORIAL)
        body = files[EDITORIAL] + f"\nSynthetic transport revision I{revision}.\n".encode()
        entries = {**fixed, EDITORIAL: git_samples.blob(git, body)}
        rows = b"".join(b"100644 " + oid + b"\t" + path.encode() + b"\0"
                        for path, oid in sorted(entries.items()))
        git("update-index", "-z", "--index-info", data=rows)
        return git("write-tree")

    return git_samples.ranges(fmt, tree_at)


def check_pipe():
    """Reject missing, shared or non-writable descriptors before starting any helper."""
    try:
        os.set_inheritable(PIPE, False)
        info = os.fstat(PIPE)
        require(stat.S_ISFIFO(info.st_mode)
                and fcntl.fcntl(PIPE, fcntl.F_GETFL) & os.O_ACCMODE == os.O_WRONLY,
                "identity-pipe")
        for fd in (0, 1, 2):
            require(not os.path.samestat(info, os.fstat(fd)), "identity-pipe")
        # A single 77-byte write is atomic within PIPE_BUF. Refuse a full pipe.
        os.set_blocking(PIPE, False)
    except OSError:
        raise Rejected("identity-pipe") from None


def generate(provider, story):
    _, inner, _, steps = STORIES[story]
    ranges = minimal_ranges(inner)
    codec = native.Native(provider)
    with signers() as (public, sign):
        require(len(set(public.values())) == len(public), "independent-signers")
        binding, frames, clear = build(story, public, sign, ranges, codec)

    # Both stories end with a single writer and the offline custodian. Reopen
    # every directory and data record using only the final writer's ring.
    writer = steps[-1]
    expected, directories, packages = native.readback(
        codec, binding, frames, clear, ranges, writer, 2)
    opener = codec.recipients[writer]
    last_policy = max(map(int, directories)) - 1
    member = f"member {opener} writer {public[writer].hex()}".encode()
    require(member in clear[last_policy].splitlines(), "final-writer")
    result = dump(dict(channel=binding.channel, ref=binding.ref, outer=binding.outer, inner=inner,
                       signing_keys={name: key.hex() for name, key in public.items()},
                       frames=list(map(encode, frames)), expected=expected, opener=opener,
                       directory_sha256=directories, data_sha256=packages))
    marker = b"AGE-SECRET-KEY-"
    require(marker not in result and marker.hex().encode() not in result, "private-output")
    identity = codec.identities[writer].encode("ascii")
    require(re.fullmatch(rb"AGE-SECRET-KEY-PQ-1[A-Z0-9]{58}", identity), "opener")
    return result, identity


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--story", choices=list(STORIES), required=True)
    parser.add_argument("--age", required=True)
    parser.add_argument("--keygen", required=True)
    args = parser.parse_args()
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    check_pipe()
    try:
        with tempfile.TemporaryDirectory(prefix="draft2-cross-") as home:
            output, identity = generate(native.Provider(args, home), args.story)
        require(os.write(PIPE, identity) == 77, "identity-write")
    finally:
        os.close(PIPE)
    # Complete the short private stream before the potentially large JSON write.
    sys.stdout.buffer.write(output)


if __name__ == "__main__":
    try:
        main()
    except Rejected as error:
        sys.exit("Rejected: " + str(error))
    except (OSError, ValueError, KeyError, IndexError, RuntimeError):
        sys.exit("Rejected: native-cross")
