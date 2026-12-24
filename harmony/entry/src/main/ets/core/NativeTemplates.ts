/**
 * Shared Persona native Agent console template format on HarmonyOS (#40372, aligned with iOS #17129).
 *
 * Pure TypeScript (zero `@kit.*` / ArkUI imports) so Node.js 24+ host unit tests import and exercise
 * parsing, deep-link extraction, preview planning, apply/persist/default-restore state transitions,
 * and plain main-chat / active-agents / short-settings filters directly.
 */

export const NATIVE_TEMPLATE_MAX_BYTES: number = 200_000;
export const NATIVE_TEMPLATE_STORAGE_PREFS: string = 'persona_native_templates';
export const NATIVE_TEMPLATE_ENABLED_KEY: string = 'persona.harmony.console.enabled';
export const NATIVE_TEMPLATE_NAME_KEY: string = 'persona.harmony.console.name';

export type PersonaTemplateLocale = 'en' | 'zh-Hans' | 'ja';

export interface PersonaTemplateBrowser {
  readonly phoneNav?: 'switch' | 'tabs';
  readonly mainChat?: 'full' | 'plain';
  readonly agentsView?: 'full' | 'active';
  readonly settingsView?: 'full' | 'short';
  readonly sidebarView?: 'full' | 'agents';
}

export interface PersonaTemplate {
  readonly id: string;
  readonly name: Readonly<Record<string, string>>;
  readonly description: Readonly<Record<string, string>>;
  readonly browser?: PersonaTemplateBrowser;
  readonly hasNavigation: boolean;
  readonly hasExtensions: boolean;
  readonly hasSettings: boolean;
  readonly isBuiltIn: boolean;
}

export type NativeTemplateParseErrorCode =
  | 'empty'
  | 'too_large'
  | 'invalid_json'
  | 'invalid_base64'
  | 'no_template_parameter'
  | 'not_object'
  | 'version'
  | 'id'
  | 'name'
  | 'unknown_part'
  | 'browser';

export class PersonaTemplateParseError extends Error {
  readonly code: NativeTemplateParseErrorCode;
  readonly detail: string;

  constructor(code: NativeTemplateParseErrorCode, detail: string = '') {
    super(detail ? code + ':' + detail : code);
    this.name = 'PersonaTemplateParseError';
    this.code = code;
    this.detail = detail;
  }
}

export type NativeTemplateItemStatus = 'change' | 'unchanged' | 'unsupported';

export interface NativeTemplateItem {
  readonly id: string;
  readonly titleKey: string;
  readonly beforeKey: string;
  readonly afterKey: string;
  readonly status: NativeTemplateItemStatus;
  readonly noteKey?: string;
}

export interface NativeTemplateState {
  readonly enabled: boolean;
  readonly templateName: string;
}

export interface NativeTemplateApplyResult {
  readonly applied: boolean;
  readonly state: NativeTemplateState;
}

export type AgentConsoleTab = 'main_chat' | 'agents' | 'settings';
export type AgentConsoleAgentsSegment = 'running' | 'external';

export interface PlainMainChatLineInput {
  readonly kind: 'message' | 'supervision' | 'feed' | 'plan' | 'question' | 'other';
  readonly supervisionLive?: boolean;
  readonly feedKind?: string;
}

export interface ActiveTerminalAgentInput {
  readonly machineId: string;
  readonly sessionId: string;
  readonly machineGroup?: string;
  readonly machineManager?: string;
  readonly paneId?: string;
  readonly paneSource?: string;
  readonly source?: string;
  readonly spaceKind?: string;
  readonly host?: string;
  readonly sourceKind?: string;
  readonly sourceInstanceId?: string;
  readonly state?: string;
  readonly status?: string;
  readonly hiddenByDirectory?: boolean;
  readonly archived?: boolean;
  readonly assistant?: boolean;
}

export interface ActiveTerminalMachineInput {
  readonly id: string;
  readonly group?: string;
  readonly manager?: string;
  readonly online: boolean;
}

export interface ShortSettingsCategoryLike {
  readonly id: string;
}

