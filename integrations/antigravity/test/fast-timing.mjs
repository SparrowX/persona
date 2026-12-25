// Test-only short timing profile for the Antigravity integration suite.
//
// The runtime ships unchanged production defaults; tests that exercise fake
// ACP processes import createAgyRuntime from here so the profile is merged
// into every runtime construction. Explicit options passed by a test win.
// Files that drive their own clocks or assert the default windows must import
// createAgyRuntime directly from ../lib/runtime.js instead.

import { createAgyRuntime as createRuntime } from '../lib/runtime.js'

export const FAST_TIMING = {
  exportPollMs: 20,
  exportSettleTimeoutMs: 100,
  watchPollMs: 40,
  watchIdleMaxMs: 80,
  quietSettleMs: 70,
  interruptSettleMs: 120,
  credentialCheckMs: 30,
  nativeErrorRetryMs: 0,
  summaryBehindRetryMs: 40,
  summaryBehindGraceMs: 50,
  missingDbGraceMs: 0,
  coldStartGateMs: 0,
  bgWaitGraceMs: 100,
  mcpReceiptWaitMs: 50,
  mcpReceiptPollMs: 5,
  mcpDiscoveryBackoffMs: [0, 0, 0],
  mcpPreloadTimeoutBackoffMs: [0, 0, 0, 0, 0],
  mcpPreloadRecoveryBudgetMs: 30_000,
}

export function createAgyRuntime(options = {}) {
  return createRuntime({ ...FAST_TIMING, ...options })
}
