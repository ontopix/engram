#!/usr/bin/env python3
"""Short, open-loop encrypted sync trials with disposable independent writers."""
import argparse
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import math
import os
from pathlib import Path
import re
import resource
import subprocess
import tempfile
import time


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def create_private(slug):
    """Only bootstrap a new private repo in the authenticated personal account."""
    def api(*args):
        p = subprocess.run(["gh", "api", "--hostname", "github.com", *args],
                           stdin=subprocess.DEVNULL, capture_output=True, timeout=60)
        require(not p.returncode, "GitHub API failed. Check gh auth and use a fresh name.")
        return json.loads(p.stdout)

    require(re.fullmatch(r"[a-zA-Z0-9-]+/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}", slug)
            and not slug.lower().endswith((".git", ".")), "expected OWNER/NEW-REPO")
    owner, name = slug.split("/")
    require(api("user")["login"] == owner, "GitHub account mismatch")
    repo = api("--method", "POST", "user/repos", "-f", "name=" + name,
               "-F", "private=true", "-F", "auto_init=false")
    url = "git@github.com:" + slug + ".git"
    for info in (repo, api("repos/" + slug)):
        require(info["full_name"] == slug and info["id"] == repo["id"] and
                info["private"] is True and info["ssh_url"] == url, "unexpected repository")
    print("Created private repository", slug, flush=True)
    return url


def note(marker):
    return f"---\ntype: note@v1\ndescription: Synthetic {marker}.\n---\n# {marker}\n\n{marker}\n"


