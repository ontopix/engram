# Public key declarations

A directory can add public key pairs through direct regular files in its
`.engram/pubkeys/` directory. Each filename matches
`[a-z0-9][a-z0-9_-]{0,62}\.pub`. Names are local labels. There are no roles.

## File format

Each file is exactly 2,042 ASCII bytes. Replace the two placeholders below
with their values, keep each single space and end the line with one LF.

```text
engram-pubkey-v1 <recipient> <signing-key>
```

- The age v1.4.0 hybrid recipient is 1,959 lowercase characters beginning
  with `age1pq1`. Its Bech32 human-readable part is `age1pq`. The 1,216 bytes
  of key material occupy 1,946 five-bit words followed by six checksum words.
  The two low padding bits of the final data word must be zero.
- The Ed25519 public key is 64 lowercase hexadecimal characters encoding
  32 bytes. An all-zero key is invalid.
- `Parse` rejects any other representation, including a BOM, CRLF, missing
  LF, quotes, comments or extra whitespace. `Key.Bytes` returns the canonical
  line. `Key.Fingerprint` returns the lowercase hexadecimal SHA-256 digest
  of that line including LF. Renaming a file preserves the fingerprint.
  For an invalid key, these methods return nil and the empty string.

## Resolving a snapshot

Pass `Build` a map of root-relative, slash-separated paths and file bytes.
The caller must inspect entry kinds before creating the map, reject links,
special files and subdirectories inside the key directory, and avoid following
symlinks. The map carries no filesystem metadata. Supply every entry in the
reserved directory. Filtering with `IsKeyPath` alone would hide malformed
entries. Unrelated files are ignored.

Use canonical UTF-8 POSIX paths without empty, dot, dot-dot or NUL components.
The root directory is `""`. For each directory, `Effective` returns independent
copies of all pairs declared there and in its ancestors, sorted by fingerprint.
A repeated pair counts once. Reusing an age recipient or signing key in a
different pair fails the entire build, even across sibling directories.
Each effective set can contain at most 256 distinct pairs.

`Scopes` lists directories that add at least one pair to their inherited set,
in lexical order. `Scope` finds the nearest such directory including the
queried directory. The empty string can mean the root or no applicable
scope. Check `len(tree.Effective(dir))` to distinguish them.

For example, if the root declares A, `work` repeats A and `work/team`
declares B, the scopes are `""` and `"work/team"`. Files below `work/team`
inherit A and B. Other parts of `work` inherit A alone.

## Controller checks

An empty map builds a valid tree for plaintext use. A snapshot with only
nested declarations also builds successfully and has an empty root set.
The controller requires a nonempty root set for encrypted publication.
The first publication requires an identity from that set and an independent
pin. A publication changing keys must be signed by a key from the previously
accepted root set. A proposed key cannot authorize its own addition.

This package checks text and inheritance. Before use, the native provider
must validate the hybrid key type, recipient and Ed25519 point. The package
does no encryption, signing, filesystem access or publication.

## Tests

Run `go test -race ./internal/pubkeys`. Tests use the embedded public fixture
`testdata/native.pub` from the pinned age-keygen v1.4.0 hybrid generator
and a synthetic Ed25519 public key. Other tests generate synthetic binary
payloads in memory, including invalid padding with a recomputed checksum.
No external binary, network or credentials are required to run the tests.
