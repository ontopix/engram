"""Run a fixed set of disposable encrypted transport tests and print a redacted result."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]
PACKAGE = "github.com/ontopix/engram/internal/encrypted/cloneflow"
CASES = {
    "cutover": ("TestE8CutoverPlaintext",
                "TestE8CutoverPlaintext/sha1-in-sha256", "TestE8CutoverPlaintext/sha256-in-sha1"),
    "pilot": ("TestPilotSharedHistory", "TestPilotDivergentViews"),
    "budget": ("TestBudgetEncryptedTransport",),
    "replacement": ("TestReplacementExpiredRoot",
                    "TestReplacementExpiredRoot/single", "TestReplacementExpiredRoot/segmented",
                    "TestReplacementExpiredRoot/unconfirmed"),
}


def results(lines, expected):
    """Require each requested test, its named subtests and the package to finish successfully."""
    started, passed = set(), set()
    complete = False
    for line in lines:
        event = json.loads(line)
        if not isinstance(event, dict) or event.get("Package") != PACKAGE or complete:
            return False
        action, name = event.get("Action"), event.get("Test")
        if action in ("fail", "skip", "build-fail"):
            return False
        if name is None and action == "pass":
            complete = True
        if name in expected:
            if action == "run":
                if name in started:
                    return False
                started.add(name)
            elif action == "pass":
                if name not in started or name in passed:
                    return False
                passed.add(name)
    return complete and passed == set(expected)


def run(case):
    if os.environ.get("ENGRAM_TEST_NATIVE_CROSS") != "1" or not all(
        os.environ.get(k) for k in ("ENGRAM_TEST_AGE_DIR", "ENGRAM_ED25519_LAB_HELPER", "ENGRAM_ED25519_LAB_SHA256")
    ):
        return False
    expected = CASES[case]
    pattern = "^(" + "|".join(name for name in expected if "/" not in name) + ")$"
    env = dict(os.environ, GOPROXY="off", GOWORK="off", GOENV="off", GOFLAGS="", GOTOOLCHAIN="local")
    # Keep test output, provider diagnostics and build paths out of the report.
    # A runner failure is never a successful rehearsal, even after a PASS line.
    proc = subprocess.run(
        ["go", "test", "-json", "-tags=ed25519lab", "-race", "-p", "1",
         "-count=1", "-timeout=45m", "-run", pattern, "./internal/encrypted/cloneflow"],
        cwd=ROOT, env=env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=False,
    )
    return proc.returncode == 0 and results(proc.stdout.splitlines(), expected)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=CASES)
    case = parser.parse_args().case
    try:
        ok = run(case)
    except (OSError, ValueError, TypeError):
        ok = False
    print(json.dumps({"case": case, "scope": "synthetic-local", "profile": "engram-encrypted-git/v1-draft.2",
                      "result": "pass" if ok else "incomplete"}))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