class Trial:
    def __init__(self, root, args):
        self.args = args
        self.root = root
        self.env = dict(PATH="/usr/bin:/bin", HOME=str(root), TMPDIR=str(root),
                        GIT_CONFIG_NOSYSTEM="1", GIT_ALLOW_PROTOCOL="file",
                        GIT_TERMINAL_PROMPT="0", LC_ALL="C")
        for key in ("ENGRAM_AGE_DIR", "ENGRAM_ED25519_HELPER", "ENGRAM_ED25519_SHA256"):
            require(os.environ.get(key), "Set " + key + " before running this harness.")
            self.env[key] = os.environ[key]
        helper = Path(self.env["ENGRAM_ED25519_HELPER"])
        require(hashlib.sha256(helper.read_bytes()).hexdigest() == self.env["ENGRAM_ED25519_SHA256"],
                "unexpected Ed25519 helper")
        if args.github:
            sock = Path(os.environ.get("SSH_AUTH_SOCK", ""))
            require(sock.is_absolute() and sock.is_socket() and not sock.is_symlink() and
                    sock.stat().st_uid == os.geteuid(), "expected an SSH agent socket")
            self.env["SSH_AUTH_SOCK"] = str(sock)
        (root / ".gitconfig").write_text("[user]\n name = Agent0\n email = agent0@example.invalid\n"
                                         "[commit]\n gpgsign = false\n")
        self.ids = range(args.agents + 1)  # The last identity audits the remote from scratch.
        # Each writer is one private key file (plaintext, outside any
        # repository) and one user environment. The encrypted state of a
        # clone lives under that environment's XDG_STATE_HOME, keyed by the
        # clone's physical path.
        (root / "keys").mkdir(0o700)
        self.keys = [root / "keys" / f"{i}.key" for i in self.ids]
        self.homes = [root / f"home{i}" for i in self.ids]
        self.stores = [root / f"store{i}" for i in self.ids]
        self.remote = None

    def cli(self, i, op, *args, calls=None, encrypted=False):
        start = time.monotonic()
        home = self.homes[i]
        env = dict(self.env, XDG_CONFIG_HOME=str(home / "config"), XDG_DATA_HOME=str(home / "data"),
                   XDG_STATE_HOME=str(home / "state"))
        cmd = [self.args.binary, "--format", "json", *args]
        outcome = "invalid-output"
        try:
            p = subprocess.run(cmd, stdin=subprocess.DEVNULL, cwd=self.root,
                               env=env, capture_output=True, timeout=300)
            try:
                obj = json.loads(p.stdout)
            except ValueError:
                raise RuntimeError(f"{op}/invalid-output-{p.returncode}") from None
            result = obj.get("result") or {}
            if p.returncode or obj.get("error"):
                outcome = (obj.get("error") or {}).get("kind", "exit-" + str(p.returncode))
                raise RuntimeError(op + "/" + outcome)
            if encrypted:
                # A marked checkout never falls back to plaintext. The
                # controller result is nested under "encryption".
                if result.get("transport") != "encrypted" or "encryption" not in result:
                    outcome = "transport"
                    raise RuntimeError(op + "/transport")
                result = result["encryption"]
            outcome = result.get("state", "ok")
            if result.get("recovery_required") and (op != "status" or outcome not in ("pending", "replay")):
                raise RuntimeError(op + "/pending")
            return result
        except subprocess.TimeoutExpired:
            outcome = "timeout"
            raise RuntimeError(op + "/timeout") from None
        finally:
            if calls is not None:
                calls.append(dict(op=op, result=outcome, seconds=round(time.monotonic() - start, 4)))

    def enc(self, i, op, *args, calls=None):
        """Run one encrypted operation as writer i with its private key file.

        clone and export take the destination as their first argument and
        use the trial's remote; restore names its own destination; every
        other operation runs on writer i's checkout.
        """
        if op in ("clone", "export"):
            cmd = [op, "--encrypted", str(self.remote), *args]
        elif op == "restore":
            cmd = [op, *args]
        else:
            verb = ["doctor", "--recover"] if op == "recover" else [op]
            cmd = ["-s", self.stores[i], *verb, *args]
        return self.cli(i, op, *cmd, "--private-key", self.keys[i], calls=calls, encrypted=True)

    def identity(self, i, pub):
        self.homes[i].mkdir()
        self.cli(i, "key.new", "key", "new", "--out", self.keys[i], "--pub", pub, "--no-password")

    def secrets(self, *ids):
        """The secret tokens of the writers' private key files, for plaintext probes."""
        return [t for i in (ids or range(len(self.keys))) for t in self.keys[i].read_bytes().split()
                if not t.startswith(b"engram-privkey")]

    def state(self, i, path):
        """The private encrypted state directory of the clone at path."""
        name = hashlib.sha256(os.fsencode(Path(path).resolve())).hexdigest()
        return self.homes[i] / "state/engram/encrypted" / name

    def setup(self):
        def identity(i):
            self.identity(i, self.root / f"{i}.pub")

        def clone(i):
            self.enc(i, "clone", self.stores[i], *self.access,
                     "--name", f"Agent{i}", "--email", f"agent{i}@example.invalid")

        version = self.cli(0, "version", "version")
        print(version["cli_version"], version["build"]["revision"], "preparing writers", flush=True)
        a = self.stores[0]
        a.mkdir()
        self.cli(0, "init", "init", a)
        with ThreadPoolExecutor(max_workers=3) as pool:
            list(pool.map(identity, self.ids))
            pub = a / ".engram/pubkeys"
            pub.mkdir(exist_ok=True)
            # Keep unrelated writes disjoint, including their catalog updates.
            (a / "README.md").write_text("---\ndescription: Load trial.\ncatalog: none\n---\n# Load trial\n")
            for i in self.ids:
                (pub / f"{i}.pub").write_bytes((self.root / f"{i}.pub").read_bytes())
            if self.args.shared:
                (a / "shared.md").write_text(note("initial"))
            self.cli(0, "add", "-s", a, "add", "--all")
            self.cli(0, "seed", "-s", a, "commit", "--no-sync", "-m", "Synthetic seed",
                     "--private-key", self.keys[0])
            remote = self.root / "outer"
            if self.args.github:
                remote = create_private(self.args.github)
            else:
                remote.mkdir()
            self.remote = remote
            ref = ["--ref", "refs/heads/main"]
            try:
                seed = self.enc(0, "push", "--encrypted", "--new-empty", "--remote", remote, *ref)
            except RuntimeError as err:
                if str(err) != "push/conflict" or self.enc(0, "status")["state"] != "pending":
                    raise
                seed = self.enc(0, "recover")
                require(seed["state"] == "confirmed", "unconfirmed seed")
            pin = seed["pin"]
            self.access = [*ref, "--pin", pin, "--root-key", self.root / "0.pub"]
            print("Seed published. Cloning writers", flush=True)
            list(pool.map(clone, range(1, self.args.agents)))
        return dict(version=version["cli_version"], build=version["build"], git=version["git"]["version"],
                    sha256=hashlib.sha256(self.args.binary.read_bytes()).hexdigest())

    def integrate_winner(self, i, calls):
        # A recovered exclusion authenticates the winning reference but
        # does not integrate its contents. This disposable workload owns
        # every writer and never authorizes a change of audience.
        def local(*args):
            p = subprocess.run(["git", "--no-lazy-fetch", "--no-replace-objects",
                                "-c", "core.hooksPath=/dev/null", *args],
                               env=self.env, cwd=self.stores[i], capture_output=True, timeout=120)
            require(not p.returncode, "retry/history")
            return p.stdout.decode("ascii").strip()

        before = local("rev-parse", "--verify", "HEAD")
        require(re.fullmatch(r"[a-f0-9]{40}(?:[a-f0-9]{24})?", before), "retry/head")
        require(self.enc(i, "pull", calls=calls)["state"] == "integrated", "retry/pull")
        changed = local("rev-list", "--full-history", "--max-count=1", before + "..HEAD",
                        "--", ":(glob)**/.engram/pubkeys/**")
        require(not changed, "retry/keys")
        q = self.enc(i, "status", "--queue", calls=calls)["queue"]
        require(q["state"] == "ready" and q["commits"] > 0, "retry/queue")

    def sync(self, i, calls, *, drain=False):
        for attempt in range(self.args.retries + 1):
            try:
                result = self.enc(i, "sync", *(["--drain"] if drain else []), calls=calls)
                if drain:
                    require(result["state"] == "drained" and result["batches"] == 1 and
                            result["queue"] == {"state": "empty", "commits": 0}, "unexpected-drain")
                else:
                    require(result["state"] in ("published", "up-to-date"), "unexpected-sync")
                return "ack"
            except RuntimeError as err:
                if str(err) != "sync/conflict":
                    raise
            state = self.enc(i, "status", calls=calls)["state"]
            if state == "pending":
                state = self.enc(i, "recover", calls=calls)["state"]
                if state == "confirmed":
                    return "ack"
            if state not in ("bound", "superseded") or attempt == self.args.retries:
                return "conflict/" + state
            if drain and state == "superseded":
                self.integrate_winner(i, calls)

    def accept(self, row):
        i, marker, calls = row["agent"], row["marker"], row["calls"]
        a = self.stores[i]
        with (a / (marker + ".md")).open("x") as f:
            f.write(note(marker))
        if self.args.shared:
            with (a / "shared.md").open("a") as f:
                f.write(marker + "\n")
        self.cli(i, "add", "-s", a, "add", "--all", calls=calls)
        self.cli(i, "commit", "-s", a, "commit", "--no-sync", "-m", marker, calls=calls)

    def change(self, row, start):
        row["start"] = round(time.monotonic() - start, 4)
        if row["start"] >= self.args.duration:
            return "late"
        try:
            self.accept(row)
            return self.sync(row["agent"], row["calls"])
        except RuntimeError as err:
            return str(err)
        finally:
            row["end"] = round(time.monotonic() - start, 4)

    def audit(self, rows):
        i = self.args.agents
        repo = self.stores[i]
        self.enc(i, "clone", repo, *self.access)
        self.cli(i, "check", "-s", repo, "check", "--history")

        def git(*args):
            p = subprocess.run(["git", "--no-lazy-fetch", "-c", "core.hooksPath=/dev/null", *args],
                               env=self.env, cwd=repo, capture_output=True, timeout=120)
            require(p.returncode == 0, "audit/" + args[0])
            return p.stdout.decode()

        git("fsck", "--strict", "--full", "--no-reflogs")
        log = git("log", "--format=", "--name-only", "--no-renames", "--", "write-*.md")
        history = Counter(Path(name).stem for name in log.splitlines() if name)
        files = {f.stem: f.read_bytes() for f in repo.glob("write-*.md")}
        bad = {name for name, data in files.items() if data != note(name).encode()}
        if self.args.shared:
            data = (repo / "shared.md").read_text()
            if not data.startswith(note("initial")):
                bad.add("shared.md")
            actual = Counter(data.removeprefix(note("initial")).splitlines())
            bad.update(k for k in set(actual) | set(files) if actual[k] != 1 or k not in files)
        return reconcile(rows, set(files), history, bad)


