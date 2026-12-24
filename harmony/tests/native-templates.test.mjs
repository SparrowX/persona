import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';

import {
  DEFAULT_NATIVE_TEMPLATE_STATE,
  DEFAULT_PERSONA_TEMPLATE,
  NATIVE_TEMPLATE_MAX_BYTES,
  PersonaTemplateParseError,
  SHORT_SETTINGS_COMMON_CATEGORY_IDS,
  applyNativeTemplate,
  canApplyNativeTemplate,
  extractTemplateLinkParameter,
  filterActiveTerminalAgents,
  filterPlainMainChatLines,
  formatTemplateParseError,
  groupActiveTerminalAgentsByMachine,
  isDefaultPersonaTemplate,
  isPlainMainChatHiddenFeedKind,
  localizedTemplateText,
  parseNativeTemplateState,
  parsePersonaTemplate,
  partitionShortSettingsCategories,
  planNativeTemplate,
  resolveActiveAgentOrigin,
  resolveAgentConsoleTab,
  sectionForAgentConsoleTab,
  serializeNativeTemplateState,
  shouldKeepPlainMainChatLine,
  templateDetail,
  templateTitle
} from '../entry/src/main/ets/core/NativeTemplates.ts';
import {
  searchSettingsV2,
  settingsV2EntriesInCategory,
  settingsV2Sections
} from '../entry/src/main/ets/core/SettingsV2Registry.ts';
import { phoneSettingsLink, pushPhoneSetting } from '../entry/src/main/ets/core/PhoneSettingsNavigation.ts';
import { resolveSettingsLabelKey } from '../entry/src/main/ets/core/ShellRouteState.ts';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const HARMONY_ROOT = path.resolve(HERE, '..');
const RESOURCES_ROOT = path.join(HARMONY_ROOT, 'entry', 'src', 'main', 'resources');

// Same shared base64url Agent console fixture used in Apple NativeTemplatesTests.swift.
const SHARED_LINK =
  'https://hub.example/settings?tab=general&template=eyJwZXJzb25hX3RlbXBsYXRlIjoxLCJpZCI6ImV4YW1wbGUtY29uc29sZSIsIm5hbWUiOnsiZW4iOiJBZ2VudCBjb25zb2xlIiwiemgtSGFucyI6IkFnZW50IOaOp-WItuWPsCJ9LCJicm93c2VyIjp7InBob25lX25hdiI6InRhYnMiLCJtYWluX2NoYXQiOiJwbGFpbiIsImFnZW50c192aWV3IjoiYWN0aXZlIiwic2V0dGluZ3NfdmlldyI6InNob3J0Iiwic2lkZWJhcl92aWV3IjoiYWdlbnRzIn19';

const SHARED_BASE64 = SHARED_LINK.split('template=')[1];

function loadLocaleStrings(localeDir) {
  const filePath = path.join(RESOURCES_ROOT, localeDir, 'element', 'native_templates.json');
  const parsed = JSON.parse(readFileSync(filePath, 'utf8'));
  const map = new Map();
  for (const item of parsed.string || []) {
    map.set(item.name, item.value);
  }
  return map;
}

function loadMergedLocaleCatalog(localeDir) {
  const elementDir = path.join(RESOURCES_ROOT, localeDir, 'element');
  const map = new Map();
  for (const name of readdirSync(elementDir)) {
    if (!name.endsWith('.json') || name === 'color.json' || name === 'float.json') continue;
    const raw = JSON.parse(readFileSync(path.join(elementDir, name), 'utf8'));
    for (const item of raw.string || []) {
      map.set(item.name, item.value);
    }
  }
  return map;
}

