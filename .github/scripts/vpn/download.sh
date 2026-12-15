# Shared upstream-tarball fetching for the VPN build scripts.
# Sourced (not executed) by build-*.sh and vendor-fetch.sh.
#
# Round 3 of the build-line download saga (see PR history): fetching
# inside the bullseye container kept dying even after the round-2
# hardening below. The first in-container download (OpenSSL, from
# github.com) succeeded and compiled, then the second one — the
# strongSwan site on one line, a GitHub release on the other — was
# rejected with a bare "400 Bad Request" on every retry, on both
# architectures at once (runs 49500480328 / 49500480406).
#
# Round 4 post-mortem: the 400s were NOT the container's old curl
# interacting with the CDNs, as suspected at the time. apt-archive.sh
# sourced /etc/os-release into the build scripts' shell, and
# bullseye's VERSION="11 (bullseye)" overwrote the product VERSION,
# so the second download's URL contained a literal space and the
# servers rightly answered 400. (OpenSSL went first, from a variable
# the os-release file does not define, which is why it alone worked.)
# apt-archive.sh now parses instead of sourcing, with a regression
# test (test-apt-archive.sh). Host pre-fetching stays regardless — it
# is still the more robust arrangement — and the workflows now
# download on the host runner (modern curl) via vendor-fetch.sh and
# hand the container hash-verified tarballs; fetch() below prefers
# those. download() remains as the fallback for manual/local builds,
# now with a response probe on failure so the next rejection leaves
# evidence.
#
# The original round-2 reasoning still applies to download() itself:
# both endpoints have been seen killing transfers from CI (run
# 49494509004 died mid-transfer with "curl: (92) HTTP/2 stream 0 was
# not closed cleanly: PROTOCOL_ERROR"), so HTTP/1.1 is forced and
# transient failures are retried. The pinned SHA-256 check in each
# caller still gates whatever bytes land — retries never weaken
# verification.
#
# --retry-all-errors needs curl >= 7.71; the bullseye baseline ships
# 7.74 and the GitHub-hosted runners are far newer.
download() {
  local out="$1" url="$2"
  if curl -fsSL --http1.1 \
      --retry 3 --retry-delay 5 --retry-all-errors \
      -o "$out" "$url"; then
    return 0
  fi
  # Retries exhausted. -f swallowed the response, so re-issue the
  # request once without it and log the headers plus the first bytes
  # of the body — who rejected us (upstream, CDN, middlebox) and why
  # is usually written right there. The probe is diagnostics only and
  # never masks the failure.
  echo "download: $url failed after retries; response probe follows" >&2
  local probe_body
  probe_body="$(mktemp)"
  curl -sSL --http1.1 --max-time 60 -D - -o "$probe_body" "$url" >&2 || true
  echo "--- response body (first 2048 bytes) ---" >&2
  head -c 2048 "$probe_body" >&2 || true
  echo "" >&2
  echo "--- end of probe ---" >&2
  rm -f "$probe_body"
  return 1
}

# fetch <out> <url> — prefer a host-pre-fetched tarball from
# $VPN_VENDOR_DIR (vendor-fetch.sh already verified its pinned
# SHA-256 on the host; callers re-verify after the copy anyway), and
# fall back to download() when no vendored copy exists so manual
# builds outside the workflows keep working.
fetch() {
  local out="$1" url="$2"
  local vendored="${VPN_VENDOR_DIR:-}/$(basename "$out")"
  if [ -n "${VPN_VENDOR_DIR:-}" ] && [ -f "$vendored" ]; then
    echo "fetch: using pre-fetched $vendored"
    cp "$vendored" "$out"
    return 0
  fi
  download "$out" "$url"
}
