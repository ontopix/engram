import contextlib
import io
import json
import os
import subprocess
import unittest
from unittest.mock import patch

import encrypted


def event(action, name=None):
    item = {"Package": encrypted.PACKAGE, "Action": action}
    if name:
        item["Test"] = name
    return json.dumps(item).encode()


def success(names):
    return [event("start"), *(event("run", name) for name in names),
            *(event("pass", name) for name in reversed(names)), event("pass")]


class EncryptedTest(unittest.TestCase):
    def test_require_named_cases_and_subtests(self):
        for names in encrypted.CASES.values():
            events = success(names)
            self.assertTrue(encrypted.results(events, names))
            for partial in ([], success(names[:-1]), events[:-1], events + events, [event("run", names[0])] + events,
                            [event("pass", names[0])] + events, [b'{"Package":"other","Action":"pass"}'] + events,
                            [event("skip", names[0] + "/negative")] + events, [event("fail")] + events):
                self.assertFalse(encrypted.results(partial, names))

    def test_no_opt_in(self):
        with patch.dict(os.environ, {}, clear=True), patch("subprocess.run") as run:
            self.assertFalse(encrypted.run("pilot"))
            run.assert_not_called()

    def test_only_fixed_output_even_on_error(self):
        secret = "PRIVATE-MARKER"
        output = json.dumps({"Package": encrypted.PACKAGE, "Action": "output", "Output": secret}).encode()
        good = b"\n".join([output] + success(encrypted.CASES["pilot"]))
        env = dict(ENGRAM_TEST_NATIVE_CROSS="1", ENGRAM_TEST_AGE_DIR=secret,
                   ENGRAM_ED25519_LAB_HELPER=secret, ENGRAM_ED25519_LAB_SHA256=secret)
        for status, data, expected in ((0, good, 0), (1, good, 1), (0, b"PRIVATE-MARKER", 1)):
            proc = subprocess.CompletedProcess([], status, stdout=data, stderr=secret.encode())
            out = io.StringIO()
            with patch.dict(os.environ, env, clear=True), patch("subprocess.run", return_value=proc), \
                    patch("sys.argv", ["encrypted.py", "pilot"]), contextlib.redirect_stdout(out):
                self.assertEqual(encrypted.main(), expected)
            self.assertNotIn(secret, out.getvalue())
            self.assertEqual(json.loads(out.getvalue())["result"], "pass" if expected == 0 else "incomplete")


if __name__ == "__main__":
    unittest.main()
