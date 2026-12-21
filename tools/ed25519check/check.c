/* Validate encoded Ed25519 points only. No signatures or private input. */
#include <sodium.h>
#include <stdio.h>
#include <string.h>

_Static_assert(crypto_core_ed25519_BYTES == 32, "unexpected point size");

int main(int argc, char **argv)
{
    unsigned char key[crypto_core_ed25519_BYTES];
    unsigned count = 1;
    if (argc == 2 && strcmp(argv[1], "--batch") == 0) {
        unsigned char header[2];
        if (fread(header, 1, sizeof header, stdin) != sizeof header)
            return 2;
        count = (unsigned)header[0] * 256 + header[1];
        if (count < 1 || count > 1024)
            return 2;
    } else if (argc != 1) {
        return 2;
    }
    if (sodium_init() < 0 || strcmp(SODIUM_VERSION_STRING, "1.0.22") != 0 ||
        strcmp(sodium_version_string(), "1.0.22") != 0) {
        return 3;
    }
    int valid = 1;
    for (unsigned i = 0; i < count; ++i) {
        if (fread(key, 1, sizeof key, stdin) != sizeof key)
            return 2;
        valid &= crypto_core_ed25519_is_valid_point(key);
    }
    if (fgetc(stdin) != EOF || !feof(stdin) || ferror(stdin))
        return 2;
    if ((valid != 0 && valid != 1) || putchar(valid ? '1' : '0') == EOF ||
        fflush(stdout) == EOF) {
        return 3;
    }
    return 0;
}
