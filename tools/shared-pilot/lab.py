"""Exercise two writers and an independent verifier on disposable local stores.

Run with Python 3 and a built CLI. Pass --peer for mixed-version coverage.
No host Git config, user store, remote URL or credential is needed.
"""
import argparse
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
GIT = shutil.which("git")
A_NOTE, B_NOTE = "topics/why-files.md", "topics/derived-state.md"


def require(condition, detail):
    if not condition:
        raise RuntimeError(detail)


def host(root):
    root.mkdir()
    (root / ".gitconfig").write_text("[user]\n    name = Lab\n    email = lab@example.test\n[commit]\n    gpgsign = false\n")
    return dict(PATH=os.environ["PATH"], HOME=str(root), XDG_CONFIG_HOME=str(root / "config"),
                XDG_DATA_HOME=str(root / "data"), GIT_CONFIG_NOSYSTEM="1",
                GIT_CONFIG_GLOBAL=str(root / ".gitconfig"), GIT_TERMINAL_PROMPT="0", LC_ALL="C",
                GIT_AUTHOR_NAME="Lab", GIT_AUTHOR_EMAIL="lab@example.test",
                GIT_COMMITTER_NAME="Lab", GIT_COMMITTER_EMAIL="lab@example.test")


def execute(env, *args):
    return subprocess.run(args, env=env, cwd=env["HOME"], capture_output=True,
                          text=True, timeout=180, check=True).stdout.strip()


def cli(binary, env, *args, status=0):
    proc = subprocess.run([binary, "--format", "json", *args], env=env, cwd=env["HOME"],
                          capture_output=True, text=True, timeout=180)
    report = json.loads(proc.stdout)
    require(proc.returncode == status == report["exit_status"] and not proc.stderr,
            (args, proc.returncode, report, proc.stderr))
    require(report["outcome"] == ["ok", "issues", "error", "indeterminate"][status], report)
    return report["result"]


def lost_reply(directory, applied):
    # Drop the response after dispatch. For the no-update case, model the
    # dispatch trace at the process boundary without touching the remote.
    # Also lose the immediate re-observation, so neither outcome is knowable.
    shim = directory / "git"
    shim.write_text("""#!/bin/sh
set -eu
real=%s
marker=%s
case " $* " in
  *' ls-remote '*) if test -f "$marker"; then exit 128; fi ;;
  *' push --porcelain '*)
    if test -f "$marker"; then exit 128; fi
    touch "$marker"
    for arg in "$@"; do
        case "$arg" in --force-with-lease=*) old=${arg##*:} ;; esac
        last=$arg
    done
    if test %s = yes; then "$real" "$@" >/dev/null; fi
    echo "packet: push> $old ${last%%:*} ${last#*:}" >&2
    exit 128 ;;
esac
exec "$real" "$@"
""" % (shlex.quote(GIT), shlex.quote(str(directory / "sent")), "yes" if applied else "no"))
    shim.chmod(0o700)


def check_context(directory, env, binary, reader, store, proof):
    # Execute only explicitly supplied trusted programs, next to a fresh export.
    programs = directory / "programs"
    programs.mkdir()
    (programs / "engram").symlink_to(binary)
    (programs / "engram-reader").symlink_to(reader)
    adapter = ROOT / "examples/integrations/generic-json/session-context.sh"
    env = dict(env, PATH=str(programs) + os.pathsep + env["PATH"])
    for mode in ["--shared", "--refresh"]:
        result = json.loads(execute(env, "sh", adapter, mode, store, proof["destination_id"],
                                    "lab-capture-1", "lab-peer-1", "origin", "main"))
        require(result["shared"]["read_commit"] == proof["read_commit"] ==
                result["evidence"]["host_commit"], "reader lost revision binding")
        paths = {e["path"] for e in result["evidence"]["evidence"]}
        require({A_NOTE, B_NOTE}.issubset(paths), ("missing shared record", paths))
    refused = subprocess.run(["sh", adapter, "--shared", store, "0" * 64, "private", "other"],
                             cwd=env["HOME"], env=env, capture_output=True, timeout=180)
    require(refused.returncode == 2 and not refused.stdout, "accepted wrong destination")


