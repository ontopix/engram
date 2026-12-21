#!/bin/sh
# Build offline from the upstream 1.0.22 release archive, outside Git.
set -eu
umask 077
export LC_ALL=C

die() {
    echo "$*" >&2
    exit 1
}

[ "$#" -eq 2 ] || die "Usage: $0 libsodium-1.0.22.tar.gz /absolute/private/directory"
[ "$(uname -s)" = Linux ] || die "Linux required"
case "$(uname -m)" in
    x86_64|aarch64) ;;
    *) die "Expected Linux amd64 or arm64" ;;
esac
out=$2
case "$out" in
    /*) ;;
    *) die "Supply an absolute path" ;;
esac
[ "$(cd "$out" && pwd -P)" = "$out" ] &&
    [ "$(stat -c '%u:%a' "$out")" = "$(id -u):700" ] || die "Expected an owned physical 0700 directory"
dir=$out
while :; do
    for marker in .git HEAD objects refs; do
        if [ -e "$dir/$marker" ] || [ -L "$dir/$marker" ]; then
            die "Use a directory outside Git"
        fi
    done
    [ "$dir" != / ] || break
    dir=$(dirname "$dir")
done
helper=$out/ed25519check
[ ! -e "$helper" ] && [ ! -L "$helper" ] || die "Destination already exists"
tmp=$(mktemp -d "$out/.build.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
cp -- "$1" "$tmp/source.tar.gz"
cp -- "$(dirname "$0")/check.c" "$tmp/check.c"
(
    cd "$tmp"
    echo 'adbdd8f16149e81ac6078a03aca6fc03b592b89ef7b5ed83841c086191be3349  source.tar.gz' | sha256sum -c -
    tar --no-same-owner -xzf source.tar.gz
    cd libsodium-1.0.22
    CC=cc CFLAGS='-Os -ffunction-sections -fdata-sections' \
        ./configure --disable-shared --enable-static --prefix="$tmp/local"
    make -j2
    make install
) >&2
cc -std=c11 -O2 -Wall -Wextra -Werror -static -no-pie -s -Wl,--gc-sections \
    -I"$tmp/local/include" "$tmp/check.c" "$tmp/local/lib/libsodium.a" \
    -pthread -o "$tmp/check"
[ "$(stat -c '%s' "$tmp/check")" -le 1048576 ] || die "Executable exceeds 1 MiB"
readelf -hW "$tmp/check" > "$tmp/header"
grep -Eq 'Type:[[:space:]]+EXEC' "$tmp/header" || die "Expected ET_EXEC"
readelf -lW "$tmp/check" > "$tmp/segments"
if grep -Eq 'INTERP|DYNAMIC' "$tmp/segments"; then
    die "Dynamic loading is forbidden"
fi

# Check the canonical base point (58 66 ... 66) and the all-zero point.
printf '\130%031d' 0 | tr 0 f > "$tmp/valid"
dd if=/dev/zero bs=32 count=1 > "$tmp/invalid" 2>/dev/null
for point in valid invalid; do
    if [ "$point" = valid ]; then printf 1; else printf 0; fi > "$tmp/expected"
    "$tmp/check" < "$tmp/$point" > "$tmp/reply" 2> "$tmp/diagnostics"
    [ ! -s "$tmp/diagnostics" ] && cmp "$tmp/expected" "$tmp/reply" || die "Point check failed"
done
chmod 0500 "$tmp/check"
ln -T "$tmp/check" "$helper"
sha256sum "$helper"