def reconcile(rows, files, history, bad):
    ack = {r["marker"] for r in rows if r["outcome"] == "ack"}
    return dict(present=len(files), missing=sorted(ack - files), unacknowledged=sorted(files - ack),
                changed=sorted(bad), history_mismatch=sorted(k for k in set(history) | files
                                                            if k not in files or history[k] != 1))


def schedule(args):
    # Batch consecutive arrivals at the first one's timestamp.
    for n in range(math.ceil(args.rate * args.duration / 60)):
        yield dict(marker=f"write-{n:06d}", agent=n % args.agents,
                   due=(n - n % args.burst) * 60 / args.rate, calls=[])


def queued_writer(trial, arrivals, start):
    """One local writer commits every request already due when it becomes free."""
    index = 0
    while index < len(arrivals):
        time.sleep(max(0, start + arrivals[index]["due"] - time.monotonic()))
        stop = index + 1
        now = time.monotonic() - start
        while stop < len(arrivals) and arrivals[stop]["due"] <= now:
            stop += 1
        batch = arrivals[index:stop]
        try:
            for row in batch:
                row["start"] = round(time.monotonic() - start, 4)
                row["batch"] = batch[0]["marker"]
                trial.accept(row)
                row["accepted"] = round(time.monotonic() - start, 4)
            last = batch[-1]
            outcome = trial.sync(last["agent"], last["calls"], drain=True)
        except RuntimeError as err:
            outcome = str(err)
        end = round(time.monotonic() - start, 4)
        for row in batch:
            if "start" in row:
                row.update(end=end, outcome=outcome)
            else:
                row["outcome"] = "blocked"
        if outcome != "ack":
            for row in arrivals[stop:]:
                row["outcome"] = "blocked"
            break
        index = stop


