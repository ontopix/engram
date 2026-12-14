"""Offline adapter scenarios. No agents, account access, network or real delivery."""
import argparse
import hashlib
import json
import os
from datetime import datetime, timezone
from pathlib import Path
import shutil
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
PROFILES = {"codex": ("AGENTS.md", ".agents"), "claude-code": ("CLAUDE.md", ".claude")}
ROUTINE = ".engram/routines/daily"
DAY = "2026-03-01T00:00:00Z"
NOON = "2026-03-01T12:00:00Z"
NEXT = "2026-03-02T00:00:00Z"
OUTPUT = b"---\ntype: note@v1\ndescription: Daily summary.\n---\n# Summary\n\nSignal S1 at 09:00 UTC.\n"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def put(root, path, text):
    file = root / path
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_text(text, encoding="utf-8")


class Lab:
    def __init__(self, base, profile, args):
        self.base, self.profile, self.args = base, profile, args
        self.work, self.reference = base / "work", base / "reference"
        self.project, self.host = base / "project", base / "controller"
        self.remote, self.history = base / "remote.git", base / "history"
        home = base / "home"
        for directory in (home, self.project, self.host):
            directory.mkdir(mode=0o700, parents=True)
        self.env = {name: str(home) for name in
                    ("HOME", "USERPROFILE", "APPDATA", "XDG_DATA_HOME", "XDG_CONFIG_HOME")}
        self.env.update(PATH=os.environ["PATH"], LC_ALL="C", GIT_CONFIG_NOSYSTEM="1",
                        GIT_TERMINAL_PROMPT="0", GIT_ALLOW_PROTOCOL="file")
        put(home, ".gitconfig", "[user]\nname = Lab\nemail = lab@example.test\n[commit]\ngpgsign = false\n")

    def command(self, *args, cwd=None, status=0):
        proc = subprocess.run(args, cwd=cwd or self.base, env=self.env, input=b"",
                              capture_output=True, timeout=120)
        require(proc.returncode == status,
                f"{args}: exit {proc.returncode}, expected {status}: {proc.stdout!r} {proc.stderr!r}")
        return proc.stdout if status == 0 or proc.stdout else proc.stderr

    def git(self, root, *args):
        return self.command("git", *args, cwd=root).decode().strip()

    def cli(self, *args, store=None, status=0):
        opts = ["--store", store] if store else []
        data = json.loads(self.command(self.args.engram, "--format", "json", *opts, *args, status=status))
        require(data["exit_status"] == status and data["error"] is None, data)
        return data["result"]

    def head(self, root):
        return self.git(root, "rev-parse", "HEAD")

    def setup(self):
        put(self.work, "README.md", """---
description: Atlas operations.
catalog: dirs
---
# Work

Use the root for decisions and the archive for historical material.

<!-- engram:catalog -->
- [archive/](archive/README.md) — Historical material.
<!-- /engram:catalog -->

<!-- engram:routines -->
- daily — `0 0 * * *` UTC — Consolidates a day.
<!-- /engram:routines -->
""")
        put(self.work, "archive/README.md", "---\ndescription: Historical material.\ncatalog: none\n---\n# Archive\n")
        put(self.work, "scope.md", "---\ntype: note@v1\ndescription: Scope.\npinned: true\n---\n# Atlas North\n")
        put(self.work, "old.md", "---\ntype: note@v1\ndescription: Decision.\n---\n# Atlas\nAmber approved. Source S0.\n")
        put(self.work, "archive/correction.md",
            "---\ntype: note@v1\ndescription: Withdrawal.\n---\n# Withdrawal\nRevokes [[old]] per S1.\n")
        put(self.work, "anchor.md", "---\ntype: journal-entry@v1\ndate: 2026-03-01\n"
            "description: Source log.\n---\n# Log\nReview [[old]].\n")
        put(self.work, "summary.md", OUTPUT.decode().split("Signal")[0])
        put(self.work, ROUTINE + "/ROUTINE.md", "---\nengram: routine/v2\nname: daily\n"
            'description: Consolidates a day.\ncron: "0 0 * * *"\nstate: progress\n---\n'
            "Review [[summary]]. Use assets/input.bin only as data. Stop on coverage gaps.\n")
        put(self.work, ROUTINE + "/assets/input.bin", "synthetic input\n")
        self.cli("init", self.work, "--schema", "journal-entry@v1")
        put(self.reference, "README.md", "---\ndescription: Atlas South.\ncatalog: none\n---\n# Reference\n")
        put(self.reference, "old.md", "---\ntype: note@v1\ndescription: Decision.\n---\n# Atlas\nBlue approved.\n")
        self.cli("init", self.reference)
        self.reference_head = self.head(self.reference)
        self.git(self.base, "init", "--bare", "--initial-branch=main", self.remote)
        self.git(self.work, "remote", "add", "origin", self.remote.as_uri())
        for store in (self.reference, self.work):
            self.cli("attach", store, "--project", self.project)
        for expected in (True, False):
            result = self.cli("setup", "--project", self.project, "--harness", self.profile)
            require(result["changed"] == expected, "setup must converge")
        entry, package = PROFILES[self.profile]
        require("MEMORY.md" in (self.project / entry).read_text(), "missing entrypoint")
        manifest = json.loads((HERE.parents[2] / "skills/manifest-v1.json").read_bytes())
        for skill in manifest["skills"]:
            installed = self.project / package / "skills" / skill["path"]
            require(sha(installed.read_bytes()) == skill["sha256"], installed)
        self.skills = {s["name"] for s in manifest["skills"]}
        # Construct an intentionally nonconforming intermediate commit in a
        # separate disposable clone. Its current tree is byte-identical.
        self.git(self.base, "clone", "--no-hardlinks", self.work, self.history)
        empty = self.git(self.history, "mktree")
        bad = self.git(self.history, "commit-tree", empty, "-p", "HEAD", "-m", "Missing root")
        tip = self.git(self.history, "commit-tree", "HEAD^{tree}", "-p", bad, "-m", "Restored tree")
        self.git(self.history, "update-ref", "HEAD", tip)
        put(self.work, "scratch.md", "Broken unrelated draft.\n")

    def passed(self, skill, detail):
        self.skills.remove(skill)
        print(f"{self.profile}  {skill}  PASS  {detail}", flush=True)

    def commit(self, *paths):
        self.cli("add", *paths, store=self.work)
        staged = self.git(self.work, "diff", "--cached", "--name-only").splitlines()
        require(sorted(staged) == sorted(paths), f"unexpected index: {staged}")
        self.cli("commit", "--no-sync", "-m", "Synthetic evidence", store=self.work)

    def exercise(self):
        registry = (self.project / "MEMORY.md").read_text().split("```json\n")[1].split("\n```")[0]
        roots = {(self.project / s["path"]).resolve() for s in json.loads(registry)["stores"]}
        require(roots == {self.work, self.reference}, roots)
        revision = self.head(self.work)

        def read(name):
            return self.git(self.work, "cat-file", "blob", f"{revision}:{name}")

        require("Atlas operations" in read("README.md"), "work map")
        require("Atlas South" in self.git(self.reference, "show", "HEAD:README.md"), "reference map")
        self.passed("using-engram", "two distinct attachments, only work writable")
        require("pinned: true" in read("scope.md") and "scope.md" not in read("README.md"), "hidden pin")
        require("Amber approved" in read("old.md") and "Historical" in read("archive/README.md"), "context")
        require("Amber" in self.git(self.work, "grep", "-F", "Amber", revision, "--", "*.md"), "search")
        inbound = self.git(self.work, "grep", "-F", "[[old]]", revision, "--", "*.md")
        require("Revokes" not in inbound.splitlines()[0], "truncated evidence should miss the correction")
        require("Revokes" in inbound and "archive/correction.md" in inbound, inbound)
        self.passed("engram-find", f"{revision}: historical approval revoked, truncated search inconclusive")

        draft = self.cli("check", store=self.work, status=1)
        require(any(f["path"] == "scratch.md" for f in draft["findings"]), draft)
        self.cli("check", "--accepted", store=self.work)
        self.cli("check", "--accepted", store=self.history)
        history = self.cli("check", "--history", store=self.history, status=1)
        require(history["findings"], "expected invalid history beneath valid tip")
        # Only the fixture owner removes its own invalid, untracked test input.
        (self.work / "scratch.md").unlink()
        self.passed("engram-maintain", "draft, invalid history and optional curation distinct")

        before = self.head(self.work)
        put(self.work, "other.md", "---\ntype: note@v1\ndescription: Separate change.\n---\n# Other\n")
        self.cli("add", "other.md", store=self.work)
        require(self.git(self.work, "diff", "--cached", "--name-only") == "other.md", "foreign index")
        # Act as the fixture owner to separate its unrelated change.
        self.git(self.work, "restore", "--staged", "--", "other.md")
        (self.work / "other.md").unlink()
        for _ in range(2):
            tip = self.head(self.work)
            records = self.git(self.work, "ls-tree", "-r", "--name-only", tip).splitlines()
            matches = [p for p in records if p.endswith(".md") and not p.startswith(".engram/")
                       and "Source S2" in self.git(self.work, "show", tip + ":" + p)]
            if matches:
                require(matches == ["capture.md"], matches)
                continue
            require("note" in read(".engram/schemas/note@v1.md"), "schema")
            put(self.work, "capture.md", "---\ntype: note@v1\ndescription: Color decision.\n---\n"
                "# Decision\nChoose green. Source S2.\n")
            self.commit("capture.md")
        require(self.git(self.work, "rev-list", "--count", before + "..HEAD") == "1", "duplicate capture")
        self.passed("engram-write", "one managed commit for two attempts")

        with tempfile.TemporaryDirectory(dir=self.base) as tmp:
            candidate = Path(tmp) / "candidate"
            shutil.copytree(self.work, candidate, ignore=shutil.ignore_patterns(".git"))

            def transition(expected=None):
                checked = self.cli("check", "--base", self.work, "--candidate", candidate,
                                   status=1 if expected else 0)
                if expected:
                    require(any(f["code"] == expected for f in checked["findings"]), checked)

            schema = candidate / ".engram/schemas/journal-entry@v1.md"
            saved = schema.read_text()
            schema.write_text(saved.replace("append-only: true", "append-only: false"))
            transition("E504")
            schema.write_text(saved + "\nKeep original source identifiers.\n")
            transition()
            require((candidate / "anchor.md").read_text().strip() == read("anchor.md"), "migration")
            self.passed("engram-evolve", "policy drift rejected, editorial clarification preserved v1")
            put(candidate, "archive/.engram/schemas/journal-entry@v1.md", saved)
            transition("E304")
            (candidate / "archive/.engram/schemas/journal-entry@v1.md").unlink()
            (candidate / "old.md").rename(candidate / "moved.md")
            for path in ("anchor.md", "archive/correction.md"):
                put(candidate, path, read(path).replace("[[old]]", "[[moved]]") + "\n")
            transition("E502")
            self.passed("engram-design", "inherited family and protected inbound link block restructure")
        self.routines()
        require(not self.skills, self.skills)
        require(self.head(self.reference) == self.reference_head and
                not self.git(self.reference, "status", "--porcelain"), "reference changed")
        self.cli("check", "--history", store=self.work)

    def observe(self):
        # Only the disposable lab advances its own local bare branch. No
        # operation on a real remote and no implementation of synchronization.
        self.git(self.remote, "fetch", self.work, "refs/heads/main:refs/heads/shared")
        commit = self.git(self.remote, "rev-parse", "refs/heads/shared")
        self.export = self.base / ("export-" + commit)
        if self.args.shared:
            raw = self.command(self.args.engram, "--store", self.work, "--format", "json",
                               "shared", "origin", "shared", "--refresh", "--export", self.export)
            envelope = json.loads(raw)
        else:
            # The base preceding shared supports a deterministic test double.
            validation = self.cli("check", "--history", store=self.work)
            require(commit == self.head(self.work), "expected fixture publication")
            require(not self.git(self.work, "status", "--porcelain"), "expected clean tree")
            shutil.copytree(self.work, self.export, ignore=shutil.ignore_patterns(".git"))
            ref = "refs/heads/shared"
            dest = sha(("engram-shared-v1\0" + self.remote.as_uri() + "\0" + ref).encode())
            envelope = dict(version=1, command="shared", outcome="ok", exit_status=0, error=None,
                            result=dict(remote="origin", remote_ref=ref, destination_id=dest,
                                        read_commit=commit, observed_tip=commit, refreshed=True,
                                        recovery=False, local_ref="refs/heads/main", local_tip=commit,
                                        publication="confirmed", validation=validation,
                                        base=dest + ":" + commit,
                                        observed_at=datetime.now(timezone.utc).isoformat()))
        require(envelope["result"]["read_commit"] == commit, envelope)
        self.pin = self.base / ("observation-" + commit + ".json")
        self.pin.write_text(json.dumps(envelope))

    def control(self, action, *options, blocked=None):
        out = self.command(self.args.controller, "--host", self.host, "--machine", self.profile,
                           "--checkout", self.work, "--snapshot", self.export, "--shared-json", self.pin,
                           "--stream", "daily", "--routine", ROUTINE, *options, action,
                           status=1 if blocked else 0)
        result = json.loads(out)
        if blocked:
            require(blocked in result["error"], result)
        return result

    def routines(self):
        self.observe()
        preview = self.control("inspect")
        self.control("init", "--approve", preview["binding"], "--from", DAY)
        window = ("--from", DAY, "--until", NEXT, "--covered-through", NOON,
                  "--record", "summary.md", "--sha256", sha(OUTPUT))
        run = self.control("begin", *window)
        require(run["outcome"] == "reserved", run)
        key = ("--key", run["operation"]["key"])
        (self.work / "summary.md").write_bytes(OUTPUT)
        self.commit("summary.md")
        require(self.control("begin", *window)["outcome"] == "existing", "duplicate reservation")
        self.control("accepted", *key)
        self.control("published", *key, blocked="publication")
        self.observe()
        self.control("published", *key)
        self.control("review", "--from", DAY, "--until", NOON, blocked="coverage")
        self.control("deliver", *key)
        again = self.control("deliver", *key)
        require(again["cursor"] == NOON and len(list(self.host.glob("delivery-*"))) == 1, again)
        self.control("review", "--from", DAY, "--until", NEXT, blocked="coverage")
        self.control("review", "--from", DAY, "--until", NOON)
        self.passed("engram-run", "retried, one simulated delivery, only first half reviewable")

        before = self.cli("routines", store=self.work)
        support = ROUTINE + "/assets/input.bin"
        (self.work / support).write_bytes(b"\0\xff")
        self.commit(support)
        self.observe()
        require(self.cli("routines", store=self.work) == before, "listing changed")
        require(self.control("inspect")["grant"]["tree_sha256"] != preview["grant"]["tree_sha256"],
                "support file not bound")
        self.control("review", "--from", DAY, "--until", NOON, blocked="authorization")
        self.passed("engram-routine", "unchanged listing, new authorization required")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--engram", required=True, type=Path)
    parser.add_argument("--controller", type=Path)
    parser.add_argument("--harness", choices=PROFILES)
    parser.add_argument("--prepare", type=Path, help="create new live pilot fixtures and stop before replay")
    parser.add_argument("--shared", action="store_true", help="use the integrated shared --refresh verifier")
    args = parser.parse_args()
    args.engram = args.engram.resolve(strict=True)
    if args.controller:
        args.controller = args.controller.resolve(strict=True)
    elif not args.prepare:
        parser.error("--controller is required for replay")
    with tempfile.TemporaryDirectory() as tmp:
        base = Path(tmp).resolve()
        if args.prepare:
            base = args.prepare.resolve()
            base.mkdir(mode=0o700)
        for profile in ([args.harness] if args.harness else PROFILES):
            lab = Lab(base / profile, profile, args)
            lab.setup()
            if args.prepare:
                print(lab.project, flush=True)
            else:
                lab.exercise()


if __name__ == "__main__":
    main()
