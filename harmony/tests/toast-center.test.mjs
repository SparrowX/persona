import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/ToastCenter.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('/ToastCenter.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source) };
    }
    return next(url, context);
  }
});

const { ToastCenter } = await import('../entry/src/main/ets/models/ToastCenter.ets');

test('ToastCenter manages typed toasts, replaces active toast cleanly, and supports explicit dismiss', (t) => {
  const center = new ToastCenter();
  t.after(() => center.dismiss());
  assert.equal(center.current, undefined);

  center.success('Copied');
  assert.equal(center.current?.kind, 'success');
  assert.equal(center.current?.message, 'Copied');
  const firstId = center.current?.id;

  let ran = 0;
  center.error('Network failed', 'Retry', () => { ran++; });
  assert.equal(center.current?.kind, 'error');
  assert.notEqual(center.current?.id, firstId);
  assert.equal(center.current?.actionTitle, 'Retry');
  center.current?.onAction?.();
  assert.equal(ran, 1);

  center.dismiss();
  assert.equal(center.current, undefined);

  // Empty/whitespace strings are ignored
  center.info('   ');
  assert.equal(center.current, undefined);
});

test('ToastCenter dismissAction dismisses only the toast carrying that exact action', (t) => {
  const center = new ToastCenter();
  t.after(() => center.dismiss());
  const firstAction = () => {};
  const secondAction = () => {};
  center.success('Archived', 'Undo', firstAction);
  const firstId = center.current?.id;

  // An unrelated action never closes the visible toast.
  center.dismissAction(undefined);
  center.dismissAction(secondAction);
  assert.equal(center.current?.id, firstId, 'a different action leaves the toast visible');

  // A newer toast with its own action is not closed by the old action.
  center.success('Pinned');
  const secondId = center.current?.id;
  center.dismissAction(firstAction);
  assert.equal(center.current?.id, secondId, 'an invalidated older action never closes a newer toast');

  // The toast's own exact action dismisses it.
  center.success('Archived', 'Undo', secondAction);
  center.dismissAction(secondAction);
  assert.equal(center.current, undefined, 'the matching action dismisses its own toast');
});
