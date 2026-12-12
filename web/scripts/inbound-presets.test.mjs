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

test('xray with every feature offers all five presets', () => {
  assert.deepEqual(presetsFor('xray', xrayFull).map((p) => p.id), [
    'xray-enc-reality-mldsa65', 'xray-enc-reality-vision', 'xray-enc-xhttp-reality',
    'xray-enc-xhttp-tls-ech', 'xray-enc-xhttp-h3',
  ])
})

test('feature gates hide presets an old xray cannot serve', () => {
  assert.deepEqual(presetsFor('xray', xrayOld), [])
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
  assert.equal(presetsFor('mihomo', mh).length, 4)
})

test('a preset for another core never leaks into the list', () => {
  const mixed = [...xrayFull, cap('singbox', [combo('anytls', 'tcp', 'tls')], [])]
  assert.ok(presetsFor('xray', mixed).every((p) => p.core === 'xray'))
  assert.ok(presetAvailable(INBOUND_PRESETS[0], xrayFull))
})
