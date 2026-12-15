#!/usr/bin/env bash
# Smoke gate for the self-built strongSwan tarball (design §4.4).
# Usage: smoke-strongswan.sh <tarball>
# Runs inside a clean container (baseline bullseye or newer) as root.
# Any failed assertion exits non-zero and the workflow publishes nothing.
#
# Phase A uses the adapter's exact production strongswan.conf and a
# swanctl.conf rendered in the adapter's exact formats for all three
# protocols: charon must start, the VICI socket must appear at the
# compiled-in /var/run/charon.vici, swanctl --load-all must accept the
# file, and --list-conns must show all three connections. swanctl is
# invoked exactly as the adapter invokes it — with STRONGSWAN_CONF
# pointing at the same strongswan.conf charon got: swanctl's
# library_init loads that file before --file is even considered, and
# without the variable it falls back to the compiled-in sysconfdir
# path and aborts (exit 64) when no file exists there.
# Phase B repeats the start with filelog added (logging only — plugin
# loading is unaffected) and asserts the loaded-plugin set covers the
# design's required list, including md4/des, with no critical-feature
# or failed-load lines. That is the MD4/DES proof the design demands
# before any release (EAP-MSCHAPv2 and the 3DES tail depend on them).
set -euo pipefail

TARBALL="${1:?usage: smoke-strongswan.sh <tarball>}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib-check.sh
. "$SCRIPT_DIR/lib-check.sh"

WORK="$(mktemp -d)"
PRODUCT="$WORK/product"
mkdir -p "$PRODUCT"
tar -xzf "$TARBALL" -C "$PRODUCT"

# Product assertions run BEFORE any tooling is installed, so packages
# pulled for the test fixtures can never mask a missing product
# dependency (design §4.4 item 1: baseline and newer environments are
# exercised by the workflow running this script in both images).
check_product "$PRODUCT" charon swanctl

# Fixture tooling only (certificate generation). On the bullseye
# legs apt must use archive.debian.org (EOL); on newer legs this is a
# no-op (see apt-archive.sh).
export DEBIAN_FRONTEND=noninteractive
# shellcheck source=apt-archive.sh
. "$SCRIPT_DIR/apt-archive.sh"
prepare_apt_sources
apt-get update -qq
apt-get install -y -qq --no-install-recommends openssl ca-certificates > /dev/null

RUN="$WORK/run"
# Credential directories sit directly next to swanctl.conf: swanctl
# locates them relative to the file loaded via --file (there is no
# --directory option; an earlier revision passed one and every real
# swanctl rejected it). Mirrors the adapter's work-directory layout.
mkdir -p "$RUN/x509" "$RUN/private"
cd "$WORK"
openssl req -x509 -newkey rsa:2048 -keyout ca-key.pem -out ca.pem \
  -days 3650 -nodes -subj "/CN=Polaris Smoke CA" 2>/dev/null
openssl req -newkey rsa:2048 -keyout server-key.pem -out server.csr \
  -nodes -subj "/CN=vpn.example.test" 2>/dev/null
openssl x509 -req -in server.csr -CA ca.pem -CAkey ca-key.pem \
  -CAcreateserial -out server.pem -days 825 -sha256 2>/dev/null
# Staged exactly like the adapter stages them (renderIKEv2).
cp server.pem "$RUN/x509/smoke-ikev2.pem"
cp server-key.pem "$RUN/private/smoke-ikev2-key.pem"

# Sample swanctl.conf: the adapter's render formats for IKEv2
# (renderIKEv2), L2TP (renderL2TP) and XAUTH (renderIPSec), plus the
# shared user-secrets block, concatenated the way Render writes them.
cat > "$RUN/swanctl.conf" <<'EOF'
connections {
  smoke-ikev2 {
    version = 2
    proposals = aes256-sha256-modp2048,aes128-sha256-modp2048,aes128-sha1-modp1024
    encap = yes
    send_cert = always
    pools = pool-smoke-ikev2
    local {
      auth = pubkey
      certs = smoke-ikev2.pem
      id = vpn.example.test
    }
    remote {
      auth = eap-mschapv2
      eap_id = %any
    }
    children {
      net {
        local_ts = 0.0.0.0/0
        esp_proposals = aes256gcm16-sha256-modp2048,aes128gcm16-sha256-modp2048,aes128-sha1-modp1024
      }
    }
  }
}
pools {
  pool-smoke-ikev2 {
    addrs = 10.9.0.0/24
    dns = 1.1.1.1
  }
}
connections {
  smoke-l2tp {
    version = 1
    proposals = aes256-sha256-modp2048,aes256-sha1-modp1024,aes128-sha1-modp1024,3des-sha1-modp1024
    encap = yes
    local {
      auth = psk
    }
    remote {
      auth = psk
    }
    children {
      l2tp {
        mode = transport
        local_ts = dynamic[udp/1701]
        esp_proposals = aes256-sha256,aes256-sha1,aes128-sha1,3des-sha1
      }
    }
  }
}
secrets {
  ike-smoke-l2tp {
    secret = "l2tppsk"
  }
}
connections {
  smoke-xauth {
    version = 1
    proposals = aes256-sha256-modp2048,aes256-sha1-modp1024,aes128-sha1-modp1024,3des-sha1-modp1024
    encap = yes
    pools = smoke-xauth
    aggressive = yes
    local {
      auth = psk
      id = "smokegroup"
    }
    remote {
      auth = psk
    }
    remote2 {
      auth = xauth
    }
    children {
      net {
        local_ts = 0.0.0.0/0
        esp_proposals = aes256-sha256-modp2048,aes128-sha1-modp1024,3des-sha1-modp1024
      }
    }
  }
}
pools {
  smoke-xauth {
    addrs = 10.11.0.0/24
    dns = 1.1.1.1
  }
}
secrets {
  ike-smoke-xauth {
    id = "smokegroup"
    secret = "grouppsk"
  }
}
secrets {
  eap-smokeuser {
    id = smokeuser
    secret = "smokepass"
  }
  xauth-smokeuser {
    id = smokeuser
    secret = "smokepass"
  }
}
EOF

