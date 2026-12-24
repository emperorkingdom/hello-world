#!/bin/bash
# Build the version named by the checked-out tag. Put the output outside
# the source tree to avoid marking the next build as modified.
set -euo pipefail
cd "$(dirname "$0")/.."
version=$(git describe --exact-match --tags HEAD)
[[ "$version" =~ ^v[0-9]+(\.[0-9]+)+-wei$ ]] || exit 1
if [ -n "$(git status --porcelain)" ]; then
    echo "Release builds require a clean checkout" >&2
    exit 1
fi
grep -Fq "/download/$version/V2bX-wei-linux-amd64.tar.gz" install.sh
out=${1:-../release}
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 GOEXPERIMENT=jsonv2 go build \
    -buildvcs=true -trimpath -mod=readonly -tags 'xray sing hysteria2' \
    -ldflags "-X github.com/emperorkingdom/hello-world/cmd.version=$version -s -w" \
    -o "$stage/V2bX" .
go version -m "$stage/V2bX" > "$stage/build.txt"
grep -Fq "vcs.revision=$(git rev-parse HEAD)" "$stage/build.txt"
grep -Fq "vcs.modified=false" "$stage/build.txt"
mkdir -p "$out"
asset="$out/V2bX-wei-linux-amd64.tar.gz"
python3 - "$stage/V2bX" "$asset" "$(git show -s --format=%ct HEAD)" <<'PY'
import gzip, sys, tarfile
binary, output, epoch = sys.argv[1:]
with open(output, "wb") as raw, gzip.GzipFile(filename="", fileobj=raw, mode="wb", mtime=0, compresslevel=6) as gz:
    with tarfile.open(fileobj=gz, mode="w|", format=tarfile.USTAR_FORMAT) as tar:
        for path, name, mode in [(binary, "V2bX", 0o755), ("install.sh", "install.sh", 0o755),
                                 ("example/config.json", "config.json", 0o644)]:
            entry = tar.gettarinfo(path, arcname=name)
            entry.uid = entry.gid = 0
            entry.uname = entry.gname = "root"
            entry.mode, entry.mtime = mode, int(epoch)
            with open(path, "rb") as source:
                tar.addfile(entry, source)
PY
cd "$out"
sha256sum V2bX-wei-linux-amd64.tar.gz > V2bX-wei-linux-amd64.tar.gz.sha256
sha256sum -c V2bX-wei-linux-amd64.tar.gz.sha256
