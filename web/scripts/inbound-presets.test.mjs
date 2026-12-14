// S+ inbound presets: availability is capability-driven per core.
// Run with
//   node --import ./scripts/ts-resolve.mjs --experimental-strip-types --test scripts/inbound-presets.test.mjs
import test from 'node:test'
import assert from 'node:assert/strict'
import { INBOUND_PRESETS, presetAvailable, presetsFor } from '../src/inboundPresets.ts'

const cap = (core, combos, features = []) => ({ core, version: '1.0', combos, features, hotUsers: true, realIp: true })
const combo = (protocol, transport, security) => ({ protocol, transport, security })

const xrayFull = [cap('xray', [
  combo('vless', 'tcp', 'reality'), combo('vless', 'xhttp', 'reality'), combo('vless', 'xhttp', 'tls'),
], ['vless-encryption', 'reality-mldsa65', 'tls-ech'])]
const xrayOld = [cap('xray', [
  combo('vless', 'tcp', 'reality'), combo('vless', 'xhttp', 'reality'), combo('vless', 'xhttp', 'tls'),
], [])]

test('xray with every feature offers the five S+ presets plus the plain reality template', () => {
  assert.deepEqual(presetsFor('xray', xrayFull).map((p) => p.id), [
    'xray-enc-reality-mldsa65', 'xray-enc-reality-vision', 'xray-enc-xhttp-reality',
    'xray-enc-xhttp-tls-ech', 'xray-enc-xhttp-h3', 'xray-vless-reality-vision',
  ])
})

test('feature gates hide the S+ presets an old xray cannot serve; common templates stay', () => {
  assert.deepEqual(presetsFor('xray', xrayOld).map((p) => p.id), ['xray-vless-reality-vision'])
})

test('h3 preset is xhttp + tls with alpn pinned to h3 and no ech', () => {
  const h3 = INBOUND_PRESETS.find((p) => p.id === 'xray-enc-xhttp-h3')
  assert.deepEqual(h3.security, { type: 'tls', alpn: ['h3'] })
  assert.equal(h3.transport.type, 'xhttp')
})

test('ech presets set only the flag; keys come from save-time generation', () => {
  for (const p of INBOUND_PRESETS.filter((x) => x.id.includes('ech'))) {
    assert.equal(p.security.ech, true, p.id)
    assert.equal(p.security.echServerKeys, undefined, p.id)
    assert.ok(p.features.includes('tls-ech'), p.id)
  }
})

test('reality presets prefill the panel default target', () => {
  for (const p of INBOUND_PRESETS.filter((x) => x.security.type === 'reality')) {
    assert.equal(p.security.realityDest, 'www.wikipedia.org:443', p.id)
    assert.deepEqual(p.security.realityServerNames, ['www.wikipedia.org'], p.id)
  }
})

test('sing-box offers anytls and naive-h2 but never a naive-h3', () => {
  const sb = [cap('singbox', [combo('anytls', 'tcp', 'tls'), combo('naive', 'tcp', 'tls')], ['tls-ech'])]
  assert.deepEqual(presetsFor('singbox', sb).map((p) => p.id), ['sb-anytls-tls', 'sb-anytls-tls-ech', 'sb-naive-h2'])
  assert.ok(!INBOUND_PRESETS.some((p) => p.id.includes('naive') && p.id.includes('h3')))
})

test('mihomo presets stay hidden until its caps carry the combos', () => {
  assert.deepEqual(presetsFor('mihomo', xrayFull), [])
  const mh = [cap('mihomo', [
    combo('vless', 'tcp', 'reality'), combo('vless', 'xhttp', 'reality'),
    combo('vless', 'xhttp', 'tls'), combo('anytls', 'tcp', 'tls'),
  ], ['vless-encryption', 'tls-ech'])]
  assert.equal(presetsFor('mihomo', mh).length, 5) // 4 S+ plus the plain VLESS+REALITY template
})

test('a preset for another core never leaks into the list', () => {
  const mixed = [...xrayFull, cap('singbox', [combo('anytls', 'tcp', 'tls')], [])]
  assert.ok(presetsFor('xray', mixed).every((p) => p.core === 'xray'))
  assert.ok(presetAvailable(INBOUND_PRESETS[0], xrayFull))
})

test('every protocol has at least one preset', () => {
  const covered = new Set(INBOUND_PRESETS.map((p) => p.protocol.type))
  for (const proto of ['vless', 'vmess', 'trojan', 'shadowsocks', 'hysteria2', 'tuic', 'anytls',
    'snell', 'shadowtls', 'naive', 'socks', 'http', 'ikev2', 'l2tp', 'ipsec', 'openvpn']) {
    assert.ok(covered.has(proto), proto)
  }
})

test('no preset pins a port; the create flow keeps its free-port pick', () => {
  for (const p of INBOUND_PRESETS) assert.ok(!('port' in p), p.id)
})

test('VPN templates carry the agreed pools and DNS, never a key', () => {
  const sw = [cap('strongswan', [
    combo('ikev2', 'udp', 'tls'), combo('l2tp', 'udp', 'none'), combo('ipsec', 'udp', 'none'),
  ])]
  const vpn = presetsFor('strongswan', sw)
  assert.deepEqual(vpn.map((p) => [p.protocol.type, p.protocol.vpnPoolV4]), [
    ['ikev2', '10.9.0.0/24'], ['l2tp', '10.10.0.0/24'], ['ipsec', '10.11.0.0/24'],
  ])
  for (const p of vpn) {
    assert.deepEqual(p.protocol.vpnDns, ['1.1.1.1', '8.8.8.8'], p.id)
    assert.equal(p.protocol.vpnPsk, undefined, p.id)
    assert.ok(!p.protocol.vpnSelfSigned, p.id)
  }
  const ov = [cap('openvpn', [combo('openvpn', 'udp', 'none'), combo('openvpn', 'tcp', 'none')])]
  const ovpn = presetsFor('openvpn', ov)
  assert.equal(ovpn.length, 1)
  assert.equal(ovpn[0].protocol.vpnPoolV4, '10.12.0.0/24')
  assert.equal(ovpn[0].protocol.ovpnMode, 'certpass')
  assert.ok(!ovpn[0].protocol.ovpnStaticIp)
  const pools = INBOUND_PRESETS.map((p) => p.protocol.vpnPoolV4).filter(Boolean)
  assert.equal(new Set(pools).size, pools.length)
  assert.ok(!pools.includes('10.8.0.0/24'))
})
