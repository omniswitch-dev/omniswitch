#!/usr/bin/env bash
# Exercise the real installer with unsigned GoReleaser snapshot artifacts.
# The curl fixture serves only the candidate archive and checksum file during
# installation. The subsequent CLI and HTTP checks exercise the native binary.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [ "$#" -ne 2 ]; then
    echo "Usage: $0 <snapshot-directory> <expected-os-arch>" >&2
    exit 2
fi
RELEASE_DIR="$(cd "$1" && pwd)"
case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) echo "Unsupported host for snapshot verification" >&2; exit 1 ;;
esac
case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "Unsupported architecture for snapshot verification" >&2; exit 1 ;;
esac
if [ "$os-$arch" != "$2" ]; then
    echo "Expected native runner $2, got $os-$arch" >&2
    exit 1
fi
set -- "$RELEASE_DIR"/omniswitch_*_"${os}_${arch}".tar.gz
if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
    echo "Expected exactly one $os-$arch snapshot archive" >&2
    exit 1
fi
archive="${1##*/}"
version="${archive#omniswitch_}"
version="${version%_"${os}_${arch}".tar.gz}"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir "$work/mock-bin" "$work/home"
cat > "$work/mock-bin/curl" <<'CURL_FIXTURE'
#!/bin/sh
set -eu
output=
url=
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o) output="$2"; shift ;;
        --retry) shift ;;
        -*) ;;
        *) url="$1" ;;
    esac
    shift
done
base="https://github.com/omniswitch-dev/omniswitch/releases/download/v${CANDIDATE_VERSION}"
case "$url" in
    "$base/$CANDIDATE_ARCHIVE") source="$CANDIDATE_ARCHIVE" ;;
    "$base/checksums.txt") source=checksums.txt ;;
    *) printf 'Unexpected installer URL: %s\n' "$url" >&2; exit 1 ;;
esac
[ -n "$output" ]
cp "$CANDIDATE_DIR/$source" "$output"
CURL_FIXTURE
chmod +x "$work/mock-bin/curl"

PATH="$work/mock-bin:$PATH" CANDIDATE_DIR="$RELEASE_DIR" \
    CANDIDATE_ARCHIVE="$archive" CANDIDATE_VERSION="$version" \
    OMNISWITCH_VERSION="v$version" OMNISWITCH_INSTALL="$work/bin" sh "$ROOT/install.sh"
# Deliberately run the new processes without any real provider credentials.
env -i PATH="$PATH" HOME="$work/home" "$work/bin/omniswitch-policy" --help >/dev/null
env -i PATH="$PATH" HOME="$work/home" "$work/bin/omniswitch" demo
env -i PATH="$PATH" HOME="$work/home" OMNISWITCH_VERSION="v$version" \
    OMNISWITCH_BIN="$work/bin/omniswitch" OMNISWITCH_PORT="${OMNISWITCH_PORT:-18080}" \
    "$ROOT/scripts/verify-install.sh"
