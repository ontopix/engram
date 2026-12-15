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
