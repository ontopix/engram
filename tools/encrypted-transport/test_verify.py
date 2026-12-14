"""Portable byte fixtures, key checks, historical validation and local budgets."""

from dataclasses import replace
import unittest

import native
from primitives import L, Rejected, Unavailable, digest, point, verifies
from samples import TARGET, file_lines, framing, ring
from vectors import CORPUS, HERE, compare, decode, inputs, load
from verify import (CONTROL, KIB, MAX_INT, PART, audit, bundle_header, keyring,
                    number, parse_record, refname, walk)


class EncodingTests(unittest.TestCase):
    # RFC 8032 section 7.1, TEST 1. Only public inputs are retained.
    public = bytes.fromhex("d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a")
    signature = bytes.fromhex(
        "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e06522490155"
        "5fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b")

    def test_public_point_encoding_without_a_signature(self):
        self.assertEqual(point(self.public), self.public)
        for key in (bytes(31), bytes(33), bytes(32), b"\x01" + bytes(31),
                    b"\x01" + bytes(30) + b"\x80", (2).to_bytes(32, "little"),
                    (2**255 - 19).to_bytes(32, "little"), b"\xff" * 32):
            with self.assertRaisesRegex(Rejected, "ed25519-point"):
                point(key)

    def test_pure_signature_known_answer_and_wrong_message(self):
        self.assertTrue(verifies(self.public, b"", self.signature))
        self.assertFalse(verifies(self.public, b"\n", self.signature))
        with self.assertRaisesRegex(Rejected, "signature-size"):
            verifies(self.public, b"", self.signature[:-1])

    def test_r_and_s_encoding(self):
        for r in (bytes(32), b"\xff" * 32, (2).to_bytes(32, "little")):
            with self.assertRaisesRegex(Rejected, "ed25519-point"):
                verifies(self.public, b"", r + self.signature[32:])
        for s in (L, L + int.from_bytes(self.signature[32:], "little"), 2**256 - 1):
            with self.assertRaisesRegex(Rejected, "ed25519-scalar"):
                verifies(self.public, b"", self.signature[:32] + s.to_bytes(32, "little"))

    def test_residual_torsion_cannot_pass(self):
        # mostly-harmless/ed25519vectors@30a2d7243a94, lines 3341-3348.
        # LowOrderComponentR + LowOrderResidue. Cofactor-only acceptance is unsafe here.
        key = bytes.fromhex("ef75b20e7540e3dff77404193652ba2bd13df99c1508eee1515e27ae25f28076")
        sig = bytes.fromhex(
            "5ae36d433a7bd0efb150b6b04610d1986e3044c46b6ad69bae17aaf76b608d21"
            "ea39aade62156e47595f4f097e298cb896fe151cce78203e274a37d81676d10c")
        point(key)
        with self.assertRaisesRegex(Rejected, "ed25519-point"):
            verifies(key, b"use ristretto255 9", sig)

    def test_known_provider_limitation_mixed_order_without_residue(self):
        # Same corpus, lines 5223-5230. Both points carry a low-order
        # component, but the equation has no low-order residue. Document
        # this as a provider restriction, never a draft-invalid vector.
        key = bytes.fromhex("eca00a6a1b1f522ff2217691059915b097b73bc69bef396c36ddcd559b79e2b0")
        sig = bytes.fromhex(
            "b797b156efcd45a4e2454d2fd0b21438b3ccd80d4c7fd1d1b2c8e55bd4ed4a94"
            "e9b7cf1e350cd785cce13fc14bc3451e2f8197068e926d9bf4a6b13021303004")
        with self.assertRaisesRegex(Rejected, "ed25519-point"):
            verifies(key, b"use ristretto255 4", sig)


class FramingTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.corpus = load(CORPUS)
        cls.worked = cls.corpus["stories"]["worked"]
        cls.binding, cls.clear, cls.ranges = inputs(cls.worked)
        cls.frames = list(map(decode, cls.worked["frames"]))

    def test_target_exact_bytes_and_no_age_claim(self):
        lines = file_lines({"keys.age": b"xyz", "access.age": b"abc"})
        self.assertEqual(lines, self.corpus["target_lines"].encode())
        self.assertEqual(TARGET, digest(lines))
        self.assertEqual(TARGET, parse_record(self.frames[1].record)["commitment"])
        self.assertNotEqual(TARGET, digest(lines.rstrip()))
        for blob in (b"abc", b"xyz", b"-----BEGIN AGE ENCRYPTED FILE-----"):
            with self.assertRaises(Rejected):
                native.envelope(blob, 1)

    def test_history_and_expected_access(self):
        for story in self.corpus["stories"].values():
            compare(story, story["frames"])
        report = framing(self.binding, self.frames, self.clear, self.ranges)
        nr = ["test-north", "test-r"]
        self.assertEqual([r["access"] for r in report], [[]] + [nr]*3 + [nr+["test-south"]]*3 + [nr]*2)
        self.assertEqual([r["pending"] for r in report], [True, False, False]*3)
        tips = [r["inner_tip"] for r in report]
        self.assertEqual(tips, ["-"]*2 + [tips[2]]*3 + [tips[5]]*3 + [tips[8]])
        self.assertEqual(len(set(tips)), 4)
        handover = self.corpus["stories"]["handover"]["expected"]
        self.assertEqual([r["epoch"] for r in handover], [0,1,1,1,1,1,2,2,2,3,3])
        self.assertEqual(handover[-1]["access"], ["test-east", "test-new-r"])

    def test_portable_negatives(self):
        for seq, field, before, after, category in load(HERE / "negative.json"):
            with self.subTest(sequence=seq, field=field, expected=category):
                frames, clear = list(self.frames), dict(self.clear)
                i = seq - 1
                raw = clear[i] if field == "clear" else getattr(frames[i], field)
                self.assertIn(before.encode(), raw)
                bad = raw.replace(before.encode(), after.encode(), 1)
                if field == "clear":
                    clear[i] = bad
                else:
                    frames[i] = replace(frames[i], **{field: bad})
                with self.assertRaisesRegex(Rejected, "^" + category + "$"):
                    framing(self.binding, frames, clear, self.ranges)

    def test_pending_and_genesis_pair(self):
        for stop in (1, 4, 7):
            report = framing(self.binding, self.frames[:stop], self.clear, self.ranges)
            self.assertTrue(report[-1]["pending"])
        with self.assertRaisesRegex(Rejected, "genesis-pair"):
            walk(self.frames[:2], self.binding)
        for invalid in ([], self.frames[1:], self.frames[:3]+self.frames[4:]):
            with self.assertRaises(Rejected):
                walk(invalid, self.binding)
        with self.assertRaises(Unavailable):
            walk([self.frames[0]] * 129, self.binding)

    def test_payload_and_identity_tampering(self):
        p = self.frames[1]
        for bad in (replace(p, payload=dict(p.payload, extra=b"x")),
                    replace(p, payload={**p.payload, "keys.age": b"abc"}),
                    replace(p, record_id="f"*64), replace(p, oid="f"*64)):
            with self.assertRaises(Rejected):
                walk([self.frames[0], bad, self.frames[2]], self.binding)
        with self.assertRaisesRegex(Rejected, "administrator"):
            walk(self.frames, replace(self.binding, admin=EncodingTests.public))

    def test_comparison_takes_no_binding_from_candidate(self):
        for extra in (dict(admin=EncodingTests.public.hex()), dict(oid="f"*64),
                      dict(signature="A"*128)):
            candidate = list(self.worked["frames"])
            candidate[0] = dict(candidate[0], **extra)
            with self.assertRaises(Rejected):
                compare(self.worked, candidate)

    def test_all_admin_signatures_before_open(self):
        def forbidden(*args):
            self.fail("unexpected plaintext access")
        corrupt = self.frames[:]
        corrupt[-2] = replace(corrupt[-2], signature=bytes(64))
        with self.assertRaises(Rejected):
            audit(corrupt, self.binding, forbidden, forbidden, [])

    def test_bounds_without_large_blobs(self):
        self.assertEqual(number(str(MAX_INT)), MAX_INT)
        for bad in ("-1", "+1", "00", "1.0", "9"*20):
            with self.assertRaises(Rejected):
                number(bad)
        ref = b"refs/heads/".ljust(1024, b"r")
        refname(ref.hex())
        for bad in (ref+b"x", b"refs/heads/a.lock", b"refs/heads/../x", b"refs/heads/\xff"):
            with self.assertRaisesRegex(Rejected, "ref"):
                refname(bad.hex())
        raw = self.frames[0].record
        parse_record(raw.replace(b"epoch 0", b"epoch 4096"))
        with self.assertRaisesRegex(Rejected, "text-size"):
            parse_record(raw.ljust(64*KIB+1))
        control = self.frames[1].record.replace(b"age 3 ", f"age {CONTROL} ".encode())
        parse_record(control)
        prefix = self.frames[2].record.split(b"\nfiles ")[0]
        rows = [f"file parts/{i:08d} {PART} {'a'*64}\n".encode() for i in range(32)]
        maximum = prefix + b"\nfiles 32\n" + b"".join(rows)
        parse_record(maximum)
        for bad in (maximum.replace(str(PART).encode(), b"1", 1),
                    maximum.replace(str(PART).encode(), str(PART+1).encode(), 1),
                    maximum.replace(b"00000031 ", b"00000030 ")):
            with self.assertRaises(Rejected):
                parse_record(bad)
        oversize = {**self.clear, 2: b"a"*4095 + b"\n\n"}
        with self.assertRaisesRegex(Rejected, "header-size"):
            framing(self.binding, self.frames, oversize, self.ranges)

    def test_bundle_capabilities_and_prerequisite(self):
        base, tip = [line.split()[1].decode() for line in self.clear[5].split(b"\n")
                     if line.startswith((b"base ", b"tip "))]
        bundle = self.ranges[1][2]
        for bad in (bundle.replace(b"@object", b"@filter\n@object"),
                    bundle.replace(b"-"+base.encode(), b"-"+tip.encode()),
                    bundle.replace(b"refs/heads/engram", b"refs/heads/other"),
                    bundle + b"x", bundle[:-1]):
            with self.assertRaises(Rejected):
                bundle_header(bad, "sha1", base, tip)

    def test_ring_order_completeness_and_epoch_limit(self):
        r = parse_record(self.frames[7].record)
        raw = ring(r["channel"], 3, 2, {1: "FIRST", 2: "SECOND"})
        keyring(raw, r, str.lower)
        for bad in (raw.replace(b"draft.2", b"draft.1"), raw.replace(b"2 SECOND", b"1 SECOND"),
                    raw.replace(b"SECOND", b"FIRST"), raw.replace(b"key 1 FIRST\n", b""),
                    raw.replace(b"FIRST", b"first")):
            with self.assertRaises(Rejected):
                keyring(bad, r, str.lower)
        raw = ring(r["channel"], 3, 4096, {i: str(i) for i in range(1, 4097)})
        self.assertEqual(len(keyring(raw, dict(r, epoch=4096), str)), 4096)
