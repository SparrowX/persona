import { api, ApiError, credentialOwner, subscribeCredentialOwner } from "./api";
import { onDefaultManager, onManagerChoice, shownManager } from "./manager-choice";
import { currentRoster, managerOf, onRoster } from "./managers";
import { installPlacementCounter, type UIPlacementUsageSurface } from "./ui-placement-activation";
import { onUsageOwnerChange, publicUsageOwner } from "./ui-placements-client";
import { webUIPlacementScope, type UIPlacementFormFactor } from "./ui-placements-projection";
import { WEB_UI_PLACEMENT_REGISTRY } from "./ui-placements-registry";
import type { UIPlacementUsageBatch, UIPlacementUsageBucket, UIPlacementUsagePolicy } from "./ui-placement-usage-wire";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, type UIPlacementOwnerRef } from "./ui-placements-wire";
import { mediaMatches, NARROW, PHONE } from "./viewport";

type Policy = UIPlacementUsagePolicy;
type Owner = UIPlacementOwnerRef;
type Source = {
  owner: Owner;
  credential: ReturnType<typeof credentialOwner>;
  path: string;
  buckets: Map<string, UIPlacementUsageBucket>;
  policy?: Policy;
  reading: number;
  saving: boolean;
  failed: boolean;
  timer?: ReturnType<typeof setTimeout>;
};

export interface PlacementUsageSourceSnapshot {
  owner: Owner;
  policy?: Policy;
  saving: boolean;
  failed: boolean;
}

const MAX_BUCKETS = 64;
const MAX_KEEPALIVE_BYTES = 32_768;
const FLUSH_INTERVAL_MS = 60_000;

const sources = new Map<Owner["kind"], Source>();
const listeners = new Set<() => void>();
let snapshot: readonly PlacementUsageSourceSnapshot[] = [];
let started = false;

export function usageSnapshot() { return snapshot; }
export function subscribeUsage(fn: () => void) {
  listeners.add(fn);
  return () => { listeners.delete(fn); };
}

function publish() {
  snapshot = [...sources.values()].map(({ owner, policy, saving, failed }) => ({ owner, policy, saving, failed }));
  listeners.forEach((fn) => fn());
}

function sameOwner(a: Owner | undefined, b: Owner) {
  return a?.kind === b.kind && a.hub_scope === b.hub_scope && a.manager_id === b.manager_id;
}

function live(s: Source) {
  return sources.get(s.owner.kind) === s && s.credential === credentialOwner();
}

function discard(s: Source) {
  if (s.timer !== undefined) clearTimeout(s.timer);
  s.timer = undefined;
  s.buckets.clear();
}

function accept(s: Source, p: Policy) {
  if (!sameOwner(p?.owner, s.owner) || !Number.isSafeInteger(p.generation) || p.generation < 1 || typeof p.enabled !== "boolean") {
    throw new Error("Invalid placement usage policy");
  }
  if (!p.enabled || s.policy?.generation !== p.generation) discard(s);
  s.policy = p;
  s.failed = false;
}

async function refresh(s: Source) {
  if (!live(s) || s.saving) return;
  const request = ++s.reading;
  try {
    const policy = await api<Policy>(s.path, {
      skipManagerSelection: true, passiveReport: true, priority: "low", isAuthContextCurrent: () => live(s),
    });
    if (live(s) && request === s.reading) accept(s, policy);
  } catch {
    if (!live(s) || request !== s.reading) return;
    discard(s);
    s.policy = undefined;
    s.failed = true;
  }
  if (live(s) && request === s.reading) publish();
}

export function refreshUsage() {
  for (const s of sources.values()) void refresh(s);
}

// Use the exact policy displayed when the owner clicked, including for a clear while disabled.
export async function changeUsage(policy: Policy, enabled: boolean | "clear"): Promise<Policy | undefined> {
  const s = sources.get(policy.owner.kind);
  if (!s || !live(s) || s.saving || s.policy?.generation !== policy.generation || !sameOwner(policy.owner, s.owner)) {
    return undefined;
  }
  ++s.reading;
  s.saving = true;
  discard(s);
  publish();
  try {
    const result = await api<Policy>(s.path, {
      method: enabled === "clear" ? "DELETE" : "PATCH",
      json: enabled === "clear" ? policy : { ...policy, enabled },
      skipManagerSelection: true, timeout: 10_000, isAuthContextCurrent: () => live(s),
    });
    if (!live(s) || result.generation <= policy.generation) throw new Error("Stale placement usage policy");
    accept(s, result);
    return result;
  } catch {
    if (live(s)) {
      s.policy = undefined;
      s.failed = true;
    }
    return undefined;
  } finally {
    s.saving = false;
    if (live(s)) publish();
  }
}

function fitKeepalive(owner: Owner, generation: number, buckets: UIPlacementUsageBucket[]): UIPlacementUsageBatch | undefined {
  let end = buckets.length;
  while (end > 0) {
    const body: UIPlacementUsageBatch = { owner, generation, buckets: end === buckets.length ? buckets : buckets.slice(0, end) };
    if (JSON.stringify(body).length <= MAX_KEEPALIVE_BYTES) return body;
    end = Math.floor(end / 2);
  }
  return undefined;
}