def exercise_queued(trial, output):
    # The simulator owns the arrival schedule. The CLI owns the persistent
    # queue of accepted commits. Never re-create a note on a sync retry.
    args = trial.args
    rows = list(schedule(args))
    by_writer = [[] for _ in range(args.agents)]
    for row in rows:
        by_writer[row["agent"]].append(row)
    start = time.monotonic()
    with ThreadPoolExecutor(max_workers=args.agents) as pool:
        jobs = [pool.submit(queued_writer, trial, work, start) for work in by_writer if work]
        time.sleep(max(0, start + args.duration - time.monotonic()))
        for job in jobs:
            job.result()
    drain = round(time.monotonic() - start - args.duration, 4)
    for row in rows:
        output.write(json.dumps(row) + "\n")
    output.flush()
    return rows, drain


def exercise(trial, output):
    args = trial.args
    if getattr(args, "queue", False):
        return exercise_queued(trial, output)
    start = time.monotonic()
    rows, jobs, stopped = [], {}, set()

    def record(row, outcome):
        row["outcome"] = outcome
        rows.append(row)
        output.write(json.dumps(row) + "\n")
        output.flush()

    def finish(i):
        row, job = jobs.pop(i)
        outcome = job.result()
        if outcome != "ack":
            stopped.add(i)
        record(row, outcome)

    with ThreadPoolExecutor(max_workers=args.agents) as pool:
        for row in schedule(args):
            time.sleep(max(0, start + row["due"] - time.monotonic()))
            i = row["agent"]
            for active in list(jobs):
                if jobs[active][1].done():
                    finish(active)
            if i in stopped:
                record(row, "blocked")
            elif i in jobs:
                record(row, "busy")
            else:
                jobs[i] = row, pool.submit(trial.change, row, start)
        time.sleep(max(0, start + args.duration - time.monotonic()))
        print("Load window closed. Draining in-flight changes", flush=True)
        for i in list(jobs):
            finish(i)
    return rows, round(time.monotonic() - start - args.duration, 4)


