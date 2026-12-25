// A conversation has its tools before its first message and keeps them while it runs. Against a stand-in for OpenCode, or
// the real one scripts/ci/opencode-contract.mjs names, with a local model.
import assert from 'node:assert/strict'
import { chmodSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { OpencodeAcpClient } from '../lib/acp.js'
import { createOpencodeCompanion } from '../lib/companion.js'
import { environment, fakeModel } from './real-acp-fixture.mjs'

const real = process.env.OPENCODE_CONTRACT_BIN
const here = (name) => fileURLToPath(new URL(name, import.meta.url))
const probe = { name: 'probe', description: 'Return the test conversation identity', input_schema: { type: 'object', properties: {} } }

async function fixture(t, platform = process.platform) {
  const home = mkdtempSync(join(tmpdir(), 'opencode-tools-')), cwd = join(home, 'work'), record = join(home, 'record')
  mkdirSync(cwd); writeFileSync(record, '')
  const env = { ...(real ? environment(home, (await fakeModel(t)).url) : process.env), HOME: home, FAKE_OPENCODE_RECORD: record }
  delete env.PERSONA_HOME
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'], tools: [probe] }), program = join(home, 'persona.mjs')
  const loads = [] // the tools each load of a conversation names
  const assistantAcpFactory = (config) => {
    const client = new OpencodeAcpClient(config), { resumeSession } = client
    client.resumeSession = (params) => { loads.push(params.mcpServers[0]); return resumeSession.call(client, params) }
    return client
  }
  const actual = Object.getOwnPropertyDescriptor(process, 'platform')
  t.after(() => Object.defineProperty(process, 'platform', actual))
  Object.defineProperty(process, 'platform', { ...actual, value: platform })
  const companion = createOpencodeCompanion({ home, env, assistantAcpFactory, personadBin: program, socketPath: node.path, retryMs: 20, pushDelayMs: 5,
    ...(real ? { bin: real } : { bin: process.execPath, args: [here('./fake-acp-worker.mjs')] }),
    openDb: async () => ({ all: () => [], close() {} }), discoverModels: async () => [{ providerID: 'test', id: 'test-model', name: 'Test Model' }] })
  t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
  await companion.start(); await node.ready
  // Who a tool call of the conversation acted as, and by which process: its own ('process') or the companion's.
  const own = () => readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line)).filter((r) => r.tool)
  const used = async (id) => {
    const before = [own().length, node.toolCalls.length], s = companion.live.get(id)
    await node.peer.call('session.send', { session_id: id, text: real ? `PROBE_IDENTITY ${before}` : 'probe' })
    await until('the turn', () => !s.running && !s.queued, 40_000)
    assert.equal(s.turnError, '')
    return [...own().slice(before[0]).map((r) => ['process', r.session === id && r.above.includes(s.worker.acp.pid)]),
      ...node.toolCalls.slice(before[1]).map((r) => ['companion', r.session_id === id && r.assistant])]
  }
  const start = async () => (await node.peer.call('session.start', { cwd, assistant: true })).session.session_id
  const write = (text) => { writeFileSync(program, text); chmodSync(program, 0o755) }
  const says = (text) => write(`#!${process.execPath}\nprocess.env.FAKE_PERSONA = ${JSON.stringify(text)}\nimport(${JSON.stringify(here('./fake-persona.mjs'))})\n`)
  const works = () => { copyFileSync(here('./fake-persona.mjs'), program); chmodSync(program, 0o755) }
  return { home, env, node, program, companion, loads, own, used, start, write, says, works }
}

test('a conversation has its tools whatever the program on this computer is', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t)
  const programs = {
    missing: () => {},
    'cannot be run': () => { f.write('#!/bin/sh\n'); chmodSync(f.program, 0o644) },
    'exits at once': () => f.write('#!/bin/sh\nexit 1\n'),
    'older than the plain list': () => f.says(''),
    'cut short in what it says': () => f.says(String(process.pid)),
    ...(process.getuid?.() ? { 'not this user\'s': () => f.says('1\n') } : {}),
    'a directory': () => { rmSync(f.program); mkdirSync(f.program) },
  }
  for (const [what, make] of Object.entries(programs)) {
    make()
    const id = await f.start()
    assert.deepEqual(await f.used(id), [['companion', true]], what)
    assert.deepEqual(await f.used(id), [['companion', true]], `${what}, again`)
  }
  rmSync(f.program, { recursive: true })
  f.works()
  assert.deepEqual(await f.used(await f.start()), [['process', true]], 'this one')
})

test('a conversation whose tools end gets them back with its next message', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t)
  f.works()
  const id = await f.start(), s = f.companion.live.get(id), worker = s.worker.acp.pid
  assert.deepEqual(await f.used(id), [['process', true]])
  for (const still of ['process', 'process', 'companion']) {
    if (still === 'companion') rmSync(f.program)
    const { pid } = f.own().at(-1)
    process.kill(pid, 'SIGKILL')
    await until('the tools end', () => { try { process.kill(pid, 0) } catch { return true } })
    assert.deepEqual(await f.used(id), [[still, true]])
  }
  assert.equal(s.worker.acp.pid, worker, 'the conversation itself runs on')
})

test('a conversation has its tools where no temporary file can be made', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t), { TMPDIR } = process.env
  t.after(() => { if (TMPDIR === undefined) delete process.env.TMPDIR; else process.env.TMPDIR = TMPDIR })
  f.works()
  delete f.env.TMPDIR
  process.env.TMPDIR = join(f.home, 'gone')
  const id = await f.start()
  assert.deepEqual(await f.used(id), [['companion', true]])
  f.env.TMPDIR = f.home // the companion's own setting
  await f.companion.assistantWorkers.discard(f.companion.live.get(id).worker)
  assert.deepEqual(await f.used(id), [['process', true]])
})

test('a message and a change of mode at once load a conversation once', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t)
  for (const [by, make, loads] of [['process', f.works, 1], ['companion', () => rmSync(f.program), 2]]) {
    make()
    const id = await f.start(), s = f.companion.live.get(id)
    await f.companion.assistantWorkers.discard(s.worker)
    f.loads.length = 0
    const [used] = await Promise.all([f.used(id), f.node.peer.call('session.modes', { session_id: id, permission_mode: 'acceptEdits' })])
    assert.deepEqual(used, [[by, true]])
    assert.equal(f.loads.length, loads, `${by}: a second load found the first`)
    await f.companion.assistantWorkers.discard(s.worker)
    for (const { url, headers } of f.loads.filter((tools) => tools.url)) {
      assert.equal((await fetch(url, { method: 'POST', headers: Object.fromEntries(headers.map((h) => [h.name, h.value])), body: '{}' })).status, 404)
    }
  }
})

test('where a caller cannot be told, a resumed conversation gets a new address and the old one stays closed', { timeout: 200_000 }, async (t) => {
  const f = await fixture(t, 'win32'), id = await f.start(), s = f.companion.live.get(id), old = []
  for (let i = 0; i < 3; i++) {
    assert.deepEqual(await f.used(id), [['companion', true]])
    old.push(s.mcpRoute)
    await f.companion.assistantWorkers.discard(s.worker)
  }
  assert.deepEqual(await f.used(id), [['companion', true]])
  for (const { url, headersObject } of old) assert.equal((await fetch(url, { method: 'POST', headers: headersObject, body: '{}' })).status, 404)
})
