"""Cross-process contract tests. Supply both verified paths to run real encryption."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import resource
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import git_samples
import native
import native_cross
from primitives import Rejected, digest
from vectors import decode
from verify import Binding, walk


HERE = Path(__file__).resolve().parent
TOOLS = None

# Only a descriptor number crosses argv in this adapter. Map it in a separate
# process so the runner's own fd 3 (if any) remains untouched.
EXEC = """
import os, sys
fd = int(sys.argv[1])
if fd != 3:
    os.dup2(fd, 3)
    if fd > 2:
        os.close(fd)
os.set_inheritable(3, True)
os.execv(sys.executable, [sys.executable, "-B", "native_cross.py", *sys.argv[2:]])
"""


def launch(fd=None, story="worked", tools=None):
    cmd = [sys.executable, "-B"]
    if fd is None:
        cmd.append("native_cross.py")
    else:
        cmd.extend(["-c", EXEC, str(fd)])
    cmd.extend(["--story", story, "--age", tools.age if tools else "/missing",
                "--keygen", tools.keygen if tools else "/missing"])
    passed = (fd,) if fd is not None and fd > 2 else ()
    return subprocess.run(cmd, cwd=HERE, stdin=subprocess.DEVNULL, capture_output=True,
                          timeout=120, pass_fds=passed)


def receive(story, tools):
    read, write = os.pipe()
    with os.fdopen(read, "rb") as stream:
        try:
            child = launch(write, story, tools)
        finally:
            os.close(write)
        return child, stream.read(78)


class SourceTests(unittest.TestCase):
    def test_require_exact_regular_tree_before_blob_reads(self):
        listing = b"".join(f"100644 blob {oid}\t{name}\0".encode()
                           for name, oid in sorted(native_cross.EXAMPLE.items()))
        for bad in (listing.replace(b"100644", b"120000", 1),
                    listing.replace(b"topics/", b"other/", 1),
                    listing.replace(b"blob ", b"blob 0", 1),
                    listing + b"100644 blob extra\textra\0"):
            with patch.object(git_samples, "repository") as repository:
                git = repository.return_value.__enter__.return_value
                git.return_value = bad
                with self.assertRaisesRegex(Rejected, "example-tree"):
                    native_cross.minimal()
                self.assertEqual(git.call_count, 1)


class PipeTests(unittest.TestCase):
    def assert_rejected(self, fd=None):
        child = launch(fd)
        self.assertNotEqual(child.returncode, 0)
        self.assertFalse(child.stdout)
        self.assertTrue(child.stderr == b"Rejected: identity-pipe\n")

    def test_absent_or_aliased(self):
        for fd in (None, 1, 2):
            with self.subTest(fd=fd):
                self.assert_rejected(fd)

    def test_file_device_terminal_and_read_end(self):
        with tempfile.TemporaryFile() as output:
            self.assert_rejected(output.fileno())
            self.assertEqual(os.fstat(output.fileno()).st_size, 0)
        with open(os.devnull, "wb") as device:
            self.assert_rejected(device.fileno())
        for pair in (os.pipe, os.openpty):
            first, second = pair()
            try:
                self.assert_rejected(first)
            finally:
                os.close(first)
                os.close(second)

    def test_missing_provider_sends_nothing(self):
        child, private = receive("worked", None)
        self.assertNotEqual(child.returncode, 0)
        self.assertFalse(private or child.stdout)
        self.assertTrue(child.stderr == b"Rejected: provider\n")

    def test_pipe_closed_across_exec_even_without_close_fds(self):
        code = """
import os, sys
from native_cross import check_pipe
read, write = os.pipe()
os.dup2(write, 3)
if write != 3:
    os.close(write)
