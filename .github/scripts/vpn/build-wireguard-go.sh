#!/usr/bin/env bash
# Build the pinned wireguard-go as a self-contained flat tarball
# (design: docs/design/wireguard-mesh.md §8).
#
# Usage: build-wireguard-go.sh <wireguard-go-version> <dist-dir>
# Runs on the GitHub runner with Go installed (actions/setup-go);
# no baseline container is needed: wireguard-go is pure Go and the
# product is a single CGO-free static binary, so there is no glibc
# baseline to honour (the manifest deliberately carries no
# min_glibc, which makes the agent's installer skip its glibc gate).
# Writes <dist-dir>/wireguard-go-<version>-linux-<arch>.tar.gz.
#
# The source is the upstream release tag, fetched from the
# canonical git.zx2c4.com repository, falling back to the official
# GitHub mirror (the two are kept in sync by the WireGuard project).
set -euo pipefail

VERSION="${1:?usage: build-wireguard-go.sh <version> <dist-dir>}"
DIST="$(mkdir -p "${2:?usage: build-wireguard-go.sh <version> <dist-dir>}" && cd "$2" && pwd)"

case "$(uname -m)" in
  x86_64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "unsupported build arch $(uname -m)" >&2; exit 1 ;;
esac

WORK="$(mktemp -d)"
SRC="$WORK/src"
if ! git clone --quiet --depth 1 --branch "$VERSION" https://git.zx2c4.com/wireguard-go "$SRC" 2>/dev/null; then
  echo "zx2c4 clone failed; falling back to the GitHub mirror"
  git clone --quiet --depth 1 --branch "$VERSION" https://github.com/WireGuard/wireguard-go "$SRC"
fi

FLAT="$WORK/flat"
mkdir -p "$FLAT"
(cd "$SRC" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$FLAT/wireguard-go" .)
[ -x "$FLAT/wireguard-go" ] || { echo "wireguard-go binary missing after build" >&2; exit 1; }

jq -n \
  --arg name "wireguard-go" --arg version "$VERSION" --arg arch "$ARCH" \
  --arg built_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{name:$name, version:$version, arch:$arch, baseline:"static-go",
    built_at:$built_at, features:["userspace-wireguard","uapi"]}' \
  > "$FLAT/polaris-build.json"

OUT="$DIST/wireguard-go-$VERSION-linux-$ARCH.tar.gz"
(cd "$FLAT" && tar --sort=name --owner=0 --group=0 --numeric-owner -czf "$OUT" *)
echo "built $OUT"
tar -tzf "$OUT"