test('parsePersonaTemplate parses shared URL, base64url, raw JSON, and built-in default', () => {
  const fromLink = parsePersonaTemplate(SHARED_LINK);
  assert.equal(fromLink.id, 'example-console');
  assert.equal(fromLink.browser?.phoneNav, 'tabs');
  assert.equal(fromLink.browser?.mainChat, 'plain');
  assert.equal(fromLink.browser?.agentsView, 'active');
  assert.equal(fromLink.browser?.settingsView, 'short');
  assert.equal(fromLink.browser?.sidebarView, 'agents');
  assert.equal(fromLink.hasNavigation, false);
  assert.equal(fromLink.hasExtensions, false);
  assert.equal(fromLink.hasSettings, false);
  assert.equal(isDefaultPersonaTemplate(fromLink), false);
  assert.equal(localizedTemplateText(fromLink.name, 'en-US'), 'Agent console');
  assert.equal(localizedTemplateText(fromLink.name, 'zh-CN'), 'Agent 控制台');
  assert.equal(localizedTemplateText(fromLink.name, 'ja-JP'), 'Agent console');

  const fromBase64 = parsePersonaTemplate(SHARED_BASE64);
  assert.deepEqual(fromBase64, fromLink);

  const fromDeepLink = parsePersonaTemplate('persona://template?template=' + SHARED_BASE64);
  assert.deepEqual(fromDeepLink, fromLink);

  const fromDefault = parsePersonaTemplate('  default  ');
  assert.equal(fromDefault, DEFAULT_PERSONA_TEMPLATE);
  assert.equal(isDefaultPersonaTemplate(fromDefault), true);

  const fromJson = parsePersonaTemplate(JSON.stringify({
    persona_template: 1,
    id: 'full-format-1',
    name: 'Console',
    description: { en: 'Lean layout', 'zh-Hans': '精简布局', ja: 'シンプル構成' },
    browser: {
      phone_nav: 'tabs',
      main_chat: 'plain',
      agents_view: 'active',
      settings_view: 'short',
      sidebar_view: 'agents',
      modules_off: ['health'],
      sidebar_icons: true
    },
    navigation: { sidebar: ['persona'] },
    extensions: { enable: ['foo'] },
    settings: { notes: 'x' }
  }));
  assert.equal(fromJson.id, 'full-format-1');
  assert.equal(fromJson.hasNavigation, true);
  assert.equal(fromJson.hasExtensions, true);
  assert.equal(fromJson.hasSettings, true);
  assert.equal(localizedTemplateText(fromJson.description, 'zh-Hans'), '精简布局');
  assert.equal(localizedTemplateText(fromJson.description, 'ja'), 'シンプル構成');
});

test('parsePersonaTemplate refuses empty, oversized, malformed, and unknown fields', () => {
  const cases = [
    ['', 'empty'],
    ['   \n\t  ', 'empty'],
    ['{bad', 'invalid_json'],
    ['[]', 'invalid_base64'],
    ['https://hub.example/settings', 'no_template_parameter'],
    ['https://hub.example/settings?tab=general', 'no_template_parameter'],
    ['bm90IGEgdGVtcGxhdGU', 'invalid_json'],
    ['!!!not-base64!!!', 'invalid_base64'],
    ['{"persona_template":2,"id":"x","name":"X"}', 'version'],
    ['{"persona_template":"1","id":"x","name":"X"}', 'version'],
    ['{"persona_template":1,"id":"Bad_ID","name":"X"}', 'id'],
    ['{"persona_template":1,"id":"-leading","name":"X"}', 'id'],
    ['{"persona_template":1,"id":"' + 'a'.repeat(65) + '","name":"X"}', 'id'],
    ['{"persona_template":1,"id":"x","name":""}', 'name'],
    ['{"persona_template":1,"id":"x","name":{"fr":"Bonjour"}}', 'name'],
    ['{"persona_template":1,"id":"x","name":"X","extra":1}', 'unknown_part'],
    ['{"persona_template":1,"id":"x","name":"X","browser":"bad"}', 'browser'],
    ['{"persona_template":1,"id":"x","name":"X","browser":{"unknown_key":"x"}}', 'unknown_part'],
    ['{"persona_template":1,"id":"x","name":"X","browser":{"main_chat":"lean"}}', 'browser'],
    ['{"persona_template":1,"id":"x","name":"X","browser":{"agents_view":"running"}}', 'browser'],
    ['{"persona_template":1,"id":"x","name":"X","browser":{"settings_view":"compact"}}', 'browser']
  ];
  const enStrings = loadLocaleStrings('base');
  const tr = (k) => enStrings.get(k) || k;
  for (const [value, expectedCode] of cases) {
    assert.throws(
      () => parsePersonaTemplate(value),
      (err) => {
        assert.ok(err instanceof PersonaTemplateParseError, `expected PersonaTemplateParseError for ${value}`);
        assert.equal(err.code, expectedCode, `code mismatch for ${value}`);
        const msg = formatTemplateParseError(err, tr);
        assert.ok(msg.length > 0 && !msg.includes('{part}'), `formatted message for ${value}: ${msg}`);
        return true;
      },
      value
    );
  }

  // Oversized input (> 200KB UTF-8) is rejected before parsing.
  const huge = '{"persona_template":1,"id":"x","name":"' + 'a'.repeat(NATIVE_TEMPLATE_MAX_BYTES) + '"}';
  assert.throws(
    () => parsePersonaTemplate(huge),
    (err) => err instanceof PersonaTemplateParseError && err.code === 'too_large'
  );
});