check_pipe()
probe = '''
import os
try:
    os.fstat(3)
except OSError:
    raise SystemExit(0)
raise SystemExit(1)
'''
os.execv(sys.executable, [sys.executable, "-B", "-c", probe])
"""
        subprocess.run([sys.executable, "-B", "-c", code], cwd=HERE, check=True)


def check_snapshots(case, inner, bundles):
    base = native_cross.minimal()
    with git_samples.repository(inner) as sink:
        for i, (tip, bundle) in enumerate(bundles):
            sink("bundle", "unbundle", "-", data=bundle)
            case.assertEqual(int(sink("rev-list", "--count", tip)), 6 + i)
        commits = sink("rev-list", "--reverse", "--parents", tip).splitlines()
        case.assertEqual(len(commits), 8)
        previous = []
        for i, line in enumerate(commits):
            commit, *parents = line.split()
            case.assertEqual(parents, previous)
            previous = [commit]
            if i >= 5:
                case.assertEqual(commit.decode(), bundles[i-5][0])
            entries = []
            for name, body in sorted(base.items()):
                if name == "topics/why-files.md":
                    body += f"\nSynthetic transport revision I{i}.\n".encode()
                oid = hashlib.new(inner, f"blob {len(body)}\0".encode() + body).hexdigest()
                entries.append(f"100644 blob {oid}\t{name}\0".encode())
            case.assertTrue(sink("ls-tree", "-r", "-z", commit) == b"".join(entries))
        sink("fsck", "--strict", "--no-reflogs", tip)


class CrossTests(unittest.TestCase):
    def check_story(self, story, role, policies, data):
        child, private = receive(story, TOOLS)
        self.assertEqual(child.returncode, 0)
        self.assertFalse(child.stderr)
        self.assertTrue(len(private) == 77 and b"\n" not in private)
        self.assertFalse(private in child.stdout or private.hex().encode() in child.stdout)
        result = json.loads(child.stdout)
        self.assertEqual(set(result), {"channel", "ref", "outer", "inner", "signing_keys",
                                       "frames", "expected", "opener", "directory_sha256",
                                       "data_sha256"})
        self.assertEqual(set(result["directory_sha256"]), set(map(str, policies)))
        self.assertEqual(set(result["data_sha256"]), set(map(str, data)))
        self.assertEqual(len(result["expected"]), data[-1])
        self.assertEqual(len(result["frames"]), data[-1])
        binding = Binding(result["channel"], result["ref"], result["outer"],
                          bytes.fromhex(result["signing_keys"]["admin"]))
        frames = list(map(decode, result["frames"]))
        records = walk(frames, binding)
        with tempfile.TemporaryDirectory(prefix="draft2-reader-") as home:
            provider = native.Provider(TOOLS, home)
            identity = private.decode("ascii")
            self.assertTrue(provider.derive(identity) == result["opener"])
            last = policies[-1] - 1
            opened = provider.decrypt(frames[last].payload["keys.age"], identity, 2)
            keys = {int(row.split()[1]): row.split()[2].decode("ascii")
                    for row in opened.splitlines()[4:]}
            bundles = []
            for seq in policies + data:
                key = keys[records[seq - 1]["epoch"]]
                if seq in policies:
                    raw = provider.decrypt(frames[seq-1].payload["access.age"], key, 1)
                    self.assertTrue(digest(raw) == result["directory_sha256"][str(seq)])
                    if seq == policies[-1]:
                        line = "member {} writer {}".format(result["opener"],
                                                            result["signing_keys"][role])
                        self.assertTrue(line.encode() in raw.splitlines())
                else:
                    raw = provider.decrypt(frames[seq-1].payload["parts/00000000"], key, 1)
                    self.assertTrue(digest(raw) == result["data_sha256"][str(seq)])
                    header, bundle = raw.split(b"\n\n", 1)
                    tip = next(line[4:].decode() for line in header.splitlines()
                               if line.startswith(b"tip "))
                    self.assertEqual(tip, result["expected"][seq-1]["inner_tip"])
                    bundles.append((tip, bundle))
            check_snapshots(self, result["inner"], bundles)

    def test_final_writer_can_recover_each_history(self):
        if TOOLS is None:
            self.skipTest("explicit verified age and keygen paths required")
        self.check_story("worked", "north", [2, 5, 8], [3, 6, 9])
        self.check_story("handover", "east", [2, 7, 10], [3, 8, 11])


if __name__ == "__main__":
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--age", required=True)
    parser.add_argument("--keygen", required=True)
    TOOLS = parser.parse_args()
    unittest.main(argv=[sys.argv[0]], verbosity=2)
