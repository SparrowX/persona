import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = fs.readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

import { summaryEnvelopeItem } from '../entry/src/main/ets/core/PinnedProgressModel.ts';
import { plainPreview } from '../entry/src/main/ets/core/AgentRowPreview.ts';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const etsRoot = path.resolve(__dirname, '../entry/src/main/ets');

test('summaryEnvelopeItem is null-safe when summaryProgressView transitions to null during ArkUI V2 teardown', () => {
  const fromNull = summaryEnvelopeItem(null);
  assert.equal(fromNull.id, '');
  assert.equal(fromNull.kind, 'view');
  assert.deepEqual(fromNull.body, { view: {} });

  const fromUndef = summaryEnvelopeItem(undefined);
  assert.equal(fromUndef.id, '');
  assert.equal(fromUndef.kind, 'view');

  const traySrc = fs.readFileSync(path.join(etsRoot, 'components/AssistantTrayPanel.ets'), 'utf8');
  assert.doesNotMatch(traySrc, /summaryEnvelopeItem\(this\.summaryProgressView\(\)!\)/);
  assert.doesNotMatch(traySrc, /this\.summaryProgressView\(\)!\.id/);
  assert.doesNotMatch(traySrc, /this\.summaryProgressView\(\)!\.status/);
  assert.doesNotMatch(traySrc, /parseAcceptanceRecheck\(todo\)!\.queued/);
});

test('plainPreview strips Markdown emphasis, code spans, and Markdown table dividers/pipes while preserving shell pipes', () => {
  assert.equal(
    plainPreview('已完成 **`internal-code-bench/vmp-v0-build`** 校验'),
    '已完成 internal-code-bench/vmp-v0-build 校验'
  );
  assert.equal(
    plainPreview('| Item | Status |\n|---|---|\n| **Build** | `green` |'),
    'Item · Status Build · green'
  );
  assert.equal(
    plainPreview('Run `ps aux | grep node` now'),
    'Run ps aux | grep node now'
  );

  const catalogSrc = fs.readFileSync(path.join(etsRoot, 'models/ProjectCatalog.ets'), 'utf8');
  assert.match(catalogSrc, /plainPreview\(\(Wire\.text\(data,'last_text'\) \|\| row\.detail\)\.trim\(\)\)/);
});