def latency(values):
    times = sorted(values)
    if times:
        return {k: round(times[math.ceil(q * len(times)) - 1], 4)
                for k, q in [("p50", .5), ("p95", .95), ("max", 1)]}


def summarize(rows, duration, drain):
    done = [r for r in rows if r["outcome"] == "ack"]
    window = sum(r["end"] <= duration for r in done)
    calls = [c for r in rows for c in r["calls"]]
    syncs = [c for c in calls if c["op"] == "sync"]
    started = sum("end" in r for r in rows)
    # Count a writer only once while its accepted batch awaits confirmation.
    first = [r for r in rows if "end" in r and ("batch" not in r or r["batch"] == r["marker"])]
    bounds = [(r[k], step) for r in first for k, step in (("start", 1), ("end", -1))]
    peak = active = 0
    for _, step in sorted(bounds):
        active += step
        peak = max(active, peak)
    extra = {}
    if any("batch" in r for r in rows):
        extra["batches"] = len({r["batch"] for r in rows if "batch" in r})
        extra["accepted"] = sum("accepted" in r for r in rows)
        extra["since_arrival_seconds"] = latency(r["end"] - r["due"] for r in done)
    return dict(**extra, offered=len(rows), started=started, peak_active=peak, ack=len(done), ack_in_window=window,
                ack_per_min=round(window * 60 / duration, 3),
                drained_per_min=round(len(done) * 60 / (duration + drain), 3),
                outcomes=Counter(r["outcome"] for r in rows),
                sync_attempts=Counter(c["result"] for c in syncs),
                recoveries=Counter(c["result"] for c in calls if c["op"] == "recover"),
                retries=len(syncs) - sum(any(c["op"] == "sync" for c in r["calls"]) for r in rows),
                commit_seconds=latency(c["seconds"] for c in calls if c["op"] == "commit"),
                ack_seconds=latency(r["end"] - r["start"] for r in done),
                sync_seconds=latency(c["seconds"] for c in syncs), drain_seconds=drain)


def compare(old, new):
    require(old["workload"] == new["workload"], "different workload or transport")
    diffs = {}
    for key in ("started", "ack", "ack_in_window", "ack_per_min", "drained_per_min", "retries", "drain_seconds"):
        diffs[key] = round(new["metrics"][key] - old["metrics"][key], 4)
    for field, key in [("outcomes", "busy"), ("outcomes", "blocked"), ("sync_attempts", "conflict")]:
        diffs[key] = new["metrics"][field].get(key, 0) - old["metrics"][field].get(key, 0)
    for key in ("commit_seconds", "ack_seconds", "sync_seconds"):
        if old["metrics"][key] and new["metrics"][key]:
            diffs[key + "_p95"] = round(new["metrics"][key]["p95"] - old["metrics"][key]["p95"], 4)
    return diffs