test('extractTemplateLinkParameter matches iOS NativeTemplateLink.parameter', () => {
  assert.equal(extractTemplateLinkParameter(SHARED_LINK), SHARED_BASE64);
  assert.equal(extractTemplateLinkParameter('https://hub.example/prefix/settings?template=default'), 'default');
  assert.equal(extractTemplateLinkParameter('persona://template?template=default'), 'default');
  assert.equal(extractTemplateLinkParameter('persona://template?foo=1&template=' + SHARED_BASE64), SHARED_BASE64);
  assert.equal(extractTemplateLinkParameter('https://hub.example/agents?template=abc'), undefined);
  assert.equal(extractTemplateLinkParameter('https://hub.example/settings'), undefined);
  assert.equal(extractTemplateLinkParameter('https://hub.example/settings?template='), undefined);
  assert.equal(extractTemplateLinkParameter('not a url'), undefined);
});

test('planNativeTemplate distinguishes change, unchanged, and unsupported parts', () => {
  const tpl = parsePersonaTemplate(JSON.stringify({
    persona_template: 1,
    id: 'mixed',
    name: { en: 'Agent console' },
    browser: {
      phone_nav: 'tabs',
      main_chat: 'plain',
      agents_view: 'active',
      settings_view: 'short',
      sidebar_view: 'agents'
    },
    navigation: { sidebar: ['persona'] },
    extensions: { enable: ['x'] },
    settings: { notes: 'hello' }
  }));

  const offPlan = planNativeTemplate(tpl, DEFAULT_NATIVE_TEMPLATE_STATE);
  assert.equal(offPlan.find((i) => i.id === 'console')?.status, 'change');
  assert.equal(offPlan.find((i) => i.id === 'chat')?.status, 'change');
  assert.equal(offPlan.find((i) => i.id === 'agents')?.status, 'change');
  assert.equal(offPlan.find((i) => i.id === 'settings')?.status, 'change');
  assert.equal(offPlan.find((i) => i.id === 'navigation-part')?.status, 'unsupported');
  assert.equal(offPlan.find((i) => i.id === 'extensions')?.status, 'unsupported');
  assert.equal(offPlan.find((i) => i.id === 'server-settings')?.status, 'unsupported');

  const onPlan = planNativeTemplate(tpl, { enabled: true, templateName: 'Agent console' });
  assert.equal(onPlan.find((i) => i.id === 'console')?.status, 'unchanged');

  const defaultWhenOff = planNativeTemplate(DEFAULT_PERSONA_TEMPLATE, DEFAULT_NATIVE_TEMPLATE_STATE);
  assert.equal(defaultWhenOff.length, 1);
  assert.equal(defaultWhenOff[0].status, 'unchanged');

  const defaultWhenOn = planNativeTemplate(DEFAULT_PERSONA_TEMPLATE, { enabled: true, templateName: 'Agent console' });
  assert.equal(defaultWhenOn.length, 1);
  assert.equal(defaultWhenOn[0].status, 'change');
});

