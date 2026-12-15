#!/bin/bash
# Exercise the supplied Engram CLI against a disposable local directory.
set -euo pipefail
umask 077
ulimit -c 0
export PATH=/usr/bin:/bin:/usr/sbin:/sbin
unset CDPATH

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
[[ $# == 1 ]] || fail "usage: $0 /absolute/path/to/engram"
binary=$1
[[ $binary == /* && -f $binary && -x $binary ]] || fail "expected an absolute executable path"
: "${ENGRAM_AGE_DIR:?set the age provider directory}"
: "${ENGRAM_ED25519_HELPER:?set the Ed25519 helper path}"
: "${ENGRAM_ED25519_SHA256:?set the independently verified helper digest}"
[[ $ENGRAM_AGE_DIR == /* && -d $ENGRAM_AGE_DIR ]] || fail "invalid age directory"
[[ $ENGRAM_ED25519_HELPER == /* && -x $ENGRAM_ED25519_HELPER ]] || fail "invalid Ed25519 helper"

# Resolve /tmp before creating any paths (it is a symlink on macOS).
cd -P /tmp
lab=$(mktemp -d "$PWD/engram-scoped.XXXXXXXX")
trap 'cd / && rm -rf -- "$lab"' EXIT
trap 'exit 1' HUP INT TERM
cd "$lab"
source_store=$lab/source
remote=$lab/outer
peer=$lab/peer
ref=refs/heads/main
mkdir -m 700 "$source_store" profile tmp
isolated=(env -i "PATH=$PATH" "HOME=$lab/profile" "TMPDIR=$lab/tmp"
    "XDG_CONFIG_HOME=$lab/profile/config" "XDG_DATA_HOME=$lab/profile/data"
    LC_ALL=C GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 GIT_ALLOW_PROTOCOL=file)
git_local() { "${isolated[@]}" git "$@"; }
cli() {
    "${isolated[@]}" "ENGRAM_AGE_DIR=$ENGRAM_AGE_DIR" \
        "ENGRAM_ED25519_HELPER=$ENGRAM_ED25519_HELPER" \
        "ENGRAM_ED25519_SHA256=$ENGRAM_ED25519_SHA256" "$binary" "$@"
}
if git_local rev-parse --git-dir >/dev/null 2>&1; then
    fail "temporary workspace is inside Git"
fi
"${isolated[@]}" python3 -I - "$ENGRAM_ED25519_HELPER" "$ENGRAM_ED25519_SHA256" <<'PY'
import hashlib
import sys
from pathlib import Path

if hashlib.sha256(Path(sys.argv[1]).read_bytes()).hexdigest() != sys.argv[2]:
    sys.exit("Ed25519 helper digest mismatch")
PY
# init copies this disposable author into the source repository and installs its guard.
cat >profile/.gitconfig <<'EOF'
[user]
    name = Synthetic A
    email = a@example.test
[commit]
    gpgsign = false
EOF

# Test the CLI envelope and process status independently. A parse error, a
# missing provider or a stale destination must never count as a scope denial.
check_report() {
    "${isolated[@]}" python3 -I - "$@" <<'PY'
import hashlib
import json
import re
import sys
from pathlib import Path

action, status, expected, *files = sys.argv[1:]
report = json.loads(Path("report.json").read_bytes())
cmd = "encrypted." + action
error = report.get("error")
denied = expected == "denied"
code = 2 if denied else 0
if (report.get("version") != 1 or report.get("command") != cmd or
        int(status) != code or report.get("exit_status") != code or
        report.get("outcome") != ("error" if denied else "ok") or
        (error or {}).get("kind") != ("trust" if denied else None)):
    sys.exit(f"{cmd}: expected {expected}, got exit {status}, error {error}")
if denied:
    if report.get("result") != {}:
        sys.exit(f"{cmd}: unexpected result on trust denial")
    sys.exit(0)
result = report["result"]
if error is not None or result.get("recovery_required") is not False:
    sys.exit(f"{cmd}: incomplete operation")
if action == "keys":
    fingerprints = [hashlib.sha256(Path(p).read_bytes()).hexdigest() for p in files]
    if (result["state"] != "resolved" or len(set(fingerprints)) != len(files)
            or sorted(result["keys"]) != sorted(fingerprints)):
        sys.exit("unexpected effective public keys")
if action == "push":
    pin = result.get("pin", "")
    if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", pin):
        sys.exit("push did not return a full outer commit ID")
    print(pin)
if action == "export" and not Path("child").exists():
    sys.exit("missing export")
if action == "export" and not Path("checked-child").exists():
    # Every file in C's export must come from the same relative path in notes.
    dest = Path("child")
    if dest.is_symlink() or not dest.is_dir():
        sys.exit("missing or linked export")
    for path in dest.rglob("*"):
        original = Path("source/notes") / path.relative_to(dest)
        if path.is_symlink() or (path.is_dir() and not original.is_dir()):
            sys.exit("unexpected directory or link in export")
        if not path.is_dir() and (not path.is_file() or not original.is_file()
                                  or path.read_bytes() != original.read_bytes()):
            sys.exit("unexpected file or content in export")
    Path("checked-child").touch()
PY
}

encrypted() {
    local expected=$1 actor=$2 action=$3 rc=0
    shift 3
    cli --format json encrypted "$action" --home "$lab/home-$actor" "$@" \
        <"$actor.unlock" >report.json || rc=$?
    check_report "$action" "$rc" "$expected"
}

check_keys() {
    local directory=$1 rc=0
    shift
    cli --format json -s "$source_store" encrypted keys --path "$directory" \
        </dev/null >report.json || rc=$?
    check_report keys "$rc" ok "$@"
}

accept() {
    local changes
    cli --quiet -s "$1" add --all
    if [[ -n ${3:-} ]]; then
        cli --quiet -s "$1" commit --no-sync -m "$2" --key-home "$lab/home-$3" <"$3.unlock"
    else
        cli --quiet -s "$1" commit --no-sync -m "$2"
    fi
    changes=$(git_local -C "$1" status --porcelain)
    [[ -z $changes ]] || fail "dirty store after commit"
}

printf '%s\n' 'Creating four disposable identities'
for actor in a b c d; do
    mkdir -m 700 "$lab/home-$actor"
    dd if=/dev/urandom of="$actor.unlock" bs=32 count=1 2>/dev/null
    [[ $(wc -c <"$actor.unlock") -eq 32 ]] || fail "short unlock key"
    encrypted ok "$actor" identity --out "$lab/$actor.pub"
    encrypted ok "$actor" public --out "$lab/$actor-copy.pub"
    cmp "$actor.pub" "$actor-copy.pub"
done

printf '%s\n' 'Initializing A and resolving inherited keys'
cli --quiet init "$source_store"
[[ -x $source_store/.git/hooks/pre-commit ]] || fail "missing init guard"
[[ $(git_local -C "$source_store" config --local --get user.email) == a@example.test ]] || fail "wrong author"
if [[ ${ENGRAM_REHEARSE_SHA256:-0} == 1 ]]; then
    # Rebuild only this disposable fixture under the other Git object
    # format. Preserve the guard bytes produced by this exact executable.
    mv "$source_store/.git" "$lab/original-git"
    git_local -C "$source_store" init -q --template= --object-format=sha256 -b main
    git_local -C "$source_store" config --local user.name 'Synthetic A'
    git_local -C "$source_store" config --local user.email a@example.test
    git_local -C "$source_store" config --local commit.gpgsign false
    mkdir -p "$source_store/.git/hooks"
    cp -p "$lab/original-git/hooks/pre-commit" "$source_store/.git/hooks/"
    git_local -C "$source_store" add --all
    git_local -C "$source_store" commit -q --no-verify -m 'Synthetic SHA-256 base'
fi
check_keys .
printf '\nSynthetic parent marker.\n' >>"$source_store/README.md"
for directory in notes notes/deep sibling; do
    mkdir "$source_store/$directory"
    cat >"$source_store/$directory/README.md" <<EOF
---
description: "Synthetic $directory records."
---
# $directory

<!-- engram:catalog -->
<!-- /engram:catalog -->
EOF
done
cli --quiet -s "$source_store" fmt
cli --quiet -s "$source_store" new note@v1 notes/inside.md --description "Synthetic child record."
cli --quiet -s "$source_store" new note@v1 notes/deep/proof.md --description "Synthetic nested record."
cli --quiet -s "$source_store" new note@v1 sibling/outside.md --description "Synthetic sibling record."
mkdir -p "$source_store/.engram/pubkeys" "$source_store/notes/.engram/pubkeys"
cp a.pub b.pub "$source_store/.engram/pubkeys/"
cp c.pub "$source_store/notes/.engram/pubkeys/"
accept "$source_store" "Add synthetic records and public keys" a
check_keys . a.pub b.pub
check_keys notes a.pub b.pub c.pub
check_keys sibling a.pub b.pub

# A restored store often has its current objects in a pack. Keep refs
# loose and make the later pull into this checkout traverse both forms.
git_local -C "$source_store" -c pack.writeReverseIndex=true repack -adq
printf '%s\n' 'Publishing to a fresh local directory'
remotes=$(git_local -C "$source_store" remote)
[[ -z $remotes ]] || fail "unexpected source remote"
mkdir -m 700 "$remote"
pin=$(encrypted ok a push --store "$source_store" --remote "$remote" --ref "$ref" --new-empty)
if [[ ${ENGRAM_REHEARSE_SHA256:-0} == 1 ]]; then
    [[ ${#pin} == 64 ]] || fail "wrong outer object format"
fi
# The operator transfers A's original public file and the pin directly,
# independently of anything read from the outer repository.
access=(--remote "$remote" --ref "$ref" --pin "$pin" --root-key "$lab/a.pub")
deny_child() {
    local action=$1 target=$lab/$2
    shift 2
    encrypted denied c "$action" "${access[@]}" --to "$target" "$@"
    [[ ! -e $target && ! -L $target ]] || fail "denied operation left a destination"
}

printf '%s\n' 'Checking C cannot clone or export the parent or sibling'
deny_child clone denied-clone --name "Synthetic C" --email c@example.test
deny_child export denied-parent --path .
deny_child export denied-sibling --path sibling
encrypted ok c export "${access[@]}" --path notes --to "$lab/child"
cmp "$source_store/notes/inside.md" child/inside.md
cmp "$source_store/notes/README.md" child/README.md

printf '%s\n' 'Cloning as B, committing, publishing and pulling as A'
encrypted ok b clone "${access[@]}" --to "$peer" --name "Synthetic B" --email b@example.test
before=$(git_local -C "$source_store" rev-parse HEAD)
[[ $(git_local -C "$peer" rev-parse HEAD) == "$before" ]] || fail "clone history differs"
cmp "$source_store/sibling/outside.md" "$peer/sibling/outside.md"
cli --quiet -s "$peer" new note@v1 notes/from-b.md --description "Synthetic update from B."
mkdir -p "$peer/notes/deep/.engram/pubkeys"
cp d.pub "$peer/notes/deep/.engram/pubkeys/"
accept "$peer" "Add a note from B" b
after=$(git_local -C "$peer" rev-parse HEAD)
[[ $after != "$before" ]] || fail "B did not create a commit"
[[ $(git_local -C "$peer" log -1 --format=%ae) == b@example.test ]] || fail "wrong B author"
next_pin=$(encrypted ok b push)
[[ $next_pin != "$pin" ]] || fail "outer commit did not advance"
[[ ! -e $source_store/notes/from-b.md ]] || fail "A changed before pull"
encrypted ok a pull
[[ $(git_local -C "$source_store" rev-parse HEAD) == "$after" ]] || fail "A did not integrate B's commit"
cmp "$peer/notes/from-b.md" "$source_store/notes/from-b.md"
encrypted ok c export "${access[@]}" --path notes --revision "$pin" --to "$lab/before-split"
cmp before-split/deep/proof.md child/deep/proof.md
[[ ! -e before-split/deep/.engram/pubkeys/d.pub ]] || fail "future declaration in historical view"
if [[ ${ENGRAM_REHEARSE_WINDOWS:-0} == 1 ]]; then
    printf '%s\n' 'Crossing a key window with B offline and nested grants active'
    for ((n = 3; n <= 33; n++)); do
        printf 'synthetic change %d\n' "$n" >"$source_store/notes/deep/progress.txt"
        accept "$source_store" "Window change $n"
        current=$(encrypted ok a push)
    done
    encrypted ok c export "${access[@]}" --path notes --revision "$current" --to "$lab/window"
    cmp "$source_store/notes/deep/progress.txt" window/deep/progress.txt
    [[ ! -e window/sibling ]] || fail "scope escaped after a window change"
fi

printf '%s\n' 'Verifying backup and a late root admission'
encrypted ok b backup --out "$lab/b.backup"
mkdir -m 700 "$lab/home-restored"
cp b.unlock restored.unlock
encrypted ok restored restore --in "$lab/b.backup"
encrypted ok restored public --out "$lab/restored.pub"
cmp b.pub restored.pub
encrypted denied d clone "${access[@]}" --to "$lab/early"
[[ ! -e $lab/early ]] || fail "premature admission"
cp d.pub "$source_store/.engram/pubkeys/"
latest=$(git_local -C "$source_store" rev-parse HEAD)
cli --quiet -s "$source_store" add --all
for rejected in missing d; do
    rc=0
    opts=()
    if [[ $rejected == d ]]; then opts=(--key-home "$lab/home-d"); fi
    cli --format json -s "$source_store" commit --no-sync -m "Unauthorized" ${opts[@]+"${opts[@]}"} <d.unlock >report.json || rc=$?
    [[ $rc == 2 && $(git_local -C "$source_store" rev-parse HEAD) == "$latest" ]] || fail "premature local acceptance"
    python3 -I -c 'import json; assert json.load(open("report.json"))["error"]["kind"] == "trust"'
done
accept "$source_store" "Introduce a late root key" a
admission=$(encrypted ok a push)
[[ $admission != "$next_pin" ]] || fail "unchanged admission"
encrypted ok d clone "${access[@]}" --to "$lab/late"
git_local -C "$lab/late" cat-file -e "$before^{commit}"
cmp "$lab/late/notes/from-b.md" "$peer/notes/from-b.md"
encrypted ok c export "${access[@]}" --path notes --revision "$pin" --to "$lab/old-notes"
encrypted ok c export "${access[@]}" --path notes --revision "$next_pin" --to "$lab/split"
cmp split/deep/proof.md child/deep/proof.md
cmp split/deep/.engram/pubkeys/d.pub d.pub
[[ ! -e old-notes/from-b.md ]] || fail "export did not honor revision"
cmp old-notes/inside.md child/inside.md

printf '%s\n' 'Checking removal and newly published content'
mv "$source_store/.engram/pubkeys/d.pub" removed-d.pub
mv "$source_store/notes/deep/.engram/pubkeys/d.pub" removed-deep-d.pub
mv "$source_store/notes/.engram/pubkeys/c.pub" removed-c.pub
cli --quiet -s "$source_store" new note@v1 notes/later.md --description "Synthetic post-removal canary."
accept "$source_store" "Remove two public keys" a
last=$(encrypted ok a push)
[[ $last != "$admission" ]] || fail "unchanged removal"
encrypted denied d pull
deny_child export removed --path notes
[[ ! -e late/notes/later.md ]] || fail "removed key integrated new content"
encrypted ok b sync
cmp "$source_store/notes/later.md" "$peer/notes/later.md"

# Inspect decompressed objects, including unreachable objects in the bare store.
git_local --git-dir="$remote/outer.git" cat-file --batch-all-objects --batch >objects.bin
python3 -I - "$before" "$after" <<'PY'
from pathlib import Path
import sys
data = Path('objects.bin').read_bytes()
if b'engram-scoped/v1' not in data:
    sys.exit('wrong outer inventory')
for marker in [*sys.argv[1:], "Synthetic parent marker", "Synthetic post-removal canary",
               "inside.md", "outside.md", "from-b.md", "engram-pubkey-v1",
               "Add a note from B", "a@example.test", "b@example.test", "AGE-SECRET-KEY-PQ-1"]:
    if marker.encode() in data:
        sys.exit('plaintext in external Git objects')
PY
printf '%s\n' 'PASS: scoped export, two writers, history, admission, removal and private Git inventory'
