import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let calendarBehavior = { hasPermission: true, ok: true, events: [] };
let liveViewSyncs = [];

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/OverviewModel.ets')) {
      if (specifier === '../platform/HubTransport') return { url: 'oru-stub:transport', shortCircuit: true };
      if (specifier === '../platform/NativeCalendarEvents') return { url: 'oru-stub:calendar', shortCircuit: true };
      if (specifier === '../platform/NativeLiveView') return { url: 'oru-stub:liveview', shortCircuit: true };
      if (specifier === './ClientModel') return { url: 'oru-stub:client', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/NativeCalendarEvents.ets')) {
      if (specifier === '@kit.AbilityKit') return { url: 'oru-stub:ability', shortCircuit: true };
      if (specifier === '@kit.CalendarKit') return { url: 'oru-stub:calendarkit', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'oru-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'oru-stub:transport') {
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
    if (url === 'oru-stub:calendar') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const NativeCalendarEvents = {
            hasReadPermission: () => globalThis.__oruCalendar.hasPermission,
            readEventsChecked: async () => ({
              events: globalThis.__oruCalendar.events,
              ok: globalThis.__oruCalendar.ok,
            }),
            readEvents: async () => globalThis.__oruCalendar.events,
          };
        `
      };
    }
    if (url === 'oru-stub:liveview') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const nativeLiveView = {
            reserveMeetingRevision: () => 1,
            syncMeetingsFromSchedule: async (...args) => { globalThis.__oruLiveViewSyncs.push(args); },
          };
        `
      };
    }
    if (url === 'oru-stub:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'oru-stub:ability') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const common = {}, Permissions = {};
          export const abilityAccessCtrl = {
            PermissionStatus: { GRANTED: 0, NOT_DETERMINED: -1 },
            createAtManager: () => ({
              getSelfPermissionStatus: () => {
                if (globalThis.__oruPermThrows) throw new Error('permission IPC failed');
                return globalThis.__oruPermDenied ? -1 : 0;
              },
            }),
          };
        `
      };
    }
    if (url === 'oru-stub:calendarkit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const calendarManager = {
            EventFilter: { filterByTime: (s, e) => ({ s, e }) },
            getCalendarManager: () => ({
              getAllCalendars: async () => {
                if (globalThis.__oruKitThrows) throw new Error('calendar IPC failed');
                return globalThis.__oruKitCalendars || [];
              },
            }),
          };
        `
      };
    }
    if (url === 'oru-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {}; export const common = {};' };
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

globalThis.canIUse = () => true;
globalThis.__oruCalendar = calendarBehavior;
globalThis.__oruLiveViewSyncs = liveViewSyncs;

const { HttpFailure } = await import('oru-stub:transport');
const { OverviewModel } = await import('../entry/src/main/ets/models/OverviewModel.ets');
const { NativeCalendarEvents } = await import('../entry/src/main/ets/platform/NativeCalendarEvents.ets');

test('NativeCalendarEvents.readEventsChecked reports ok=false on native query failure', async () => {
  globalThis.__oruKitThrows = true;
  const failed = await NativeCalendarEvents.readEventsChecked({}, 1000, 2000);
  assert.deepEqual(failed, { events: [], ok: false });

  globalThis.__oruKitThrows = false;
  globalThis.__oruKitCalendars = [{
    id: 1,
    getAccount: () => ({ name: 'Work' }),
    queryEventInstances: async () => { throw new Error('instances failed'); },
    getEvents: async () => { throw new Error('fallback failed'); },
  }];
  const calFailed = await NativeCalendarEvents.readEventsChecked({}, 1000, 2000);
  assert.deepEqual(calFailed, { events: [], ok: false });

  globalThis.__oruKitCalendars = [];
  const emptyOk = await NativeCalendarEvents.readEventsChecked({}, 1000, 2000);
  assert.deepEqual(emptyOk, { events: [], ok: true });

  // A throwing permission check must report ok=false, distinct from a confirmed permission denial (ok=true).
  globalThis.__oruPermThrows = true;
  const permErr = await NativeCalendarEvents.readEventsChecked({}, 1000, 2000);
  assert.deepEqual(permErr, { events: [], ok: false });
  globalThis.__oruPermThrows = false;

  globalThis.__oruPermDenied = true;
  const permDenied = await NativeCalendarEvents.readEventsChecked({}, 1000, 2000);
  assert.deepEqual(permDenied, { events: [], ok: true });
  globalThis.__oruPermDenied = false;
});

