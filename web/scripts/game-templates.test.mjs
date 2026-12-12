// Game directory starter templates: every template must satisfy the
// same invariants the server enforces on save (model.ValidateGameService),
// so an admin can add any of them without a validation surprise.
// Run with
//   node --import ./scripts/ts-resolve.mjs --experimental-strip-types --test scripts/game-templates.test.mjs
import test from 'node:test'
import assert from 'node:assert/strict'
import { GAME_TEMPLATES } from '../src/gameTemplates.ts'

const keyRe = /^[a-z0-9][a-z0-9-]{0,63}$/

test('template keys are unique and well-formed', () => {
  const seen = new Set()
  for (const tpl of GAME_TEMPLATES) {
    assert.match(tpl.key, keyRe, tpl.key)
    assert.ok(!seen.has(tpl.key), 'duplicate key ' + tpl.key)
    seen.add(tpl.key)
  }
})

test('every template passes the server save rules', () => {
  for (const tpl of GAME_TEMPLATES) {
    assert.ok(tpl.name.trim().length >= 1 && tpl.name.length <= 64, tpl.key)
    assert.ok((tpl.processNames ?? []).length >= 1, tpl.key + ' needs at least one process name')
    for (const p of tpl.processNames ?? []) {
      assert.ok(p.length >= 1 && p.length <= 255 && !/[\x00\r\n]/.test(p), tpl.key + ' process ' + p)
    }
    for (const d of tpl.domainSuffixes ?? []) {
      assert.equal(d, d.toLowerCase(), tpl.key + ' domain ' + d)
      assert.ok(d.includes('.') && !d.startsWith('.') && !d.endsWith('.') && !/[ \t\r\n*]/.test(d) && !d.includes('://'), tpl.key + ' domain ' + d)
    }
    assert.deepEqual(tpl.ipCidrs ?? [], [], tpl.key + ' ships no IP ranges')
  }
})
