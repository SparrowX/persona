import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'arl-stub:transport', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'arl-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'arl-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed') {
              super(code);
              this.status = status;
              this.code = code;
            }
          }
        `
      };
    }
    if (url === 'arl-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { ActiveRecordingsStore } = await import('../entry/src/main/ets/models/ActiveRecordingsStore.ets');

function recPayload(id, title = 'Meeting') {
  return {
    now: [
      {
        id,
        title,
        state: 'recording',
        started_at: '2026-12-21T16:00:00Z'
      }
    ]
  };
}

test('ActiveRecordingsStore reconfigures on singleton ClientModel hub/scope switch during refresh', async (t) => {
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let hubId = 'hub-A';
  let scope = 'hub-A/mgr';
  let gen = 1;
  let failHubB = false;

  const model = {
    connected: true,
    demo: false,
    get profile() { return { id: hubId }; },
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    observeEvents: () => () => {},
    repo: () => ({
      call: async () => {
        if (hubId === 'hub-A') return recPayload('rec-a', 'Hub A Meeting');
        if (failHubB) throw new Error('offline');
        return { now: [] };
      }
    })
  };

  store.configure(model);
  await store.refresh(model);
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-a']);

  // Singleton ClientModel switches from Hub A to Hub B (same object identity!).
  hubId = 'hub-B';
  scope = 'hub-B/mgr';
  gen = 2;
  failHubB = true;

  await store.refresh(model);
  assert.deepEqual(
    store.recordings,
    [],
    'stale Hub A recordings must be cleared when singleton ClientModel switches hubs'
  );
});

test('ActiveRecordingsStore does not resurrect an ended recording from an in-flight poll and queues follow-up refresh', async (t) => {
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let getCount = 0;
  let poll2Started;
  let releasePoll2;
  const poll2InFlight = new Promise((resolve) => { poll2Started = resolve; });
  const poll2Gate = new Promise((resolve) => { releasePoll2 = resolve; });
  let serverHasRec1 = true;

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1' },
    scope: () => 'hub-1/mgr',
    connectionGeneration: () => 1,
    owns: () => true,
    observeEvents: () => () => {},
    repo: () => ({
      call: async (path, method = 'GET') => {
        if (method === 'GET') {
          getCount++;
          if (getCount === 1) return recPayload('rec-1', 'Standup');
          if (getCount === 2) {
            poll2Started();
            await poll2Gate;
            // Pre-stop snapshot still contains rec-1.
            return recPayload('rec-1', 'Standup');
          }
          // Post-stop snapshot reflects server truth.
          return serverHasRec1 ? recPayload('rec-1', 'Standup') : { now: [] };
        }
        if (method === 'POST' && path.endsWith('/stop')) {
          serverHasRec1 = false;
          return { state: 'ended' };
        }
        return {};
      }
    })
  };

  store.configure(model);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-1']);

  // Start periodic poll #2 while rec-1 is active; wait until it is in flight.
  const poll2 = store.refresh(model);
  await poll2InFlight;

  // User taps Stop and server confirms 'ended' while poll #2 is still in flight.
  const state = await store.stopRecording(model, 'rec-1');
  assert.equal(state, 'ended');
  assert.deepEqual(store.recordings, []);

  // Poll #2 now resolves with the stale pre-stop payload: it must NOT resurrect rec-1,
  // and the queued post-stop refresh must run before poll2 settles.
  releasePoll2();
  await poll2;

  assert.deepEqual(
    store.recordings,
    [],
    'stale in-flight pre-stop poll must not resurrect an ended recording'
  );
  assert.equal(getCount, 3, 'follow-up refresh requested during in-flight poll must execute');
});


test('ActiveRecordingsStore stops polling /api/v1/recordings?now=1 after 404 and recovers on meeting_live or recording notify', async (t) => {
  const { HttpFailure } = await import('arl-stub:transport');
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let calls = 0;
  let return404 = true;
  let emitEvent = () => {};

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-404' },
    scope: () => 'hub-404/mgr',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-404/mgr',
    observeEvents: (cb) => {
      emitEvent = cb;
      return () => {};
    },
    repo: () => ({
      call: async (path) => {
        if (path === '/api/v1/recordings?now=1') {
          calls++;
          if (return404) throw new HttpFailure(404, 'not_found');
          return recPayload('rec-enabled', 'Now Enabled');
        }
        return {};
      }
    })
  };

  store.configure(model);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 1);
  assert.deepEqual(store.recordings, []);

  // Subsequent refreshes, kb events, and non-recording assistant notifications must not hammer 404.
  await store.refresh(model);
  emitEvent('{}', 'kb');
  emitEvent(JSON.stringify({ related_key: 'todo:todo_1' }), 'assistant_notifications');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 1, '404 unsupported hub must stop subsequent /api/v1/recordings?now=1 polls');

  // Actual hub meeting_live broadcast recovers polling cleanly.
  return404 = false;
  emitEvent(JSON.stringify({ recording_id: 'rec-enabled', changed: ['feed'] }), 'meeting_live');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 2);
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-enabled']);

  // Steady-state 1Hz meeting_live caption updates for an already-known recording must NOT amplify GET polling.
  emitEvent(JSON.stringify({ recording_id: 'rec-enabled', changed: ['feed'] }), 'meeting_live');
  emitEvent(JSON.stringify({ recording_id: 'rec-enabled', changed: ['feed'] }), 'meeting_live');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 2, 'known recording meeting_live ticks must not refetch the full active recordings list');

  // A meeting_live event for a newly started recording ID triggers an immediate refresh,
  // while repeated ticks for an ID still absent from `now` are throttled.
  emitEvent(JSON.stringify({ recording_id: 'rec-second', changed: ['feed'] }), 'meeting_live');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 3);
  emitEvent(JSON.stringify({ recording_id: 'rec-second', changed: ['feed'] }), 'meeting_live');
  emitEvent(JSON.stringify({ recording_id: 'rec-second', changed: ['feed'] }), 'meeting_live');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 3, 'repeated meeting_live ticks for an unknown ID absent from now must be throttled');

  // Go unsupported again, then recover via the actual WebSocket notify payload carrying recording_id.
  return404 = true;
  await store.refresh(model);
  assert.equal(calls, 4);
  await store.refresh(model);
  assert.equal(calls, 4);

  return404 = false;
  emitEvent(JSON.stringify({ type: 'notify', kind: 'meeting', recording_id: 'rec-enabled' }), 'notify');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 5);
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-enabled']);

  // Compatibility path: meeting-reminder related_key also recovers unsupported polling.
  return404 = true;
  await store.refresh(model);
  assert.equal(calls, 6);
  return404 = false;
  emitEvent(JSON.stringify({ related_key: 'meeting-reminder:rec-enabled:1' }), 'notify');
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 7);
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-enabled']);
});

test('ActiveRecordingsStore deferred 404 does not discard a newer meeting_live recovery event', async (t) => {
  const { HttpFailure } = await import('arl-stub:transport');
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let calls = 0;
  let emitEvent = () => {};
  let firstCallStarted;
  let releaseFirstCall;
  const firstStarted = new Promise((r) => { firstCallStarted = r; });
  const firstGate = new Promise((r) => { releaseFirstCall = r; });

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-race' },
    scope: () => 'hub-race/mgr',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-race/mgr',
    observeEvents: (cb) => {
      emitEvent = cb;
      return () => {};
    },
    repo: () => ({
      call: async (path) => {
        if (path === '/api/v1/recordings?now=1') {
          calls++;
          if (calls === 1) {
            firstCallStarted();
            await firstGate;
            throw new HttpFailure(404, 'not_found');
          }
          return recPayload('rec-live', 'Recovered After Late 404');
        }
        return {};
      }
    })
  };

  store.configure(model);
  await firstStarted;

  // A real meeting_live event arrives while the pre-reactivation GET is still in flight.
  emitEvent(JSON.stringify({ recording_id: 'rec-live', changed: ['feed'] }), 'meeting_live');

  // Now the older in-flight GET rejects with 404: it must NOT latch unsupported or drop the queued recovery probe.
  releaseFirstCall();
  await new Promise((resolve) => setTimeout(resolve, 20));
  assert.equal(calls, 2, 'queued recovery probe must execute after stale 404');
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-live']);
});


test('ActiveRecordingsStore throttles repeated meeting_live recovery probes even across delayed 404 and kb events', async (t) => {
  const { HttpFailure } = await import('arl-stub:transport');
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let calls = 0;
  let emitEvent = () => {};
  let rejectProbe = null;
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-404-persist' },
    scope: () => 'hub-404-persist/mgr',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-404-persist/mgr',
    observeEvents: (cb) => {
      emitEvent = cb;
      return () => {};
    },
    repo: () => ({
      call: async (path) => {
        if (path === '/api/v1/recordings?now=1') {
          calls++;
          if (calls === 2) {
            await new Promise((_, reject) => { rejectProbe = () => reject(new HttpFailure(404, 'not_found')); });
          }
          throw new HttpFailure(404, 'not_found');
        }
        return {};
      }
    })
  };

  store.configure(model);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls, 1);

  // First meeting_live triggers probe #2 (in-flight); a throttled same-ID tick while probe #2 is in-flight
  // must NOT bump recoveryEpoch and invalidate probe #2's delayed 404.
  emitEvent(JSON.stringify({ recording_id: 'rec-stuck', changed: ['feed'] }), 'meeting_live');
  emitEvent(JSON.stringify({ recording_id: 'rec-stuck', changed: ['feed'] }), 'meeting_live');
  assert.ok(rejectProbe, 'expected probe #2 to be in flight');
  rejectProbe();
  await new Promise((resolve) => setImmediate(resolve));

  // Subsequent same-ID ticks and interleaved kb events must not trigger extra GETs.
  for (let i = 0; i < 3; i++) {
    emitEvent(JSON.stringify({ recording_id: 'rec-stuck', changed: ['feed'] }), 'meeting_live');
    emitEvent('{}', 'kb');
    await new Promise((resolve) => setImmediate(resolve));
  }
  assert.equal(calls, 2, 'delayed 404 + throttled same-ID meeting_live ticks + kb events must stay at 2 GETs');
});