test('applyNativeTemplate, persistence serialization, and Default restore work round-trip', () => {
  const tpl = parsePersonaTemplate(SHARED_LINK);
  assert.equal(canApplyNativeTemplate(tpl), true);

  const applied = applyNativeTemplate(tpl, DEFAULT_NATIVE_TEMPLATE_STATE, 'Agent console');
  assert.equal(applied.applied, true);
  assert.deepEqual(applied.state, { enabled: true, templateName: 'Agent console' });

  const persisted = serializeNativeTemplateState(applied.state);
  const relaunched = parseNativeTemplateState(persisted);
  assert.deepEqual(relaunched, { enabled: true, templateName: 'Agent console' });

  const restored = applyNativeTemplate(DEFAULT_PERSONA_TEMPLATE, relaunched);
  assert.equal(restored.applied, true);
  assert.deepEqual(restored.state, { enabled: false, templateName: '' });
  assert.deepEqual(parseNativeTemplateState(serializeNativeTemplateState(restored.state)), DEFAULT_NATIVE_TEMPLATE_STATE);

  // Incomplete browser template (missing short settings) is refused without mutating state.
  const partial = parsePersonaTemplate(JSON.stringify({
    persona_template: 1,
    id: 'partial',
    name: 'Partial',
    browser: { main_chat: 'plain', agents_view: 'active' }
  }));
  assert.equal(canApplyNativeTemplate(partial), false);
  const partialResult = applyNativeTemplate(partial, relaunched);
  assert.equal(partialResult.applied, false);
  assert.deepEqual(partialResult.state, relaunched);

  // Corrupted persisted data falls back safely to default off state.
  assert.deepEqual(parseNativeTemplateState(''), DEFAULT_NATIVE_TEMPLATE_STATE);
  assert.deepEqual(parseNativeTemplateState('{broken'), DEFAULT_NATIVE_TEMPLATE_STATE);

  // Console tab <-> section mapping keeps 3 native tabs.
  assert.equal(resolveAgentConsoleTab(0), 'main_chat');
  assert.equal(resolveAgentConsoleTab(1), 'agents');
  assert.equal(resolveAgentConsoleTab(3), 'settings');
  assert.equal(resolveAgentConsoleTab(2), 'main_chat');
  assert.equal(sectionForAgentConsoleTab('main_chat'), 0);
  assert.equal(sectionForAgentConsoleTab('agents'), 1);
  assert.equal(sectionForAgentConsoleTab('settings'), 3);
});

test('plain main chat filter keeps replies, live work, plans, pending cards, and hides finished patrols & briefings', () => {
  const sample = [
    { id: 'u1', kind: 'message' },
    { id: 'r1', kind: 'message' },
    { id: 'sup-live', kind: 'supervision', supervisionLive: true },
    { id: 'sup-done', kind: 'supervision', supervisionLive: false },
    { id: 'feed-brief', kind: 'feed', feedKind: 'brief' },
    { id: 'feed-today', kind: 'feed', feedKind: 'today' },
    { id: 'feed-inbox-sugg', kind: 'feed', feedKind: 'inbox_suggestion' },
    { id: 'feed-inbox-sugg-camel', kind: 'feed', feedKind: 'inboxSuggestion' },
    { id: 'feed-plan', kind: 'feed', feedKind: 'plan' },
    { id: 'feed-receipt', kind: 'feed', feedKind: 'receipt' },
    { id: 'plan-card', kind: 'plan' },
    { id: 'ask-card', kind: 'question' }
  ];

  // Disabled -> keeps everything.
  assert.equal(filterPlainMainChatLines(sample, false, true, false).length, sample.length);
  // Non-assistant session -> keeps everything.
  assert.equal(filterPlainMainChatLines(sample, true, false, false).length, sample.length);
  // Background activity sheet -> keeps everything.
  assert.equal(filterPlainMainChatLines(sample, true, true, true).length, sample.length);

  // Plain main assistant timeline -> hides finished supervision + brief/today/inbox_suggestion.
  const filtered = filterPlainMainChatLines(sample, true, true, false);
  assert.deepEqual(
    filtered.map((item) => item.id),
    ['u1', 'r1', 'sup-live', 'feed-plan', 'feed-receipt', 'plan-card', 'ask-card']
  );
  assert.equal(isPlainMainChatHiddenFeedKind('brief'), true);
  assert.equal(isPlainMainChatHiddenFeedKind('today'), true);
  assert.equal(isPlainMainChatHiddenFeedKind('inbox_suggestion'), true);
  assert.equal(isPlainMainChatHiddenFeedKind('plan'), false);
  assert.equal(shouldKeepPlainMainChatLine({ kind: 'supervision', supervisionLive: false }), false);
  assert.equal(shouldKeepPlainMainChatLine({ kind: 'supervision', supervisionLive: true }), true);
});