export interface ShortSettingsSectionLike<TCat extends ShortSettingsCategoryLike = ShortSettingsCategoryLike> {
  readonly group: { readonly id: string };
  readonly categories: readonly TCat[];
}

export interface ShortSettingsProjection<TCat extends ShortSettingsCategoryLike = ShortSettingsCategoryLike> {
  readonly commonCategories: TCat[];
  readonly moreCategories: TCat[];
}

export const DEFAULT_NATIVE_TEMPLATE_STATE: NativeTemplateState = {
  enabled: false,
  templateName: ''
};

export const DEFAULT_PERSONA_TEMPLATE: PersonaTemplate = {
  id: 'default',
  name: {},
  description: {},
  browser: {
    phoneNav: 'switch',
    mainChat: 'full',
    agentsView: 'full',
    settingsView: 'full',
    sidebarView: 'full'
  },
  hasNavigation: false,
  hasExtensions: false,
  hasSettings: false,
  isBuiltIn: true
};

/**
 * Common Settings v2 categories kept on the top level of Short Settings when the Agent console
 * template is active; every remaining category stays reachable under More Settings and via search.
 */
export const SHORT_SETTINGS_COMMON_CATEGORY_IDS: readonly string[] = [
  'general',
  'models',
  'agents',
  'devices',
  'hub'
];

const KNOWN_TOP_LEVEL_KEYS: ReadonlySet<string> = new Set([
  'persona_template',
  'id',
  'name',
  'description',
  'browser',
  'navigation',
  'extensions',
  'settings'
]);

const KNOWN_BROWSER_KEYS: ReadonlySet<string> = new Set([
  'phone_nav',
  'sidebar_icons',
  'modules_off',
  'main_chat',
  'agents_view',
  'settings_view',
  'sidebar_view'
]);

const KNOWN_LOCALES: ReadonlySet<string> = new Set(['en', 'zh-Hans', 'ja']);
const TEMPLATE_ID_PATTERN: RegExp = /^[a-z0-9][a-z0-9-]{0,63}$/;
const SCHEME_PREFIX_PATTERN: RegExp = /^[a-zA-Z][a-zA-Z0-9+.-]*:/;

const PLAIN_MAIN_CHAT_HIDDEN_FEED_KINDS: ReadonlySet<string> = new Set([
  'brief',
  'today',
  'inbox_suggestion',
  'inboxSuggestion'
]);

function utf8ByteLength(value: string): number {
  let bytes = 0;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x80) {
      bytes += 1;
    } else if (code < 0x800) {
      bytes += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < value.length) {
      const next = value.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4;
        i++;
      } else {
        bytes += 3;
      }
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

function decodeBase64UrlToUtf8(input: string): string | undefined {
  if (!input || /[^A-Za-z0-9+/_=-]/.test(input)) return undefined;
  const standard = input.replace(/-/g, '+').replace(/_/g, '/');
  const pad = (4 - (standard.length % 4)) % 4;
  if (pad === 3) return undefined;
  const padded = standard + '='.repeat(pad);
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  const bytes: number[] = [];
  for (let i = 0; i < padded.length; i += 4) {
    const c0 = alphabet.indexOf(padded[i]);
    const c1 = alphabet.indexOf(padded[i + 1]);
    const ch2 = padded[i + 2];
    const ch3 = padded[i + 3];
    const c2 = ch2 === '=' ? -1 : alphabet.indexOf(ch2);
    const c3 = ch3 === '=' ? -1 : alphabet.indexOf(ch3);
    if (c0 < 0 || c1 < 0 || (ch2 !== '=' && c2 < 0) || (ch3 !== '=' && c3 < 0)) return undefined;
    if (ch2 === '=' && ch3 !== '=') return undefined;
    if (ch2 === '=' && i + 4 < padded.length) return undefined;
    if (ch3 === '=' && i + 4 < padded.length) return undefined;
    bytes.push((c0 << 2) | (c1 >> 4));
    if (c2 >= 0) bytes.push(((c1 & 0x0f) << 4) | (c2 >> 2));
    if (c3 >= 0) bytes.push(((c2 & 0x03) << 6) | c3);
  }
  return decodeUtf8Bytes(bytes);
}

