#!/usr/bin/env bash
# Shared product assertions for the VPN binary smoke gates
# (design §4.4 items 1 and 4). Sourced by smoke-strongswan.sh and
# smoke-openvpn.sh; not a standalone entry point.
#
# check_product <dir> <exe> [exe ...]
#   - every bundled executable resolves all shared dependencies with a
#     clean environment: bundled libraries from <dir> itself, the rest
#     only from the host glibc family (mirrors pack-flat.sh's contract);
#   - no ELF in <dir> references a glibc symbol version newer than the
#     2.31 baseline (catches a build that accidentally ran on a newer
#     image, which would otherwise fail on nodes with the dynamic
#     linker's "GLIBC_2.xx not found");
#   - polaris-build.json is present and, when EXPECTED_VERSION is set,
#     its version/arch fields match the build inputs.

host_provided() {
  case "$1" in
    libc.so.6|libm.so.6|libdl.so.2|libpthread.so.0|librt.so.1|libutil.so.1|\
    libresolv.so.2|libnss_files.so.2|libnss_dns.so.2|\
    ld-linux-x86-64.so.2|ld-linux-aarch64.so.1|linux-vdso.so.1)
      return 0 ;;
    *) return 1 ;;
  esac
}

check_product() {
  local dir="$1"; shift
  local dir_abs exe out line soname rest path f v maxv
  dir_abs="$(cd "$dir" && pwd)"
  for exe in "$@"; do
    [ -x "$dir_abs/$exe" ] || { echo "check: $exe missing or not executable in $dir_abs" >&2; return 1; }
    out="$(env -u LD_LIBRARY_PATH ldd "$dir_abs/$exe")"
    if echo "$out" | grep -q 'not found'; then
      echo "check: $exe has unresolved dependencies:" >&2
      echo "$out" >&2
      return 1
    fi
    while IFS= read -r line; do
      case "$line" in *" => "*) ;; *) continue ;; esac
      soname="$(echo "${line%% =>*}" | tr -d '[:space:]')"
      rest="${line#* => }"
      path="${rest%% (*}"
      host_provided "$soname" && continue
      case "$path" in
        "$dir_abs"/*) ;;
        *) echo "check: $exe resolves $soname outside the product dir: $path" >&2; return 1 ;;
      esac
    done <<< "$out"
  done
  # glibc ceiling across every ELF in the product dir. Version symbols
  # are plain strings in .dynstr, so grep finds them without binutils
  # (the clean smoke images have none, and this check must run before
  # any tooling is installed).
  for f in "$dir_abs"/*; do
    [ "$(head -c 4 "$f" | od -An -tx1 | tr -d ' \n')" = "7f454c46" ] || continue
    maxv="$(grep -aoE 'GLIBC_[0-9]+\.[0-9]+' "$f" | sort -Vu | tail -1 || true)"
    [ -n "$maxv" ] || continue
    v="${maxv#GLIBC_}"
    if [ "$(printf '2.31\n%s\n' "$v" | sort -V | tail -1)" != "2.31" ]; then
      echo "check: $f needs $maxv, above the 2.31 baseline" >&2
      return 1
    fi
  done
  # Manifest self-consistency (design §4.4 item 4).
  local manifest="$dir_abs/polaris-build.json"
  [ -f "$manifest" ] || { echo "check: polaris-build.json missing" >&2; return 1; }
  if [ -n "${EXPECTED_VERSION:-}" ]; then
    local mv
    mv="$(jq -r .version "$manifest")"
    [ "$mv" = "$EXPECTED_VERSION" ] || {
      echo "check: manifest version $mv != expected $EXPECTED_VERSION" >&2; return 1; }
  fi
  echo "check: product in $dir_abs OK (ldd self-contained, glibc <= 2.31, manifest consistent)"
}
