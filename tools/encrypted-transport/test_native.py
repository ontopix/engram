"""Structural tests without an age executable. No encryption claims here."""

import base64
import os
from pathlib import Path
import tempfile
import unittest

from native import AGE_SHA256, binary, envelope, private_pipe, recipient_list
from primitives import Rejected, Unavailable
from verify import CONTROL


def token(value):
    return base64.b64encode(value).rstrip(b"=")


def dummy(count):
    prefix = b"age-encryption.org/v1\n"
    body = token(bytes(32))
    stanzas = [b"-> mlkem768x25519 " + token(i.to_bytes(1120, "big")) + b"\n" + body + b"\n"
               for i in range(count)]
    return prefix + b"".join(stanzas) + b"--- " + body + b"\n" + bytes(32)


class NativeGates(unittest.TestCase):
    def test_explicit_verified_binary_required(self):
        for path in ("age", "/missing", "/usr/bin/git"):
            with self.assertRaises(Unavailable):
                binary(path, AGE_SHA256)
        with tempfile.TemporaryDirectory() as home:
            link = Path(home) / "helper"
            link.symlink_to("/usr/bin/git")
            with self.assertRaisesRegex(Unavailable, "provider-path"):
                binary(link, AGE_SHA256)

    def test_exact_native_type_canonical_encoding_and_count(self):
        body = dummy(2)
        envelope(body, 2)
        envelope(dummy(257), 257)
        for count in (0, 1, 3, 258):
            with self.assertRaises(Rejected):
                envelope(body, count)
        first = body.split(b"\n")[1]
        second = body.split(b"\n")[3]
        for bad in (body.replace(second, first), body.replace(first, first + b"="),
                    body.replace(first, first[:-1] + b"B"), body[:-1],
                    body.replace(b"--- ", b"---  "), b"x" + body, body.ljust(CONTROL + 1)):
            with self.assertRaises(Rejected):
                envelope(bad, 2)
        for kind in (b"X25519", b"scrypt", b"ssh-ed25519", b"plugin", b"unknown"):
            with self.assertRaisesRegex(Rejected, "age-stanza"):
                envelope(body.replace(second, second.replace(b"mlkem768x25519", kind)), 2)

    def test_local_cap_and_private_pipe(self):
        with private_pipe(b"test") as fd:
            self.assertEqual(os.read(fd, 10), b"test")
            self.assertEqual(os.read(fd, 1), b"")
        with self.assertRaises(OSError):
            os.fstat(fd)
        with self.assertRaisesRegex(Rejected, "native-budget"):
            with private_pipe(bytes(3*1960 + 1)):
                self.fail("over budget")
        for recipients in ([], ["x"]*4, ["age1abc"], ["age1pq1" + "a"*1952]*2):
            with self.assertRaisesRegex(Rejected, "native-recipients"):
                recipient_list(recipients)