test('active Agents filter keeps only live terminal Agents on online computers grouped by machine', () => {
  const machines = [
    { id: 'm-online', group: 'hub1', manager: 'mgr1', online: true },
    { id: 'm-online-2', group: 'hub1', manager: 'mgr1', online: true },
    { id: 'm-offline', group: 'hub1', manager: 'mgr1', online: false }
  ];
  const sessions = [
    { machineId: 'm-online', sessionId: 'running', machineGroup: 'hub1', machineManager: 'mgr1', paneId: 'w1:p1', source: 'terminal', state: 'working', status: 'working' },
    { machineId: 'm-online-2', sessionId: 'idle-live', machineGroup: 'hub1', machineManager: 'mgr1', paneId: 'w2:p1', state: 'idle', status: 'idle' },
    { machineId: 'm-online', sessionId: 'stopped', machineGroup: 'hub1', machineManager: 'mgr1', paneId: 'w1:p2', source: 'terminal', state: 'offline', status: 'offline' },
    { machineId: 'm-online', sessionId: 'desktop', machineGroup: 'hub1', machineManager: 'mgr1', paneId: '', source: 'desktop', state: 'working', status: 'working' },
    { machineId: 'm-online', sessionId: 'hidden', machineGroup: 'hub1', machineManager: 'mgr1', paneId: 'w1:p3', source: 'terminal', state: 'working', status: 'working', hiddenByDirectory: true },
    { machineId: 'm-offline', sessionId: 'offline-computer', machineGroup: 'hub1', machineManager: 'mgr1', paneId: 'w3:p1', source: 'terminal', state: 'working', status: 'working' }
  ];

  const active = filterActiveTerminalAgents(sessions, machines, true);
  assert.deepEqual(active.map((s) => s.sessionId), ['running', 'idle-live']);

  const byMachine = groupActiveTerminalAgentsByMachine(sessions, machines);
  assert.deepEqual([...byMachine.keys()], ['m-online', 'm-online-2']);
  assert.deepEqual(byMachine.get('m-online')?.map((s) => s.sessionId), ['running']);
  assert.deepEqual(byMachine.get('m-online-2')?.map((s) => s.sessionId), ['idle-live']);

  // When activeOnly is false, all sessions pass through untouched.
  assert.equal(filterActiveTerminalAgents(sessions, machines, false).length, sessions.length);
});

test('active Agents filter consumes pane_source and excludes Feishu/Botmux and desktop sessions carrying panes (#40479)', () => {
  const machines = [{ id: 'm1', group: 'hub1', manager: 'mgr1', online: true }];
  const base = { machineId: 'm1', machineGroup: 'hub1', machineManager: 'mgr1', state: 'working', status: 'working' };
  const sessions = [
    // Real terminal panes (legacy herdr, orca terminal, explicit pane_source).
    { ...base, sessionId: 'term-herdr', paneId: 'w1:p1', paneSource: 'terminal' },
    { ...base, sessionId: 'term-orca', paneId: 'orca:tab:leaf', sourceKind: 'runtime', sourceInstanceId: 'pi' },
    { ...base, sessionId: 'term-bare', paneId: 'p7' },
    // Botmux / Feishu panes without `source` must NOT fall through hasPane into Running.
    { ...base, sessionId: 'feishu-pane-source', paneId: 'botmux:topic-1', paneSource: 'feishu' },
    { ...base, sessionId: 'feishu-pane-prefix', paneId: 'botmux:topic-2' },
    // Desktop sessions carrying a pane must NOT enter Running (desktop precedence matches sessionorigin.Of).
    { ...base, sessionId: 'desktop-pane-source', paneId: 'w1:p9', paneSource: 'desktop' },
    { ...base, sessionId: 'desktop-codex-app', paneId: 'botmux:topic-3', spaceKind: 'codex_app', sourceKind: 'codex_app_server' },
    { ...base, sessionId: 'desktop-paseo', paneId: 'orca:tab:leaf', host: 'paseo', sourceKind: 'runtime' },
    { ...base, sessionId: 'desktop-cindy', paneId: 'w1:p10', host: 'cindy' },
    { ...base, sessionId: 'desktop-t3code', paneId: 'w1:p11', host: 't3code' },
    { ...base, sessionId: 'desktop-orca-native', paneId: 'w1:p12', sourceKind: 'runtime', sourceInstanceId: 'orca' },
    // Unknown pane_source explicitly marked by server is excluded.
    { ...base, sessionId: 'unknown-pane-source', paneId: 'w1:p13', paneSource: 'unknown' }
  ];

  const active = filterActiveTerminalAgents(sessions, machines, true);
  assert.deepEqual(
    active.map((s) => s.sessionId),
    ['term-herdr', 'term-orca', 'term-bare']
  );

  // Shared server sessionorigin contract fixture parity.
  const fixturePath = path.resolve(HARMONY_ROOT, '..', 'server', 'internal', 'sessionorigin', 'testdata', 'pane_sources.json');
  const contractCases = JSON.parse(readFileSync(fixturePath, 'utf8'));
  for (const c of contractCases) {
    const s = c.session || {};
    const got = resolveActiveAgentOrigin({
      machineId: 'm1',
      sessionId: c.name,
      paneId: s.pane_id,
      spaceKind: s.space_kind,
      host: s.host,
      sourceKind: s.source_kind,
      sourceInstanceId: s.source_instance_id
    });
    assert.equal(got, c.want, `pane_sources.json contract mismatch for ${c.name}`);
  }
});