async function flush(s: Source, keepalive = false) {
  const policy = s.policy;
  const buckets = [...s.buckets.values()];
  discard(s); // Swap/clear before sending so a second lifecycle event cannot replay the same increments.
  if (!policy?.enabled || !buckets.length || s.saving || !live(s)) return;
  const body = keepalive
    ? fitKeepalive(s.owner, policy.generation, buckets)
    : { owner: s.owner, generation: policy.generation, buckets };
  if (!body) return;
  try {
    await api<void>(s.path, {
      method: "POST", json: body, keepalive, priority: "low", passiveReport: true,
      skipManagerSelection: true, ...(keepalive ? {} : { timeout: 5_000 }),
      isAuthContextCurrent: () => live(s),
    });
  } catch (err) {
    // Never replay a sum after an uncertain commit. Re-read only the control state on generation conflict.
    if (err instanceof ApiError && err.status === 409 && live(s) && s.policy?.generation === policy.generation) {
      discard(s);
      s.policy = undefined;
      publish();
      void refresh(s);
    }
  }
}

function flushHidden() {
  for (const s of sources.values()) void flush(s, true);
}

function visibilityChanged() {
  if (document.visibilityState === "hidden") flushHidden();
  else refreshUsage();
}

function connect(kind: Owner["kind"], owner?: Owner) {
  const previous = sources.get(kind);
  if (previous && owner && sameOwner(previous.owner, owner) && live(previous)) return;
  if (previous) {
    discard(previous);
    sources.delete(kind);
  }
  if (!owner || owner.kind !== kind) return;
  const prefix = kind === "hub_public" ? "" : `/managers/${encodeURIComponent(owner.manager_id)}`;
  const s: Source = {
    owner, credential: credentialOwner(), path: `${prefix}/navigation/placements/usage`,
    buckets: new Map(), reading: 0, saving: false, failed: false,
  };
  sources.set(kind, s);
  void refresh(s);
}

let entryRegionMap: Map<string, string> | undefined;

function regionForEntry(id: string): string {
  if (id.startsWith("saved-prompt/")) return "core/composer.saved-prompts";
  if (!entryRegionMap) {
    entryRegionMap = new Map();
    for (const regions of Object.values(WEB_UI_PLACEMENT_REGISTRY)) {
      for (const region of regions) {
        if ("entries" in region && region.entries) {
          for (const entry of region.entries) {
            const entryId = typeof entry === "string" ? entry : entry.id;
            entryRegionMap.set(entryId, region.id);
          }
        }
      }
    }
  }
  return entryRegionMap.get(id) ?? "";
}

function canonicalRegion(region: string, id: string) {
  const resolved = region || regionForEntry(id);
  return resolved === "core/composer.status-bar" ? "core/composer.actions" : resolved;
}

function countActivation(
  form: UIPlacementFormFactor | undefined,
  rawRegion: string,
  id: string,
  surface: UIPlacementUsageSurface,
) {
  const region = canonicalRegion(rawRegion, id);
  const s = sources.get(region === "core/composer.saved-prompts" ? "assistant_private" : "hub_public");
  if (!s || !s.policy?.enabled || s.saving || !live(s) || !id || id.length > 256 || !region || region.length > 128) return;
  const resolvedForm: UIPlacementFormFactor = form
    ?? (region === "core/navigation.mobile-tab-bar" || mediaMatches(region.startsWith("core/navigation.") ? NARROW : PHONE) ? "compact" : "regular");
  const day = new Date().toISOString().slice(0, 10);
  const scope = webUIPlacementScope(resolvedForm);
  const key = JSON.stringify([day, scope, region, id]);
  const bucket = s.buckets.get(key) ?? {
    day, scope, region_id: uIPlacementRegionID(region), id: uIPlacementID(id), direct: 0, overflow: 0,
  };
  if (bucket[surface] >= 65535) return;
  bucket[surface]++;
  s.buckets.set(key, bucket);
  if (s.buckets.size >= MAX_BUCKETS || bucket[surface] === 65535) {
    void flush(s);
  } else {
    s.timer ??= setTimeout(() => void flush(s), FLUSH_INTERVAL_MS);
  }
}

export function connectUsage(shared?: Owner, personal?: Owner) {
  const currentShared = sources.get("hub_public");
  const currentPersonal = sources.get("assistant_private");
  const active = sources.size > 0;
  connect("hub_public", shared);
  connect("assistant_private", personal);
  if (currentShared === sources.get("hub_public") && currentPersonal === sources.get("assistant_private")) return;
  if (!active && sources.size) {
    document.addEventListener("visibilitychange", visibilityChanged);
    window.addEventListener("pagehide", flushHidden);
    window.addEventListener("pageshow", refreshUsage);
  } else if (active && !sources.size) {
    document.removeEventListener("visibilitychange", visibilityChanged);
    window.removeEventListener("pagehide", flushHidden);
    window.removeEventListener("pageshow", refreshUsage);
  }
  installPlacementCounter(sources.size ? countActivation : undefined);
  publish();
}

function syncFromOwners() {
  const shared = publicUsageOwner();
  let personal: Owner | undefined;
  if (shared) {
    const manager = shownManager();
    const m = managerOf(currentRoster(), manager);
    const online = m ? m.online && m.ui_placements_v1 !== false : true;
    const supported = m?.ui_placements_usage_v1 === true
      || (m?.ui_placements_usage_v1 === undefined && manager === shared.manager_id);
    if (online && supported) {
      personal = { kind: "assistant_private", hub_scope: shared.hub_scope, manager_id: uIPlacementManagerID(manager) };
    }
  }
  connectUsage(shared, personal);
}

/** Connect the lazy usage runtime to the live placement owners and credential lifecycle. */
export function startPlacementUsage() {
  if (!started) {
    started = true;
    onUsageOwnerChange(syncFromOwners);
    onManagerChoice(syncFromOwners);
    onDefaultManager(syncFromOwners);
    onRoster(syncFromOwners);
    if (typeof window !== "undefined") {
      subscribeCredentialOwner(() => {
        connectUsage();
      });
    }
  }
  syncFromOwners();
}