test('OverviewModel preserves existing meetings when calendar read fails alongside 404 /api/v1/recordings?now=1', async () => {
  const model = new OverviewModel();
  const futureStart = Date.now() + 30 * 60_000;
  const futureEnd = futureStart + 30 * 60_000;
  const widgetSyncs = [];
  globalThis.__oruLiveViewSyncs.length = 0;

  let recordingsMode = '404';
  const client = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', url: 'https://hub.example', name: 'Hub', manager: 'assistant' },
    features: [],
    roster: [],
    rosterDefaultId: '',
    machines: [],
    directoryMachines: [],
    directoryReady: false,
    sessions: [],
    todos: [],
    pendingDecisions: [],
    notifications: [],
    directoryOwners: () => [],
    isDetached: () => false,
    widgetMeetingEpoch: () => 1,
    updateWidgetMeetings: (meetings) => { widgetSyncs.push(meetings); },
    scope: () => 'hub-1/mgr',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1/mgr',
    manager: () => 'assistant',
    repo: () => ({
      call: async (path) => {
        if (path === '/api/v1/recordings?now=1') {
          if (recordingsMode === '404') throw new HttpFailure(404, 'not_found');
          if (recordingsMode === '200-active') {
            return { recordings: [{ id: 'r1', name: 'Standup', device: 'Mac', started_at: new Date(futureStart).toISOString() }] };
          }
          return { recordings: [] };
        }
        if (path.startsWith('/api/v1/tasks')) return { tasks: [], counts: { open: 0 } };
        if (path === '/api/v1/assistant/tasks') return { tasks: [] };
        if (path === '/api/v1/assistant/notifications') return { notifications: [] };
        if (path.startsWith('/api/v1/usage/')) throw new HttpFailure(404, 'not_found');
        if (path.startsWith('/api/v1/kb/')) throw new HttpFailure(404, 'not_found');
        if (path.startsWith('/api/v1/assistant/overview-digest')) throw new HttpFailure(404, 'not_found');
        if (path.startsWith('/api/v1/metrics')) return { machines: [] };
        return {};
      }
    }),
  };

  // First refresh: calendar succeeds with 1 upcoming meeting while recordings is disabled (404).
  globalThis.__oruCalendar.ok = true;
  globalThis.__oruCalendar.events = [{
    id: 'ev-1', title: 'Design Review', calendarName: 'Work',
    startMs: futureStart, endMs: futureEnd, allDay: false, isEvent: true,
  }];
  await model.refresh(client, true, {});
  assert.equal(globalThis.__oruLiveViewSyncs.length, 1, 'initial meeting must sync to Live View even when recordings returns 404');
  assert.equal(globalThis.__oruLiveViewSyncs[0][0].length, 1);
  assert.equal(widgetSyncs.length, 1);
  assert.equal(widgetSyncs[0].length, 1);

  // Second refresh: calendar read fails (ok=false, events=[]) alongside recordings 404 -> must NOT clear existing meetings!
  globalThis.__oruCalendar.ok = false;
  globalThis.__oruCalendar.events = [];
  await model.refresh(client, true, {});
  assert.equal(globalThis.__oruLiveViewSyncs.length, 1, 'failed calendar + 404 recordings must not overwrite Live View with empty meetings');
  assert.equal(widgetSyncs.length, 1, 'failed calendar + 404 recordings must not overwrite widget meetings');

  // Second-b refresh: calendar read fails (ok=false) while recordings returns 200 OK (empty) -> must NOT clear existing meetings!
  recordingsMode = '200-empty';
  await model.refresh(client, true, {});
  assert.equal(globalThis.__oruLiveViewSyncs.length, 1, 'failed calendar + 200 empty recordings must not overwrite Live View');
  assert.equal(widgetSyncs.length, 1, 'failed calendar + 200 empty recordings must not overwrite widget meetings');

  // Second-c refresh: calendar read fails (ok=false) while recordings returns 200 OK (active recording) -> must NOT drop system calendar meetings!
  recordingsMode = '200-active';
  await model.refresh(client, true, {});
  assert.equal(globalThis.__oruLiveViewSyncs.length, 1, 'failed calendar + 200 active recordings must not overwrite Live View');
  assert.equal(widgetSyncs.length, 1, 'failed calendar + 200 active recordings must not overwrite widget meetings');

  // Third refresh: calendar succeeds with empty list (ok=true, events=[]) alongside recordings 404 -> authoritative empty is allowed.
  recordingsMode = '404';
  globalThis.__oruCalendar.ok = true;
  globalThis.__oruCalendar.events = [];
  await model.refresh(client, true, {});
  assert.equal(globalThis.__oruLiveViewSyncs.length, 2, 'authoritative empty calendar + 404 recordings should sync cleared meetings');
  assert.equal(globalThis.__oruLiveViewSyncs[1][0].length, 0);
  assert.equal(widgetSyncs.length, 2);
  assert.equal(widgetSyncs[1].length, 0);
});