CHARON_PID=""
cleanup() {
  if [ -n "$CHARON_PID" ]; then kill "$CHARON_PID" 2>/dev/null || true; fi
  rm -f /var/run/charon.vici /var/run/charon.pid
}
trap cleanup EXIT

start_charon() { # $1 = strongswan.conf path, $2 = log file
  rm -f /var/run/charon.vici /var/run/charon.pid
  STRONGSWAN_CONF="$1" "$PRODUCT/charon" > "$2" 2>&1 &
  CHARON_PID=$!
  local i
  for i in $(seq 1 75); do
    [ -S /var/run/charon.vici ] && return 0
    kill -0 "$CHARON_PID" 2>/dev/null || return 1
    sleep 0.2
  done
  return 1
}

# ---- Phase A: production config, full load cycle ----
# The adapter's charonConf, byte for byte.
printf '# generated by Polaris; do not edit\ncharon {\n}\n' > "$RUN/strongswan.conf"
if ! start_charon "$RUN/strongswan.conf" "$WORK/charon-a.log"; then
  echo "smoke: charon did not come up with the production config" >&2
  cat "$WORK/charon-a.log" >&2 || true
  exit 1
fi
STRONGSWAN_CONF="$RUN/strongswan.conf" "$PRODUCT/swanctl" --load-all --file "$RUN/swanctl.conf"
STRONGSWAN_CONF="$RUN/strongswan.conf" "$PRODUCT/swanctl" --list-conns > "$WORK/conns.txt"
for name in smoke-ikev2 smoke-l2tp smoke-xauth; do
  grep -q "$name" "$WORK/conns.txt" || {
    echo "smoke: connection $name missing after --load-all" >&2
    cat "$WORK/conns.txt" >&2
    exit 1
  }
done
kill "$CHARON_PID"; wait "$CHARON_PID" 2>/dev/null || true
CHARON_PID=""
echo "smoke: phase A passed (charon up, VICI at /var/run/charon.vici, 3 connections loaded)"

# ---- Phase B: plugin feature assertions ----
cat > "$RUN/strongswan-log.conf" <<'EOF'
charon {
  filelog {
    stdout {
      time_format = %b %e %T
      default = 2
    }
  }
}
EOF
if ! start_charon "$RUN/strongswan-log.conf" "$WORK/charon-b.log"; then
  echo "smoke: charon did not come up for the plugin assertion run" >&2
  cat "$WORK/charon-b.log" >&2 || true
  exit 1
fi
sleep 1
kill "$CHARON_PID"; wait "$CHARON_PID" 2>/dev/null || true
CHARON_PID=""
LOG="$WORK/charon-b.log"
if grep -qi 'critical plugin features\|failed to load plugin\|feature .* not available' "$LOG"; then
  echo "smoke: plugin feature failures in charon log:" >&2
  grep -i 'critical plugin features\|failed to load plugin\|not available' "$LOG" >&2
  exit 1
fi
PLUGINS_LINE="$(grep -i 'loaded plugins' "$LOG" | tail -1 || true)"
[ -n "$PLUGINS_LINE" ] || {
  echo "smoke: no 'loaded plugins' line in charon log" >&2
  cat "$LOG" >&2
  exit 1
}
for p in vici kernel-netlink socket-default pubkey x509 pem pkcs1 pkcs8 \
         eap-identity eap-mschapv2 xauth-generic nonce random aes gcm \
         sha1 sha2 kdf openssl md4 des gmp attr constraints revocation; do
  if ! echo "$PLUGINS_LINE" | grep -qw "$p"; then
    echo "smoke: required plugin '$p' not in loaded list: $PLUGINS_LINE" >&2
    exit 1
  fi
done
echo "smoke: phase B passed (plugin set complete, incl. md4/des for MS-CHAPv2)"
echo "smoke: strongSwan product OK"
