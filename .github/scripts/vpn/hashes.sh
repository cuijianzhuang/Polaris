# Pinned upstream tarballs for the VPN build lines: canonical file
# name, download URL and SHA-256 per product+version.
# Sourced (not executed) by build-*.sh (inside the bullseye container)
# and by vendor-fetch.sh (on the host runner) alike, so a version bump
# changes exactly one place. An unknown product or version yields an
# empty hash, and every caller refuses to fetch unverified bytes.

# tarball_file <product> — the local file name every consumer uses, so
# the host vendor dir and the in-container builds agree on names.
tarball_file() {
  case "$1" in
    openssl) echo "openssl.tar.gz" ;;
    strongswan) echo "strongswan.tar.bz2" ;;
    openvpn) echo "openvpn.tar.gz" ;;
    *) echo "" ;;
  esac
}

# tarball_url <product> <version>
tarball_url() {
  case "$1" in
    openssl) echo "https://github.com/openssl/openssl/releases/download/openssl-$2/openssl-$2.tar.gz" ;;
    strongswan) echo "https://download.strongswan.org/strongswan-$2.tar.bz2" ;;
    openvpn) echo "https://github.com/OpenVPN/openvpn/releases/download/v$2/openvpn-$2.tar.gz" ;;
    *) echo "" ;;
  esac
}

# pinned_sha256 <product> <version> — empty when unpinned.
# OpenSSL's hash is taken from the official openssl.org .sha256 file;
# strongSwan's and OpenVPN's from their official release listings.
pinned_sha256() {
  case "$1:$2" in
    openssl:3.5.4) echo "967311f84955316969bdb1d8d4b983718ef42338639c621ec4c34fddef355e99" ;;
    strongswan:6.2.0) echo "d67e527b9d5c4293e5f018e58736e2617f51a2c1761665ca1b6ff34cf3a0421c" ;;
    openvpn:2.6.22) echo "f46df740f05f86020137a41cfc8814352391cf861ed57f57b4e815cb97c1d2cf" ;;
    openvpn:2.7.10) echo "0584613ade97a5ab67bf3e7b99feaaf6a70d50f8a2600a66cc32ed2458d64d63" ;;
    *) echo "" ;;
  esac
}
