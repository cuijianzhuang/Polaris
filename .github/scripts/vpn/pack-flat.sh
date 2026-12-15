#!/usr/bin/env bash
# Pack executables into a flat, self-contained directory per the VPN
# binary distribution design (§3): no subdirectories, no symlinks, only
# SONAME entity files, and every ELF resolves its bundled libraries via
# an $ORIGIN rpath so version directories stay isolated side by side.
#
# Usage: pack-flat.sh <flat-dir> <exe-name> [exe-name ...]
# The named executables must already be copied into <flat-dir>.
# EXTRA_LIBDIRS (colon separated) lists build-tree library directories
# (e.g. the make-install staging lib dir) that dependencies are located
# from; they are copied into <flat-dir> under their SONAMEs and are NOT
# referenced at runtime (rpath is $ORIGIN only).
#
# The host glibc family is never bundled: it is the baseline contract
# (built on glibc 2.31, runs on 2.31+). Anything else a binary needs is
# bundled, so a node needs nothing from its distro beyond glibc.
set -euo pipefail

FLAT="${1:?usage: pack-flat.sh <flat-dir> <exe-name> [...]}"
shift
[ "$#" -ge 1 ] || { echo "pack-flat: no executables given" >&2; exit 1; }
EXTRA_LIBDIRS="${EXTRA_LIBDIRS:-}"
for exe in "$@"; do
  [ -f "$FLAT/$exe" ] || { echo "pack-flat: $FLAT/$exe missing" >&2; exit 1; }
done
FLAT="$(cd "$FLAT" && pwd)"

# Sonames the host always provides (glibc + loader). Everything else is
# bundled.
host_provided() {
  case "$1" in
    libc.so.6|libm.so.6|libdl.so.2|libpthread.so.0|librt.so.1|libutil.so.1|\
    libresolv.so.2|libnss_files.so.2|libnss_dns.so.2|\
    ld-linux-x86-64.so.2|ld-linux-aarch64.so.1|linux-vdso.so.1)
      return 0 ;;
    *) return 1 ;;
  esac
}

is_elf() { [ "$(head -c 4 "$1" | od -An -tx1 | tr -d ' \n')" = "7f454c46" ]; }

# Dependency closure: walk ldd of every ELF already in the flat dir and
# copy each non-host dependency in under its SONAME, until fixpoint.
changed=1
while [ "$changed" -eq 1 ]; do
  changed=0
  for f in "$FLAT"/*; do
    is_elf "$f" || continue
    while IFS= read -r line; do
      case "$line" in *" => "*) ;; *) continue ;; esac
      soname="${line%% =>*}"
      soname="$(echo "$soname" | tr -d '[:space:]')"
      rest="${line#* => }"
      path="${rest%% (*}"
      if [ "$path" = "not found" ]; then
        echo "pack-flat: dependency $soname of $f not found (LD_LIBRARY_PATH=$FLAT:$EXTRA_LIBDIRS)" >&2
        exit 1
      fi
      host_provided "$soname" && continue
      if [ ! -f "$FLAT/$soname" ]; then
        cp -L "$path" "$FLAT/$soname"
        echo "pack-flat: bundled $soname (from $path)"
        changed=1
      fi
    done < <(LD_LIBRARY_PATH="$FLAT${EXTRA_LIBDIRS:+:$EXTRA_LIBDIRS}" ldd "$f" 2>/dev/null || true)
  done
done

# Strip and pin rpath=$ORIGIN on every ELF in the flat dir.
for f in "$FLAT"/*; do
  is_elf "$f" || continue
  case "$f" in
    *.so|*.so.*) strip --strip-unneeded "$f" ;;
    *) strip "$f" ;;
  esac
  patchelf --set-rpath '$ORIGIN' "$f"
done

# Final self-containment proof: with a clean environment every bundled
# executable must resolve all dependencies — bundled ones from the flat
# dir itself, the rest only from the host-provided glibc set.
for exe in "$@"; do
  out="$(env -u LD_LIBRARY_PATH ldd "$FLAT/$exe")"
  if echo "$out" | grep -q 'not found'; then
    echo "pack-flat: $exe has unresolved dependencies after packing:" >&2
    echo "$out" >&2
    exit 1
  fi
  while IFS= read -r line; do
    case "$line" in *" => "*) ;; *) continue ;; esac
    soname="$(echo "${line%% =>*}" | tr -d '[:space:]')"
    rest="${line#* => }"
    path="${rest%% (*}"
    host_provided "$soname" && continue
    case "$path" in
      "$FLAT"/*) ;;
      *) echo "pack-flat: $exe resolves $soname outside the flat dir: $path" >&2; exit 1 ;;
    esac
  done <<< "$out"
done
echo "pack-flat: $FLAT is self-contained (executables: $*)"
