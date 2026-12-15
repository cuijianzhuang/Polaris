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
prepare_apt_sources() {
  [ -r /etc/os-release ] || return 0
  # shellcheck disable=SC1091
  . /etc/os-release
  if [ "${ID:-}" != "debian" ] || [ "${VERSION_CODENAME:-}" != "bullseye" ]; then
    return 0
  fi
  local f
  for f in /etc/apt/sources.list /etc/apt/sources.list.d/*.list; do
    [ -f "$f" ] || continue
    sed -i \
      -e 's|deb\.debian\.org|archive.debian.org|g' \
      -e 's|security\.debian\.org|archive.debian.org|g' \
      "$f"
  done
  printf 'Acquire::Check-Valid-Until "false";\n' \
    > /etc/apt/apt.conf.d/99-polaris-archive
}
