"""Small, synthetic-only Ed25519 adapter. No signing material is serialized."""

import ctypes as c
from functools import lru_cache
import hashlib
import os
from pathlib import Path


L = 2 ** 252 + 27742317777372353535851937790883648493


class Rejected(Exception):
    """Stable public category only. Never include bytes from the transcript."""


class Unavailable(Rejected):
    """A required local capability or budget is unavailable."""


def require(condition, category):
    if not condition:
        raise Rejected(category)


def digest(data):
    return hashlib.sha256(data).hexdigest()


@lru_cache(maxsize=1)
def sodium():
    paths = ("/opt/homebrew/opt/libsodium/lib/libsodium.dylib",
             "/usr/local/lib/libsodium.dylib", "/usr/lib/x86_64-linux-gnu/libsodium.so.23",
             "/usr/lib/aarch64-linux-gnu/libsodium.so.23")
    override = os.getenv("SODIUM_LIBRARY")
    path = override if override is not None else next((p for p in paths if Path(p).is_file()), "")
    if not os.path.isabs(path):
        raise Unavailable("libsodium")
    try:
        lib = c.CDLL(path)
        lib.sodium_version_string.restype = c.c_char_p
        lib.sodium_memzero.argtypes = [c.c_void_p, c.c_size_t]
        lib.sodium_memzero.restype = None
        lib.crypto_sign_ed25519_keypair.argtypes = [c.c_void_p, c.c_void_p]
        lib.crypto_core_ed25519_is_valid_point.argtypes = [c.c_void_p]
        lib.crypto_sign_ed25519_detached.argtypes = [
            c.c_void_p, c.c_void_p, c.c_void_p, c.c_ulonglong, c.c_void_p]
        lib.crypto_sign_ed25519_verify_detached.argtypes = [
            c.c_void_p, c.c_void_p, c.c_ulonglong, c.c_void_p]
        # Older point checks can admit mixed-order points. We rely on both
        # inputs belonging to the prime subgroup before calling verify.
        version = tuple(map(int, lib.sodium_version_string().split(b".")))
        if (version < (1, 0, 21) or lib.sodium_init() < 0
                or lib.crypto_sign_ed25519_publickeybytes() != 32
                or lib.crypto_sign_ed25519_secretkeybytes() != 64
                or lib.crypto_sign_ed25519_bytes() != 64):
            raise Unavailable("libsodium")
    except (OSError, AttributeError, ValueError):
        raise Unavailable("libsodium") from None
    return lib


def point(key):
    require(len(key) == 32 and sodium().crypto_core_ed25519_is_valid_point(key) == 1,
            "ed25519-point")
    return key


def verifies(key, message, signature):
    point(key)
    require(len(signature) == 64, "signature-size")
    point(signature[:32])
    require(int.from_bytes(signature[32:], "little") < L, "ed25519-scalar")
    return sodium().crypto_sign_ed25519_verify_detached(
        signature, message, len(message), key) == 0


class Signer:
    """One random role key, scoped to a single experiment."""

    def __init__(self):
        self._secret = c.create_string_buffer(64)
        public = c.create_string_buffer(32)
        require(sodium().crypto_sign_ed25519_keypair(public, self._secret) == 0, "keygen")
        self.public = point(public.raw)

    def sign(self, message):
        out = c.create_string_buffer(64)
        require(self._secret is not None, "retired")
        require(sodium().crypto_sign_ed25519_detached(
            out, None, message, len(message), self._secret) == 0, "sign")
        return out.raw

    def close(self):
        if self._secret is not None:
            sodium().sodium_memzero(self._secret, 64)
            self._secret = None
