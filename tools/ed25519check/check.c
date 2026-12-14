/* Synthetic macOS lab only. Validate one public key, never a signature. */
#include <sodium.h>
#include <stdio.h>
#include <string.h>

_Static_assert(crypto_core_ed25519_BYTES == 32, "unexpected point size");

int main(int argc, char **argv)
{
    unsigned char key[crypto_core_ed25519_BYTES];
    (void) argv;
    if (argc != 1 || fread(key, 1, sizeof key, stdin) != sizeof key ||
        fgetc(stdin) != EOF || !feof(stdin) || ferror(stdin)) {
        return 2;
    }
    if (sodium_init() < 0 || strcmp(SODIUM_VERSION_STRING, "1.0.22") != 0 ||
        strcmp(sodium_version_string(), "1.0.22") != 0) {
        return 3;
    }

    /* This also requires main subgroup membership, stricter than draft.2. */
    const int valid = crypto_core_ed25519_is_valid_point(key);
    if ((valid != 0 && valid != 1) || putchar(valid ? '1' : '0') == EOF ||
        fflush(stdout) == EOF) {
        return 3;
    }
    return 0;
}
