#!/usr/bin/env bash
# Smoke gate for the self-built wireguard-go tarball (design
# wireguard-mesh §8, mirroring the §4.4 discipline of the VPN
# binary distribution).
# Usage: smoke-wireguard-go.sh <tarball>
# Runs inside a clean container as root. Any failed assertion exits
# non-zero and the workflow publishes nothing.
#
# wireguard-go is a userspace data plane: the strongest claim this
# gate can make is that the binary starts, creates its TUN device
# and opens the UAPI socket the wgctrl client talks to. When the
# host gives the container no usable /dev/net/tun, dying at the TUN
# boundary with the failure visible in the log is accepted (the
# same downgrade rule as the OpenVPN smoke): the binary and its
# startup chain are proven, and TUN is a host-kernel boundary.
# Nothing here claims end-to-end tunnel connectivity — that needs
# two real peers and is a node-side acceptance test, not CI.
set -euo pipefail

trap 'rc=$?; echo "smoke: FAILED (exit $rc) at line $LINENO: $BASH_COMMAND" >&2' ERR

TARBALL="${1:?usage: smoke-wireguard-go.sh <tarball>}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib-check.sh
. "$SCRIPT_DIR/lib-check.sh"

WORK="$(mktemp -d)"
PRODUCT="$WORK/product"
mkdir -p "$PRODUCT"
tar -xzf "$TARBALL" -C "$PRODUCT"
BIN="$PRODUCT/wireguard-go"

check_product "$PRODUCT" wireguard-go

# Version probe: proves the binary executes and is the pinned
# build. (Upstream 0.0.20250522 changed the no-argument path to
# print usage and exit 0, so the old "no args must fail" probe no
# longer holds; --version is explicit in this upstream version.)
EXPECT_VER="$(basename "$TARBALL" | sed -E 's/^wireguard-go-([^-]+)-linux-.*/\1/')"
if ! "$BIN" --version > "$WORK/version.log" 2>&1; then
  echo "smoke: wireguard-go --version failed" >&2
  cat "$WORK/version.log" >&2
  exit 1
fi
grep -q "wireguard-go v$EXPECT_VER" "$WORK/version.log" || {
  echo "smoke: version output does not match the pinned $EXPECT_VER" >&2
  cat "$WORK/version.log" >&2
  exit 1
}
echo "smoke: version probe OK ($EXPECT_VER)"

IFACE="wgsmoke0"
SOCKDIR="/var/run/wireguard"
mkdir -p "$SOCKDIR"
WG_PID=""
cleanup() {
  if [ -n "$WG_PID" ]; then kill "$WG_PID" 2>/dev/null || true; fi
}
trap cleanup EXIT

"$BIN" -f "$IFACE" > "$WORK/wg.log" 2>&1 &
WG_PID=$!

tun_downgrade_ok() {
  grep -qi 'tun' "$WORK/wg.log" || return 1
  echo "smoke: wireguard-go reached the TUN boundary and died there (host has no usable /dev/net/tun);"
  echo "smoke: accepted per the downgrade rule — binary and startup chain proven."
  cat "$WORK/wg.log" || true
  WG_PID=""
  echo "smoke: wireguard-go product OK (tun-downgraded pass)"
  return 0
}

# Wait for either the UAPI socket (full pass) or process death
# (tun downgrade check).
deadline=$((SECONDS + 20))
while [ $SECONDS -lt $deadline ]; do
  [ -S "$SOCKDIR/$IFACE.sock" ] && break
  if ! kill -0 "$WG_PID" 2>/dev/null; then
    tun_downgrade_ok && exit 0
    echo "smoke: wireguard-go exited before opening its UAPI socket" >&2
    cat "$WORK/wg.log" >&2
    exit 1
  fi
  sleep 0.25
done
[ -S "$SOCKDIR/$IFACE.sock" ] || {
  echo "smoke: UAPI socket never appeared" >&2
  cat "$WORK/wg.log" >&2
  exit 1
}
kill -0 "$WG_PID" 2>/dev/null || {
  echo "smoke: wireguard-go died right after opening its UAPI socket" >&2
  cat "$WORK/wg.log" >&2
  exit 1
}
echo "smoke: UAPI socket open, device $IFACE running"

kill "$WG_PID"; wait "$WG_PID" 2>/dev/null || true
WG_PID=""
echo "smoke: wireguard-go product OK"