def run(directory, binary, peer, applied, baseline, reader):
    env_a, env_b, env_c = [host(directory / ("host-"+label)) for label in ("A", "B", "C")]
    seed, remote, a, b, c = [directory / name for name in ("seed", "remote.git", "a", "b", "c")]
    shutil.copytree(ROOT / "examples" / "minimal", seed)
    execute(env_c, GIT, "init", "--bare", "--initial-branch=main", remote)
    cli(binary, env_c, "init", seed)
    execute(env_c, GIT, "-C", seed, "remote", "add", "origin", remote.as_uri())
    cli(binary, env_c, "--store", seed, "push", "origin", "main")
    cli(binary, env_a, "clone", remote.as_uri(), a)
    cli(peer, env_b, "clone", remote.as_uri(), b)

    for env, checkout in [(env_a, a), (env_b, b)]:
        execute(env, GIT, "-C", checkout, "config", "user.name", "Lab")
        execute(env, GIT, "-C", checkout, "config", "user.email", "lab@example.test")

    def main(*args, **kwargs):
        return cli(binary, env_a, "--store", a, *args, **kwargs)

    def tip():
        return execute(env_c, GIT, "-C", remote, "rev-parse", "refs/heads/main")

    before = tip()
    if not baseline:
        acquired = main("shared")
        require(acquired["read_commit"] == before and not acquired["refreshed"], "offline acquisition")
        require(main("shared", "--refresh")["read_commit"] == before, "initial observation")
    operation = "lab-capture-1"
    with (a / A_NOTE).open("a") as out:
        out.write("\n" + operation + "\n")
    main("add", A_NOTE)
    local = main("commit", "--no-sync", "-m", operation)["commit"]
    require(before == tip() and local != before, "local acceptance changed remote")
    if not baseline:
        cached = main("shared")
        require(cached["read_commit"] == before and cached["publication"] == "unconfirmed", cached)
    with (b / B_NOTE).open("a") as out:
        out.write("\nlab-peer-1\n")
    cli(peer, env_b, "--store", b, "add", B_NOTE)
    cli(peer, env_b, "--store", b, "config", "sync", "grant", "origin", "main")
    sent = cli(peer, env_b, "--store", b, "commit", "-m", "Peer evidence")
    require(sent["sync"]["outcome"] == "ok" and sent["commit"] == tip(), sent)
    require(operation not in (b / A_NOTE).read_text(), "peer read private work")

    lost_reply(directory, applied)
    fault = dict(env_a, PATH=str(directory) + os.pathsep + env_a["PATH"])
    uncertain = cli(binary, fault, "--store", a, "sync", "origin", "main", status=3)
    require(uncertain["state"] == "indeterminate" and uncertain["remote_after"] is None and
            uncertain["replayed"] == 1 and uncertain["before"]["commit"] == local, uncertain)
    replayed = uncertain["after"]["commit"]
    require(replayed != local and (tip() == replayed) == applied, "inconsistent remote fixture")
    if not baseline:
        observed = main("shared", "--refresh")
        require(observed["read_commit"] == tip() and
                (observed["publication"] == "confirmed") == applied, observed)
    # Resume the same intent. Never issue another new or commit.
    resumed = main("sync")
    require(resumed["published"] == int(not applied) and tip() == replayed, resumed)
    cli(binary, env_c, "clone", remote.as_uri(), c)
    for client, env, path in [(binary, env_a, a), (peer, env_b, b), (binary, env_c, c)]:
        cli(client, env, "--store", path, "check", "--history")
    require((c / A_NOTE).read_text().count(operation) == 1 and
            (c / B_NOTE).read_text().count("lab-peer-1") == 1, "missing or duplicated capture")
    receipt = dict(operation=operation, applied=applied, original=local,
                   replayed=replayed, verified=tip(), retries=resumed["published"])
    if not baseline:
        proof = cli(binary, env_c, "--store", c, "shared", "--refresh")
        require(proof["read_commit"] == tip() and proof["publication"] == "confirmed", proof)
        if reader:
            check_context(directory, env_c, binary, reader, c, proof)
        receipt.update(destination=proof["destination_id"], ref=proof["remote_ref"],
                       observed_at=proof["observed_at"])
    print(json.dumps(receipt), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("--peer", type=Path)
    parser.add_argument("--baseline", action="store_true", help="omit shared on rc.11")
    parser.add_argument("--reader", type=Path, help="test the verified session adapter as well")
    options = parser.parse_args()
    if options.baseline and options.reader:
        parser.error("--reader requires a shared-capable build")
    for updated in [False, True]:
        with tempfile.TemporaryDirectory(prefix="engram-lab-") as work:
            run(Path(work).resolve(), options.binary.resolve(), (options.peer or options.binary).resolve(),
                updated, options.baseline, options.reader.resolve() if options.reader else None)