test('short Settings partitions Common categories and More Settings while keeping full search coverage', () => {
  const ctx = {
    pairedHub: true,
    connected: true,
    features: ['model_configuration', 'modules', 'module.recording', 'module.health', 'module.weekly-review'],
    hasScreenSharing: true,
    hasAlarms: true
  };
  const sections = settingsV2Sections(ctx);
  const partitioned = partitionShortSettingsCategories(sections);
  assert.deepEqual(
    partitioned.commonCategories.map((c) => c.id),
    [...SHORT_SETTINGS_COMMON_CATEGORY_IDS]
  );
  const allIds = sections.flatMap((s) => s.categories.map((c) => c.id));
  assert.equal(partitioned.commonCategories.length + partitioned.moreCategories.length, allIds.length);
  assert.ok(partitioned.moreCategories.some((c) => c.id === 'appearance'));
  assert.ok(partitioned.moreCategories.some((c) => c.id === 'labs'));

  // Templates entry lives in Settings › Agents and is discoverable via search in en/zh/ja.
  assert.ok(settingsV2EntriesInCategory('agents', ctx).some((e) => e.id === 'phone_agent_templates'));
  assert.equal(phoneSettingsLink('phone_agent_templates'), 'phone_agent_templates');
  assert.deepEqual(pushPhoneSetting([], 'phone_agent_templates'), ['phone_agent_templates']);
  assert.equal(resolveSettingsLabelKey('phone_agent_templates'), 'native_templates_title');

  for (const query of ['Templates', 'Agent console', '模板', '控制台', 'テンプレート']) {
    const res = searchSettingsV2(query, ctx, (k) => k);
    assert.ok(
      res.entries.some((m) => m.routePage === 'phone_agent_templates'),
      `expected search hit for ${query}`
    );
  }
});

test('native_templates.json has 4-locale parity (base, en_US, zh_CN, ja_JP), non-empty values, and zero duplicates', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = [];
  for (const locale of locales) {
    const map = loadLocaleStrings(locale);
    assert.ok(map.size >= 40, `${locale} should define all native template strings`);
    for (const [k, v] of map.entries()) {
      assert.ok(typeof v === 'string' && v.trim().length > 0, `${locale}:${k} must be non-empty`);
    }
    // Verify no duplicate keys across sibling element files in this locale.
    const elementDir = path.join(RESOURCES_ROOT, locale, 'element');
    const otherKeys = new Set();
    for (const fileName of readdirSync(elementDir)) {
      if (!fileName.endsWith('.json') || fileName === 'native_templates.json' || fileName === 'color.json' || fileName === 'float.json') continue;
      const other = JSON.parse(readFileSync(path.join(elementDir, fileName), 'utf8'));
      for (const item of other.string || []) otherKeys.add(item.name);
    }
    for (const k of map.keys()) {
      assert.ok(!otherKeys.has(k), `duplicate key ${k} across element files in ${locale}`);
    }
    keySets.push(new Set(map.keys()));

    // Check templateTitle / templateDetail resolve cleanly with real locale catalog.
    const merged = loadMergedLocaleCatalog(locale);
    const tr = (key) => merged.get(key) || key;
    assert.ok(templateTitle(DEFAULT_PERSONA_TEMPLATE, locale, tr).length > 0);
    assert.ok(templateDetail(DEFAULT_PERSONA_TEMPLATE, locale, tr).length > 0);
  }
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual([...keySets[i]].sort(), [...keySets[0]].sort(), `locale key mismatch for ${locales[i]}`);
  }
});