def duration(value):
    match = re.fullmatch(r"([0-9]+)([sm]?)", value)
    if not match:
        raise argparse.ArgumentTypeError("use seconds or minutes, e.g. 120s or 2m")
    return int(match[1]) * (60 if match[2] == "m" else 1)


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("binary", type=Path, help="trusted Engram executable")
    parser.add_argument("--agents", type=int, default=10, help="independent writers (default 10)")
    parser.add_argument("--rate", type=int, default=10, help="total scheduled changes per minute (default 10)")
    parser.add_argument("--duration", type=duration, default=120, help="load window, e.g. 120s or 5m (default 2m)")
    parser.add_argument("--burst", type=int, help="changes scheduled together (default 2, capped by agents)")
    parser.add_argument("--shared", action="store_true", help="also append to a single file")
    parser.add_argument("--queue", action="store_true", help="queue arrivals per writer and drain accepted batches")
    parser.add_argument("--retries", type=int, default=1, help="additional attempts after conflict (default 1)")
    parser.add_argument("--github", metavar="OWNER/NEW-REPO", help="create a private GitHub repo and leave it in place")
    parser.add_argument("--out", type=Path, help="new report directory")
    parser.add_argument("--compare", type=Path, help="previous summary.json with the same workload")
    args = parser.parse_args()
    if args.burst is None:
        args.burst = min(args.agents, 2)
    if not (1 <= args.burst <= args.agents <= 255 and min(args.rate, args.duration) > 0 and args.retries >= 0):
        parser.error("require 1 <= burst <= agents <= 255, positive rate and duration, nonnegative retries")
    args.binary = args.binary.resolve(strict=True)
    workload = dict(fixture="note@v1", agents=args.agents, rate=args.rate, duration=args.duration, burst=args.burst,
                    shared=args.shared, retries=args.retries, transport="github" if args.github else "local")
    if args.queue:
        workload["queue"] = True
    old = json.loads(args.compare.read_text()) if args.compare else None
    if old is not None:
        require(old.get("workload") == workload, "different workload or transport")
        require(old.get("audit") and old.get("metrics"), "expected a completed baseline")
        require(old.get("cli", {}).get("sha256"), "missing baseline build information")
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    temp = Path("/tmp").resolve()
    out = args.out or Path(tempfile.mkdtemp(prefix="engram-report-", dir=temp))
    if args.out:
        out.mkdir(parents=True)
    print("Reports", out.resolve(), flush=True)
    with tempfile.TemporaryDirectory(prefix="engram-load-", dir=temp) as path:
        start = time.monotonic()
        trial = Trial(Path(path), args)
        report = dict(workload=workload, github=args.github, cli=trial.setup(),
                      setup_seconds=round(time.monotonic() - start, 3))
        print("Starting", workload, "after", report["setup_seconds"], "seconds", flush=True)
        with (out / "events.jsonl").open("x") as f:
            rows, drain = exercise(trial, f)
        report["metrics"] = summarize(rows, args.duration, drain)
        print(json.dumps(report["metrics"]), flush=True)
        start = time.monotonic()
        try:
            report["audit"] = trial.audit(rows)
        finally:
            report["audit_seconds"] = round(time.monotonic() - start, 3)
            if old:
                report["baseline_sha256"] = old["cli"]["sha256"]
                report["delta"] = compare(old, report)
            (out / "summary.json").write_text(json.dumps(report, indent=2) + "\n")
        print("Audit", report["audit"], flush=True)
        if old:
            print("Delta vs baseline", report["delta"])
        if any(v for k, v in report["audit"].items() if k != "present"):
            return 1
        if report["metrics"]["ack"] < len(rows):
            return 2
        return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (RuntimeError, OSError, subprocess.TimeoutExpired, json.JSONDecodeError) as err:
        raise SystemExit(str(err)) from None