test('InboxWorkspacePage eliminates O(N^2) focusedInboxId listView recomputation and caches filter/folder bars', () => {
  const pageSrc = fs.readFileSync(path.join(etsRoot, 'components/InboxWorkspacePage.ets'), 'utf8');
  assert.match(pageSrc, /private visibleInboxRows\(\): ResourceRow\[\] \{\s*return this\.cachedVisibleInboxRows;/);
  assert.match(pageSrc, /if \(this\.focusedRowIndex < 0 \|\| this\.focusedRowIndex >= this\.cachedVisibleInboxRows\.length\) return '';/);
  assert.match(pageSrc, /ForEach\(this\.cachedChannelOptions,/);
  assert.match(pageSrc, /ForEach\(this\.cachedFolderTreeNodes,/);
});

test('HubTransport pools rcp.Session for regular HTTP requests and uses per-request pin validation state', () => {
  const src = fs.readFileSync(path.join(etsRoot, 'platform/HubTransport.ets'), 'utf8');
  assert.match(src, /acquirePooledHttpSession\(\): rcp\.Session/);
  assert.match(src, /let requestPinValidation = 'not_called'/);
  assert.match(src, /const useDedicated = dedicatedSession \|\| !!binaryOptions/);
});

test('ClientConnectionController + ClientSessionStore throttle background item/feed events and interaction polling', () => {
  const connSrc = fs.readFileSync(path.join(etsRoot, 'models/ClientConnectionController.ets'), 'utf8');
  assert.match(connSrc, /'item','items','task_plan','assistant_feed'/);
  assert.match(connSrc, /markInteractionsRefreshDirty\(\)/);

  const storeSrc = fs.readFileSync(path.join(etsRoot, 'models/ClientSessionStore.ets'), 'utf8');
  assert.match(storeSrc, /const minIntervalMs = this\.backgroundBurstCount >= 6 \? 5000 : this\.backgroundBurstCount >= 3 \? 2500 : 800;/);
  assert.match(storeSrc, /interactionsRefreshDirty/);
  assert.doesNotMatch(storeSrc, /shouldRefreshInbox = !directoryEvent \|\| this\.inboxRefreshDirty \|\| this\.model\.section === 2/);
  assert.doesNotMatch(storeSrc, /shouldRefreshTodo = !directoryEvent \|\| this\.todoRefreshDirty \|\| this\.model\.section === 5/);

  const resSrc = fs.readFileSync(path.join(etsRoot, 'models/ClientResourceController.ets'), 'utf8');
  assert.match(resSrc, /const reconciledInbox = ResourceRow\.reconcile\(this\.model\.inbox, rows\);/);
  assert.match(resSrc, /const reconciledTodos = ResourceRow\.reconcile\(this\.model\.todos, rows\);/);

  const repoSrc = fs.readFileSync(path.join(etsRoot, 'models/HubRepository.ets'), 'utf8');
  assert.match(repoSrc, /path === '\/api\/v1\/inbox' \|\| path\.startsWith\('\/api\/v1\/inbox\?'\)/);
  assert.match(repoSrc, /this\.invalidateInFlightGets\('\/api\/v1\/inbox'\);/);

  const formSrc = fs.readFileSync(path.join(etsRoot, 'components/InteractionDecisionForm.ets'), 'utf8');
  assert.match(formSrc, /shouldShowPlainApprovalSummary\(\): boolean/);
});

test('reconcileBoundRows preserves array identity on unchanged projections and SidebarGroupList/Index/Inbox avoid no-op @Trace storms', async () => {
  const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
  const owner = {};
  const rowA = { id: 'a' };
  const rowB = { id: 'b' };
  const first = reconcileBoundRows([], [rowA, rowB], r => r.id, undefined, owner, '', 's1');
  const second = reconcileBoundRows(first, [rowA, rowB], r => r.id, owner, owner, 's1', 's1');
  assert.equal(second, first, 'unchanged rows in same owner/scope must reuse exact array reference');

  const rowA2 = { id: 'a' };
  const third = reconcileBoundRows(first, [rowA2, rowB], r => r.id, owner, owner, 's1', 's1');
  assert.equal(third, first, 'in-place BoundRow value updates in same order reuse wrapper array');
  assert.equal(third[0].value, rowA2);

  const reordered = reconcileBoundRows(first, [rowB, rowA2], r => r.id, owner, owner, 's1', 's1');
  assert.notEqual(reordered, first, 'reordered rows must emit a new array');
  assert.equal(reordered[0], first[1]);
  assert.equal(reordered[1], first[0]);

  const rescoped = reconcileBoundRows(first, [rowA2, rowB], r => r.id, owner, owner, 's1', 's2');
  assert.notEqual(rescoped, first, 'scope change must allocate fresh BoundRow instances');
  assert.notEqual(rescoped[0], first[0]);

  const sidebarSrc = fs.readFileSync(path.join(etsRoot, 'components/SidebarConversationGroups.ets'), 'utf8');
  assert.match(sidebarSrc, /if \(nextOrder !== this\.orderBindings\) this\.orderBindings = nextOrder;/);
  assert.match(sidebarSrc, /if \(!this\.sameSections\(this\.sections, nextSections\)\) this\.sections = nextSections;/);

  const indexSrc = fs.readFileSync(path.join(etsRoot, 'pages/Index.ets'), 'utf8');
  assert.match(indexSrc, /if \(!this\.sidebarMounted \|\| \(!this\.wide\(\) && !this\.spacesShown && !this\.conversationGroupActions\.editor\)\) return;/);
  assert.match(indexSrc, /!isDeletedConversation\(c\.readData\(\)\)/);

  const inboxPageSrc = fs.readFileSync(path.join(etsRoot, 'components/InboxWorkspacePage.ets'), 'utf8');
  assert.match(inboxPageSrc, /return plainPreview\(row\.detail \|\| Wire\.text\(data,'last_text'\)/);
  assert.match(inboxPageSrc, /scheduleBackgroundRefresh\(\): void/);
  assert.match(inboxPageSrc, /pendingBgRefresh/);

  const traySrc = fs.readFileSync(path.join(etsRoot, 'components/AssistantTrayPanel.ets'), 'utf8');
  assert.match(traySrc, /plainPreview\(entry\.note\)/);

  const overviewSrc = fs.readFileSync(path.join(etsRoot, 'components/OverviewPage.ets'), 'utf8');
  assert.match(overviewSrc, /item\.summary\.trim\(\)\.toLowerCase\(\) !== 'ungrouped'/);
});

test('OverviewPage removes ArkUI V2 by-value @Builder traps so summary pills, KB, calendar, digest, and attention stay reactive', () => {
  const src = fs.readFileSync(path.join(etsRoot, 'components/OverviewPage.ets'), 'utf8');
  assert.doesNotMatch(src, /@Builder knowledgeTileCard\(kb:/);
  assert.doesNotMatch(src, /@Builder calendarTileCard\(nextEvent:/);
  assert.match(src, /ForEach\(this\.overview\.digest \? \[this\.overview\.digest\] : \[\], \(digest: OverviewDigestData\)/);
  assert.doesNotMatch(src, /@Builder attentionCardInner\(attention:/);
  assert.match(src, /@Builder summaryPill\(label: \(\) => string, accent: \(\) => boolean/);
});

test('AssistantApprovalCard handles notice and inbox_suggestion kinds without drawing a grey Activity unavailable box', () => {
  const src = fs.readFileSync(path.join(etsRoot, 'components/AssistantApprovalCard.ets'), 'utf8');
  assert.match(src, /Wire\.text\(item, 'kind'\) === 'notice'/);
  assert.match(src, /Wire\.text\(item, 'kind'\) === 'inbox_suggestion'/);
  assert.doesNotMatch(src, /tr\('assistant_feed_unsupported_activity'\)/);
});

test('ExtensionPage aligns short extension views to TopStart and IndexRouteHelpers preserves computer-link and TLS pin mismatch errors', () => {
  const extSrc = fs.readFileSync(path.join(etsRoot, 'components/ExtensionPage.ets'), 'utf8');
  assert.match(extSrc, /\.align\(Alignment\.TopStart\)\.scrollBar\(BarState\.Auto\)/);

  const helperSrc = fs.readFileSync(path.join(etsRoot, 'pages/IndexRouteHelpers.ets'), 'utf8');
  assert.match(helperSrc, /name === 'phone_pair_computer_link'/);
  assert.match(helperSrc, /'hub_identity_mismatch', 'hub_pin_mismatch', 'tls_pin_mismatch'/);
  assert.match(helperSrc, /errorKey: 'hub_identity_error'/);

  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const raw = fs.readFileSync(path.resolve(__dirname, `../entry/src/main/resources/${loc}/element/phone_pairing_form.json`), 'utf8');
    const parsed = JSON.parse(raw);
    assert.ok(parsed.string.some(e => e.name === 'hub_identity_error' && e.value.trim().length > 0), `missing hub_identity_error in ${loc}`);
  }

  const transportSrc = fs.readFileSync(path.join(etsRoot, 'platform/HubTransport.ets'), 'utf8');
  assert.match(transportSrc, /pooledSessionActive: Map<rcp\.Session, number>/);
  assert.match(transportSrc, /releasePooledHttpSession\(session, overLimit \|\| sessionFailed\)/);
});
