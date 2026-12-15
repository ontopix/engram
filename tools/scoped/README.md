# Local scoped encryption rehearsal

Use Bash 3.2 or newer on macOS or Linux, Git, Python 3.6+ (standard library)
and a trusted Engram executable with `encrypted clone/export --root-key`.
Set the provider paths and the independently verified helper digest.

```bash
export ENGRAM_AGE_DIR=/absolute/path/to/age-bin
export ENGRAM_ED25519_HELPER=/absolute/path/to/ed25519check
export ENGRAM_ED25519_SHA256='<verified lowercase SHA-256>'
tools/scoped/rehearse.sh /absolute/path/to/engram
ENGRAM_REHEARSE_SHA256=1 tools/scoped/rehearse.sh /absolute/path/to/engram
```

The script creates a private temporary directory, disposable Git author,
four synthetic identities and a local directory remote. It passes A's
original public key and first publication pin directly to the other environments. It
uses no network or user store and removes its workspace on exit.

`PASS` requires inherited fingerprints, three explicit trust denials for C
(full clone, root and sibling exports), a verified `notes/` export without
the prefix, and A pulling B's new commit. It also checks identity backup,
an unauthorized local change, late admission, historical exports across
scope changes, revocation and the decompressed outer Git inventory.
This exercises one host only.

## Scale rehearsal

Use the same provider variables as above and Python 3.9 or later.
The harness generates an isolated managed store with a 4,883,735-byte
synthetic attachment, two root writers, a scoped reader and an initially
untrusted fourth key. It uses system Git fast-import in a separate
temporary repository to generate the long linear prefix. All encrypted
operations use the specified CLI and a private local directory remote.
It never connects to GitHub. All identities and copies are disposable.

```sh
python3 -I -B tools/scoped/scale.py /absolute/path/to/engram --commits 28 --extra-files 440
python3 -I -B tools/scoped/scale.py /absolute/path/to/engram --commits 10000 --exercise-writers
```

The first invocation spreads the same payload size over more files.
Both invocations publish and clone the full history, add one small
increment outside the extra scope, require growth under 64 KiB in the
decoded outer object inventory and compare the resulting tips and bytes.
The measured growth includes record framing and keyring overhead.

The writer exercise makes two concurrent local commits against the same
base, races the encrypted pushes and requires exactly one winner. It
reconciles the other writer, replays its disjoint edit and compares both
clones. Next it replaces one root key and removes the large attachment.
The old key must be denied. A fresh clone with the new key must preserve
the historical bytes. The scoped reader checks both the earlier and
current directory. This exercises 10,004 inner commits in five accepted
outer publications. It does not simulate 10,004 network pushes.