function decodeUtf8Bytes(bytes: readonly number[]): string | undefined {
  let out = '';
  let i = 0;
  while (i < bytes.length) {
    const b0 = bytes[i++];
    if (b0 < 0x80) {
      out += String.fromCharCode(b0);
    } else if ((b0 & 0xe0) === 0xc0) {
      if (i >= bytes.length) return undefined;
      const b1 = bytes[i++];
      if ((b1 & 0xc0) !== 0x80) return undefined;
      const cp = ((b0 & 0x1f) << 6) | (b1 & 0x3f);
      if (cp < 0x80) return undefined;
      out += String.fromCharCode(cp);
    } else if ((b0 & 0xf0) === 0xe0) {
      if (i + 1 >= bytes.length) return undefined;
      const b1 = bytes[i++];
      const b2 = bytes[i++];
      if ((b1 & 0xc0) !== 0x80 || (b2 & 0xc0) !== 0x80) return undefined;
      const cp = ((b0 & 0x0f) << 12) | ((b1 & 0x3f) << 6) | (b2 & 0x3f);
      if (cp < 0x800 || (cp >= 0xd800 && cp <= 0xdfff)) return undefined;
      out += String.fromCharCode(cp);
    } else if ((b0 & 0xf8) === 0xf0) {
      if (i + 2 >= bytes.length) return undefined;
      const b1 = bytes[i++];
      const b2 = bytes[i++];
      const b3 = bytes[i++];
      if ((b1 & 0xc0) !== 0x80 || (b2 & 0xc0) !== 0x80 || (b3 & 0xc0) !== 0x80) return undefined;
      const cp = ((b0 & 0x07) << 18) | ((b1 & 0x3f) << 12) | ((b2 & 0x3f) << 6) | (b3 & 0x3f);
      if (cp < 0x10000 || cp > 0x10ffff) return undefined;
      const offset = cp - 0x10000;
      out += String.fromCharCode(0xd800 + (offset >> 10), 0xdc00 + (offset & 0x3ff));
    } else {
      return undefined;
    }
  }
  return out;
}

interface ParsedUrlParts {
  readonly scheme: string;
  readonly path: string;
  readonly query: string;
}

function parseUrlParts(raw: string): ParsedUrlParts | undefined {
  const trimmed = raw.trim();
  const schemeMatch = SCHEME_PREFIX_PATTERN.exec(trimmed);
  if (!schemeMatch) return undefined;
  const scheme = schemeMatch[0].slice(0, -1).toLowerCase();
  const rest = trimmed.slice(schemeMatch[0].length);
  const hashIdx = rest.indexOf('#');
  const withoutHash = hashIdx >= 0 ? rest.slice(0, hashIdx) : rest;
  const queryIdx = withoutHash.indexOf('?');
  const authorityAndPath = queryIdx >= 0 ? withoutHash.slice(0, queryIdx) : withoutHash;
  const query = queryIdx >= 0 ? withoutHash.slice(queryIdx + 1) : '';
  let path = authorityAndPath;
  if (authorityAndPath.startsWith('//')) {
    const afterSlashes = authorityAndPath.slice(2);
    const slashIdx = afterSlashes.indexOf('/');
    path = slashIdx >= 0 ? afterSlashes.slice(slashIdx) : '';
  }
  return { scheme, path, query };
}

