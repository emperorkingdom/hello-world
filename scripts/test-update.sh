#!/bin/bash
# Exercise the installer against local archives, a fake service and temp paths.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
sandbox=$(mktemp -d)
trap 'rm -rf "$sandbox"' EXIT
sed '/^main "\$@"/d' "$root/install.sh" > "$sandbox/functions.sh"
source "$sandbox/functions.sh"
INSTALL_DIR="$sandbox/app"
CONFIG_DIR="$sandbox/config"
BIN="$INSTALL_DIR/V2bX"
MENU_BIN="$sandbox/bin/v2bx"
payload="$sandbox/payload"
mkdir -p "$payload" "$CONFIG_DIR"
echo 'unchanged' > "$CONFIG_DIR/config.json"
cp "$root/install.sh" "$payload/install.sh"
cp "$root/example/config.json" "$payload/config.json"
fixture_archive="$sandbox/asset"
check_root() { :; }
check_arch() { :; }
is_running() { [ "$running_state" = 1 ]; }
systemctl() {
    [ "$1" = restart ] && [ "$2" = V2bX ] || return 1
    [ "$(release_version "$BIN")" != "$bad_version" ]
}
sleep() { :; }
download() {
    case "$1" in
        *.sha256) cp "$fixture_archive.sha256" "$2" ;;
        *.tar.gz) cp "$fixture_archive" "$2" ;;
        *) return 1 ;;
    esac
}
package() {
    printf '#!/bin/sh\necho "V2bX %s (test)"\n' "$1" > "$payload/V2bX"
    COPYFILE_DISABLE=1 tar -czf "$fixture_archive" -C "$payload" V2bX install.sh config.json
    sha256sum "$fixture_archive" > "$fixture_archive.sha256"
}
running_state=0
bad_version=none
package v0.2.13-wei
fetch_and_extract
[ "$(release_version "$BIN")" = v0.2.13-wei ]
running_state=1
package v0.2.14-wei
bad_version=v0.2.14-wei
if do_update; then echo "failed restart accepted"; exit 1; fi
[ "$(release_version "$BIN")" = v0.2.13-wei ]
bad_version=none
do_update v0.2.14-wei
[ "$(release_version "$BIN")" = v0.2.14-wei ]
cmp "$MENU_BIN" "$payload/install.sh"
package v0.2.13-wei
if do_update; then echo "downgrade accepted"; exit 1; fi
package v0.2.15-wei
if do_update v0.2.16-wei; then echo "wrong version accepted"; exit 1; fi
echo corrupt >> "$fixture_archive"
if do_update; then echo "bad checksum accepted"; exit 1; fi
[ "$(release_version "$BIN")" = v0.2.14-wei ]
[ "$(cat "$CONFIG_DIR/config.json")" = unchanged ]
echo "PASS: local installation, rollback, update, downgrade guard, version check, checksum, config preservation"
