# Shared apt preparation for the VPN build/smoke containers.
# Sourced (not executed) by the build-*.sh and smoke-*.sh scripts
# before their apt-get calls.
#
# Debian bullseye is EOL: its package pools were removed from
# deb.debian.org / security.debian.org (apt-get update 404s there)
# and live on under archive.debian.org, whose Release files are past
# their Valid-Until date. prepare_apt_sources() rewrites the
# container's apt sources to the archive and disables the
# Valid-Until check — but ONLY when the container really is Debian
# bullseye. The smoke matrix also runs ubuntu:24.04 legs, whose stock
# sources must stay untouched, so anything else is a no-op.
#
# The os-release file is PARSED, never sourced. The first version of
# this helper did `. /etc/os-release`, which imported every field
# into the caller's shell — including VERSION="11 (bullseye)", which
# silently overwrote the build scripts' own VERSION (the product
# version taken from argv). Download URLs then contained a literal
# space ("strongswan-11 (bullseye).tar.bz2") and upstream answered
# 400; once host-side pre-fetching bypassed the download, the same
# clobbered variable broke `cd "openvpn-$VERSION"` instead. Only the
# two fields actually needed (ID, VERSION_CODENAME) are extracted,
# into locals whose names cannot collide with a caller variable.
#
# OS_RELEASE_FILE and APT_ETC_DIR default to the real system paths
# and exist so test-apt-archive.sh can run the whole function —
# including the bullseye rewrite branch — against fixtures.
prepare_apt_sources() {
  local osr_file="${OS_RELEASE_FILE:-/etc/os-release}"
  [ -r "$osr_file" ] || return 0
  local osr_id osr_codename
  osr_id="$(sed -n 's/^ID=//p' "$osr_file" | head -n 1 | tr -d '"')"
  osr_codename="$(sed -n 's/^VERSION_CODENAME=//p' "$osr_file" | head -n 1 | tr -d '"')"
  if [ "$osr_id" != "debian" ] || [ "$osr_codename" != "bullseye" ]; then
    return 0
  fi
  local apt_dir="${APT_ETC_DIR:-/etc/apt}"
  local f
  for f in "$apt_dir/sources.list" "$apt_dir"/sources.list.d/*.list; do
    [ -f "$f" ] || continue
    sed -i \
      -e 's|deb\.debian\.org|archive.debian.org|g' \
      -e 's|security\.debian\.org|archive.debian.org|g' \
      "$f"
  done
  printf 'Acquire::Check-Valid-Until "false";\n' \
    > "$apt_dir/apt.conf.d/99-polaris-archive"
}
