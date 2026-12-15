# Shared upstream-tarball download for the VPN build scripts.
# Sourced (not executed) by build-*.sh before their fetches.
#
# Both download endpoints used here have been seen killing transfers
# from the CI containers on both build architectures at once (runs
# 49494508740 / 49494509004): the OpenVPN GitHub-release fetch died
# mid-transfer with "curl: (92) HTTP/2 stream 0 was not closed
# cleanly: PROTOCOL_ERROR", and the strongSwan fetch was rejected
# with HTTP 400 right after the OpenSSL stage. Forcing HTTP/1.1
# sidesteps the HTTP/2 negotiation entirely, and the retries ride
# out transient network failures instead of failing the whole build
# line on a single dropped connection. The pinned SHA-256 check in
# each caller still gates whatever bytes land — retries never weaken
# verification.
#
# --retry-all-errors needs curl >= 7.71; the bullseye baseline ships
# 7.74 and the GitHub-hosted runners are far newer.
download() {
  local out="$1" url="$2"
  curl -fsSL --http1.1 \
    --retry 3 --retry-delay 5 --retry-all-errors \
    -o "$out" "$url"
}
