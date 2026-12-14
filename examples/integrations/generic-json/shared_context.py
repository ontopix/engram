"""Bind bounded retrieval to one verified shared observation, fail closed."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--shared", action="store_true", help="use cached observation only")
    mode.add_argument("--refresh", action="store_true", help="allow a network observation")
    parser.add_argument("store")
    parser.add_argument("destination", help="independently authorized destination_id")
    parser.add_argument("query")
    parser.add_argument("reformulation")
    parser.add_argument("remote", nargs="*")
    args = parser.parse_args()
    if len(args.remote) > 2 or any(s.startswith("-") for s in args.remote):
        parser.error("expected [REMOTE [BRANCH]]")
    with tempfile.TemporaryDirectory(prefix="engram-context-") as tmp:
        snapshot = Path(tmp) / "snapshot"
        cmd = ["engram", "--format", "json", "--store", args.store, "shared", *args.remote,
               "--export", snapshot]
        if args.refresh:
            cmd.append("--refresh")
        result = subprocess.run(cmd, stdout=subprocess.PIPE)
        envelope = json.loads(result.stdout)
        if result.returncode:
            print(json.dumps(envelope), file=sys.stderr)
            return result.returncode
        proof = envelope["result"]
        commit = proof["read_commit"]
        if (envelope["outcome"] != "ok" or proof["recovery"] or
                proof["destination_id"] != args.destination or
                proof["refreshed"] != args.refresh or
                not proof["observed_at"] or not commit or commit != proof["observed_tip"]):
            raise ValueError("unverified observation or changed destination")
        # No credentials or host configuration pass into the reader.
        raw = subprocess.check_output(
            ["engram-reader", "-dir", snapshot, "-store", args.destination, "-commit", commit,
             "-query", args.query, "-reformulation", args.reformulation],
            env={"PATH": os.environ["PATH"], "LC_ALL": "C"})
        print(json.dumps({"shared": proof, "evidence": json.loads(raw)}, ensure_ascii=False))
        return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError, subprocess.CalledProcessError) as error:
        print(f"shared context unavailable: {error}", file=sys.stderr)
        sys.exit(2)