function queryParam(query: string, name: string): string | undefined {
  if (!query) return undefined;
  const parts = query.split('&');
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part) continue;
    const eq = part.indexOf('=');
    const rawKey = eq >= 0 ? part.slice(0, eq) : part;
    let key: string;
    try {
      key = decodeURIComponent(rawKey.replace(/\+/g, ' '));
    } catch (_) {
      continue;
    }
    if (key !== name) continue;
    const rawVal = eq >= 0 ? part.slice(eq + 1) : '';
    try {
      return decodeURIComponent(rawVal.replace(/\+/g, ' '));
    } catch (_) {
      return undefined;
    }
  }
  return undefined;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function parseLocalizedMap(raw: unknown): Record<string, string> | undefined {
  if (raw === undefined || raw === null) return undefined;
  if (typeof raw === 'string') {
    if (!raw.trim()) return undefined;
    return { en: raw, 'zh-Hans': raw, ja: raw };
  }
  if (!isPlainObject(raw)) {
    throw new PersonaTemplateParseError('name');
  }
  const out: Record<string, string> = {};
  const keys = Object.keys(raw);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    const value = raw[key];
    if (!KNOWN_LOCALES.has(key) || typeof value !== 'string' || !value.trim()) {
      throw new PersonaTemplateParseError('name');
    }
    out[key] = value;
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

function readBrowserEnum<T extends string>(
  obj: Record<string, unknown>,
  key: string,
  allowed: readonly T[]
): T | undefined {
  if (!(key in obj) || obj[key] === undefined) return undefined;
  const val = obj[key];
  if (typeof val !== 'string' || !allowed.includes(val as T)) {
    throw new PersonaTemplateParseError('browser', key);
  }
  return val as T;
}

function parseTemplateObject(raw: Record<string, unknown>): PersonaTemplate {
  const version = raw['persona_template'];
  if (typeof version !== 'number' || !Number.isInteger(version) || version !== 1) {
    throw new PersonaTemplateParseError('version');
  }
  const id = raw['id'];
  if (typeof id !== 'string' || !TEMPLATE_ID_PATTERN.test(id)) {
    throw new PersonaTemplateParseError('id');
  }
  const name = parseLocalizedMap(raw['name']);
  if (!name || Object.keys(name).length === 0) {
    throw new PersonaTemplateParseError('name');
  }
  const topKeys = Object.keys(raw);
  for (let i = 0; i < topKeys.length; i++) {
    if (!KNOWN_TOP_LEVEL_KEYS.has(topKeys[i])) {
      throw new PersonaTemplateParseError('unknown_part', topKeys[i]);
    }
  }
  let browser: PersonaTemplateBrowser | undefined = undefined;
  if ('browser' in raw && raw['browser'] !== undefined) {
    const rawBrowser = raw['browser'];
    if (!isPlainObject(rawBrowser)) {
      throw new PersonaTemplateParseError('browser', 'browser');
    }
    const browserKeys = Object.keys(rawBrowser);
    for (let i = 0; i < browserKeys.length; i++) {
      if (!KNOWN_BROWSER_KEYS.has(browserKeys[i])) {
        throw new PersonaTemplateParseError('unknown_part', 'browser.' + browserKeys[i]);
      }
    }
    browser = {
      phoneNav: readBrowserEnum(rawBrowser, 'phone_nav', ['switch', 'tabs']),
      mainChat: readBrowserEnum(rawBrowser, 'main_chat', ['full', 'plain']),
      agentsView: readBrowserEnum(rawBrowser, 'agents_view', ['full', 'active']),
      settingsView: readBrowserEnum(rawBrowser, 'settings_view', ['full', 'short']),
      sidebarView: readBrowserEnum(rawBrowser, 'sidebar_view', ['full', 'agents'])
    };
    // `modules_off` and `sidebar_icons` are accepted by the shared format and ignored natively.
  }
  const description = parseLocalizedMap(raw['description']) || {};
  return {
    id,
    name,
    description,
    browser,
    hasNavigation: raw['navigation'] !== undefined && raw['navigation'] !== null,
    hasExtensions: raw['extensions'] !== undefined && raw['extensions'] !== null,
    hasSettings: raw['settings'] !== undefined && raw['settings'] !== null,
    isBuiltIn: false
  };
}

function decodeJsonObject(jsonText: string): Record<string, unknown> {
  let parsed: unknown;
  try {
    parsed = JSON.parse(jsonText) as unknown;
  } catch (_) {
    throw new PersonaTemplateParseError('invalid_json');
  }
  if (!isPlainObject(parsed)) {
    throw new PersonaTemplateParseError('not_object');
  }
  return parsed;
}

/**
 * Parses a Persona template from `"default"`, raw `persona_template: 1` JSON, a base64url payload,
 * or a URL carrying `?template=...` (`persona://template?template=...` or `.../settings?...&template=...`).
 */
export function parsePersonaTemplate(input: string, depth: number = 0): PersonaTemplate {
  const trimmed = input.trim();
  if (!trimmed) {
    throw new PersonaTemplateParseError('empty');
  }
  if (utf8ByteLength(trimmed) > NATIVE_TEMPLATE_MAX_BYTES) {
    throw new PersonaTemplateParseError('too_large');
  }
  if (trimmed === 'default') {
    return DEFAULT_PERSONA_TEMPLATE;
  }
  if (trimmed.startsWith('{')) {
    return parseTemplateObject(decodeJsonObject(trimmed));
  }
  const urlParts = parseUrlParts(trimmed);
  if (urlParts) {
    if (depth >= 2) {
      throw new PersonaTemplateParseError('no_template_parameter');
    }
    const encoded = queryParam(urlParts.query, 'template');
    if (!encoded) {
      throw new PersonaTemplateParseError('no_template_parameter');
    }
    return parsePersonaTemplate(encoded, depth + 1);
  }
  const decoded = decodeBase64UrlToUtf8(trimmed);
  if (decoded === undefined) {
    throw new PersonaTemplateParseError('invalid_base64');
  }
  return parseTemplateObject(decodeJsonObject(decoded));
}

/**
 * Extracts the `template` query parameter from a shared web Settings link (`.../settings?...&template=...`)
 * or a `persona://template?template=...` deep link. Matches iOS `NativeTemplateLink.parameter`.
 */
export function extractTemplateLinkParameter(url: string): string | undefined {
  const parts = parseUrlParts(url);
  if (!parts) return undefined;
  const value = queryParam(parts.query, 'template');
  if (!value) return undefined;
  if (parts.scheme === 'persona') return value;
  return parts.path.endsWith('/settings') ? value : undefined;
}

export function isDefaultPersonaTemplate(template: PersonaTemplate): boolean {
  return template.id === 'default';
}

export function normalizeTemplateLocale(language: string): PersonaTemplateLocale {
  if (language.startsWith('zh')) return 'zh-Hans';
  if (language.startsWith('ja')) return 'ja';
  return 'en';
}

export function localizedTemplateText(
  values: Readonly<Record<string, string>>,
  language: string = 'en'
): string {
  const locale = normalizeTemplateLocale(language);
  const direct = values[locale];
  if (direct) return direct;
  if (values['en']) return values['en'];
  const keys = Object.keys(values);
  return keys.length > 0 ? values[keys[0]] : '';
}

export function templateTitle(
  template: PersonaTemplate,
  language: string,
  translate: (key: string) => string
): string {
  return template.isBuiltIn
    ? translate('native_template_default_title')
    : localizedTemplateText(template.name, language);
}

export function templateDetail(
  template: PersonaTemplate,
  language: string,
  translate: (key: string) => string
): string {
  return template.isBuiltIn
    ? translate('native_template_default_detail')
    : localizedTemplateText(template.description, language);
}

export function templateParseErrorKey(code: NativeTemplateParseErrorCode): string {
  switch (code) {
    case 'empty': return 'native_template_err_empty';
    case 'too_large': return 'native_template_err_too_large';
    case 'invalid_json': return 'native_template_err_invalid_json';
    case 'invalid_base64':
    case 'no_template_parameter': return 'native_template_err_unreadable_link';
    case 'not_object': return 'native_template_err_not_object';
    case 'version': return 'native_template_err_version';
    case 'id': return 'native_template_err_id';
    case 'name': return 'native_template_err_name';
    case 'unknown_part': return 'native_template_err_unknown_part';
    case 'browser': return 'native_template_err_browser';
  }
}

export function formatTemplateParseError(
  error: PersonaTemplateParseError,
  translate: (key: string) => string
): string {
  const base = translate(templateParseErrorKey(error.code));
  if (error.detail && (error.code === 'unknown_part' || error.code === 'browser')) {
    return base.replace('{part}', () => error.detail);
  }
  return base;
}

/**
 * Plans the native HarmonyOS preview lines for a parsed template against the current device state.
 * Matches iOS `NativeTemplateStore.plan(_:)`: separates `change`, `unchanged`, and `unsupported`.
 */
export function planNativeTemplate(
  template: PersonaTemplate,
  state: NativeTemplateState
): NativeTemplateItem[] {
  if (isDefaultPersonaTemplate(template)) {
    return [{
      id: 'navigation',
      titleKey: 'native_template_item_console',
      beforeKey: state.enabled ? 'native_template_state_on' : 'native_template_state_off',
      afterKey: 'native_template_state_off',
      status: state.enabled ? 'change' : 'unchanged'
    }];
  }
  const b = template.browser;
  const out: NativeTemplateItem[] = [];
  if (b && (b.phoneNav !== undefined || b.mainChat !== undefined || b.agentsView !== undefined ||
    b.settingsView !== undefined || b.sidebarView !== undefined)) {
    out.push({
      id: 'console',
      titleKey: 'native_template_item_console',
      beforeKey: state.enabled ? 'native_template_state_on' : 'native_template_state_off',
      afterKey: 'native_template_state_on',
      status: state.enabled ? 'unchanged' : 'change',
      noteKey: 'native_template_note_console'
    });
  }
  if (b?.mainChat === 'plain') {
    out.push({
      id: 'chat',
      titleKey: 'main_chat',
      beforeKey: 'native_template_value_everything',
      afterKey: 'native_template_value_plain_chat',
      status: 'change'
    });
  }
  if (b?.agentsView === 'active') {
    out.push({
      id: 'agents',
      titleKey: 'agents',
      beforeKey: 'native_template_value_everything',
      afterKey: 'native_template_value_active_agents',
      status: 'change'
    });
  }
  if (b?.settingsView === 'short') {
    out.push({
      id: 'settings',
      titleKey: 'settings',
      beforeKey: 'native_template_value_every_category',
      afterKey: 'native_template_value_short_settings',
      status: 'change'
    });
  }
  if (template.hasNavigation) {
    out.push({
      id: 'navigation-part',
      titleKey: 'native_template_item_hub_navigation',
      beforeKey: '',
      afterKey: '',
      status: 'unsupported',
      noteKey: 'native_template_note_hub_navigation'
    });
  }
  if (template.hasExtensions) {
    out.push({
      id: 'extensions',
      titleKey: 'native_template_item_extensions',
      beforeKey: '',
      afterKey: '',
      status: 'unsupported',
      noteKey: 'native_template_note_extensions'
    });
  }
  if (template.hasSettings) {
    out.push({
      id: 'server-settings',
      titleKey: 'native_template_item_assistant_settings',
      beforeKey: '',
      afterKey: '',
      status: 'unsupported',
      noteKey: 'native_template_note_assistant_settings'
    });
  }
  return out;
}

export function canApplyNativeTemplate(template: PersonaTemplate): boolean {
  if (isDefaultPersonaTemplate(template)) return true;
  const b = template.browser;
  return b?.mainChat === 'plain' && b?.agentsView === 'active' && b?.settingsView === 'short';
}

/**
 * Pure state transition for applying a parsed template (or built-in Default) locally on this device.
 */
export function applyNativeTemplate(
  template: PersonaTemplate,
  state: NativeTemplateState,
  resolvedTitle?: string
): NativeTemplateApplyResult {
  if (isDefaultPersonaTemplate(template)) {
    return {
      applied: true,
      state: { enabled: false, templateName: '' }
    };
  }
  if (!canApplyNativeTemplate(template)) {
    return { applied: false, state };
  }
  const title = (resolvedTitle ?? localizedTemplateText(template.name, 'en')).trim();
  return {
    applied: true,
    state: {
      enabled: true,
      templateName: title
    }
  };
}

export function serializeNativeTemplateState(state: NativeTemplateState): string {
  return JSON.stringify({
    enabled: state.enabled === true,
    templateName: state.enabled === true ? state.templateName : ''
  });
}

export function parseNativeTemplateState(raw: string | undefined | null): NativeTemplateState {
  if (!raw) return DEFAULT_NATIVE_TEMPLATE_STATE;
  try {
    const parsed = JSON.parse(raw) as unknown;
    if (!isPlainObject(parsed)) return DEFAULT_NATIVE_TEMPLATE_STATE;
    const enabled = parsed['enabled'] === true;
    const templateName = enabled && typeof parsed['templateName'] === 'string' ? parsed['templateName'] : '';
    return { enabled, templateName };
  } catch (_) {
    return DEFAULT_NATIVE_TEMPLATE_STATE;
  }
}

/**
 * Maps an existing HarmonyOS shell section index to one of the three Agent console tabs.
 * External conversations live inside Agents, never as a fourth tab.
 */
export function resolveAgentConsoleTab(section: number): AgentConsoleTab {
  if (section === 1) return 'agents';
  if (section === 3) return 'settings';
  return 'main_chat';
}

export function sectionForAgentConsoleTab(tab: AgentConsoleTab): number {
  if (tab === 'agents') return 1;
  if (tab === 'settings') return 3;
  return 0;
}

/**
 * Plain Main Chat line filter (#40372 / iOS #17129):
 * Keeps owner questions, replies, plans, pending cards waiting on the owner, and live supervision
 * rounds, while hiding finished background supervision rounds and briefing/today/inbox-suggestion
 * feed lines from the main assistant timeline.
 */
export function shouldKeepPlainMainChatLine(line: PlainMainChatLineInput): boolean {
  if (line.kind === 'supervision') {
    return line.supervisionLive === true;
  }
  if (line.kind === 'feed') {
    const feedKind = (line.feedKind || '').trim();
    return !PLAIN_MAIN_CHAT_HIDDEN_FEED_KINDS.has(feedKind);
  }
  return true;
}

export function filterPlainMainChatLines<T extends PlainMainChatLineInput>(
  lines: readonly T[],
  plainMainChat: boolean,
  isAssistantConversation: boolean,
  isBackgroundActivity: boolean = false
): T[] {
  if (!plainMainChat || !isAssistantConversation || isBackgroundActivity) {
    return lines.slice();
  }
  return lines.filter((line: T): boolean => shouldKeepPlainMainChatLine(line));
}

export function isPlainMainChatHiddenFeedKind(kind: string): boolean {
  return PLAIN_MAIN_CHAT_HIDDEN_FEED_KINDS.has((kind || '').trim());
}

function machineRefKey(id: string, group?: string, manager?: string): string {
  return (group || '') + '|' + (manager || '') + '|' + id;
}

/**
 * Resolves where a session was opened, matching `server/internal/sessionorigin.Of` and
 * Harmony's `agentPaneSource`:
 * 1. Explicit `pane_source` from the session-list summary wins when present.
 * 2. Desktop markers (`space_kind === 'codex_app'`, `host` in paseo/cindy/t3code, or native Orca
 *    chat `source_kind === 'runtime' && source_instance_id === 'orca'`) take precedence even when
 *    a row also carries a terminal or botmux pane.
 * 3. Explicit `source` (if already projected by a caller) is honored next.
 * 4. Otherwise derive from `pane_id`: `botmux:*` -> `'feishu'`, any other non-empty pane -> `'terminal'`.
 */
export function resolveActiveAgentOrigin(session: ActiveTerminalAgentInput): string {
  const paneSource = (session.paneSource || '').trim().toLowerCase();
  if (paneSource) return paneSource;

  const spaceKind = (session.spaceKind || '').trim().toLowerCase();
  const host = (session.host || '').trim().toLowerCase();
  const sourceKind = (session.sourceKind || '').trim().toLowerCase();
  const sourceInstanceId = (session.sourceInstanceId || '').trim().toLowerCase();
  if (
    spaceKind === 'codex_app' ||
    host === 'paseo' ||
    host === 'cindy' ||
    host === 't3code' ||
    (sourceKind === 'runtime' && sourceInstanceId === 'orca')
  ) {
    return 'desktop';
  }

  const explicitSource = (session.source || '').trim().toLowerCase();
  if (explicitSource) return explicitSource;

  const pane = (session.paneId || '').trim();
  if (!pane) return 'unknown';
  const marker = pane.indexOf(':');
  const paneHost = marker < 0 ? '' : pane.slice(0, marker).toLowerCase();
  if (paneHost === 'botmux') return 'feishu';
  return 'terminal';
}

export function isRunningTerminalAgent(
  session: ActiveTerminalAgentInput,
  onlineMachineKeys: ReadonlySet<string>,
  onlineMachineIds: ReadonlySet<string>
): boolean {
  if (session.hiddenByDirectory === true || session.archived === true || session.assistant === true) {
    return false;
  }
  const hasPane = !!(session.paneId && session.paneId.trim());
  if (!hasPane || resolveActiveAgentOrigin(session) !== 'terminal') return false;
  const state = (session.state || '').trim().toLowerCase();
  const status = (session.status || '').trim().toLowerCase();
  if (state === 'offline' || state === 'unknown' || status === 'offline' || status === 'unknown') {
    return false;
  }
  if (!session.machineId) return false;
  if (session.machineGroup || session.machineManager) {
    const exact = machineRefKey(session.machineId, session.machineGroup, session.machineManager);
    if (onlineMachineKeys.has(exact)) return true;
  }
  return onlineMachineIds.has(session.machineId);
}

/**
 * Active Agents filter for the Agent console Running segment (#40372 / iOS #17129):
 * Lists only live terminal Agents on online computers (excluding stopped/offline/desktop/hidden sessions).
 */
export function filterActiveTerminalAgents<T extends ActiveTerminalAgentInput>(
  sessions: readonly T[],
  machines: readonly ActiveTerminalMachineInput[],
  activeOnly: boolean = true
): T[] {
  if (!activeOnly) return sessions.slice();
  const onlineKeys = new Set<string>();
  const onlineIds = new Set<string>();
  for (let i = 0; i < machines.length; i++) {
    const m = machines[i];
    if (!m.online || !m.id) continue;
    onlineKeys.add(machineRefKey(m.id, m.group, m.manager));
    onlineIds.add(m.id);
  }
  return sessions.filter((session: T): boolean => isRunningTerminalAgent(session, onlineKeys, onlineIds));
}

/**
 * Groups live terminal Agents by computer (`machineId`), preserving encounter order of computers and sessions.
 */
export function groupActiveTerminalAgentsByMachine<T extends ActiveTerminalAgentInput>(
  sessions: readonly T[],
  machines: readonly ActiveTerminalMachineInput[]
): Map<string, T[]> {
  const active = filterActiveTerminalAgents(sessions, machines, true);
  const grouped = new Map<string, T[]>();
  for (let i = 0; i < active.length; i++) {
    const item = active[i];
    const bucket = grouped.get(item.machineId);
    if (bucket) bucket.push(item);
    else grouped.set(item.machineId, [item]);
  }
  return grouped;
}

/**
 * Short Settings category filter (#40372 / iOS #17129):
 * Splits visible Settings v2 categories into Common categories and More Settings while keeping
 * search across every category unaffected.
 */
export function partitionShortSettingsCategories<TCat extends ShortSettingsCategoryLike>(
  sections: readonly ShortSettingsSectionLike<TCat>[]
): ShortSettingsProjection<TCat> {
  const byId = new Map<string, TCat>();
  const ordered: TCat[] = [];
  for (let i = 0; i < sections.length; i++) {
    const cats = sections[i].categories;
    for (let j = 0; j < cats.length; j++) {
      const cat = cats[j];
      if (!byId.has(cat.id)) {
        byId.set(cat.id, cat);
        ordered.push(cat);
      }
    }
  }
  const commonSet = new Set<string>(SHORT_SETTINGS_COMMON_CATEGORY_IDS);
  const commonCategories: TCat[] = [];
  for (let i = 0; i < SHORT_SETTINGS_COMMON_CATEGORY_IDS.length; i++) {
    const id = SHORT_SETTINGS_COMMON_CATEGORY_IDS[i];
    const found = byId.get(id);
    if (found) commonCategories.push(found);
  }
  const moreCategories: TCat[] = ordered.filter((cat: TCat): boolean => !commonSet.has(cat.id));
  return { commonCategories, moreCategories };
}
