export interface SignInPreserver {
  /** Persist what can be written synchronously. Called before the reload decision. */
  flush?: () => void;
  /** Whether this owner still has unsent work after its synchronous flush. */
  hasWork: () => boolean;
  /** Asynchronous durability work started by `flush` (for example an IndexedDB image write). */
  pending?: () => Promise<unknown> | undefined;
}

export interface SignInPreservationState {
  required: boolean;
  saving: boolean;
  /** A durable image write failed; the explicit reload must not silently discard that payload. */
  persistenceFailed: boolean;
  /** Each new interception episode increments this so a closed notice can be shown again. */
  generation: number;
}

const preservers = new Set<SignInPreserver>();
const listeners = new Set<() => void>();
let generation = 0;
let snapshot: SignInPreservationState = { required: false, saving: false, persistenceFailed: false, generation: 0 };

function publish(next: Partial<SignInPreservationState>) {
  const merged = { ...snapshot, ...next };
  if (snapshot.required === merged.required && snapshot.saving === merged.saving
    && snapshot.persistenceFailed === merged.persistenceFailed && snapshot.generation === merged.generation) return;
  snapshot = merged;
  listeners.forEach((listener) => listener());
}

export function registerSignInPreserver(preserver: SignInPreserver): () => void {
  preservers.add(preserver);
  return () => { preservers.delete(preserver); };
}

export function subscribeSignInPreservation(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function signInPreservationState(): SignInPreservationState {
  return snapshot;
}

export function dismissSignInRequired(): void {
  if (!snapshot.required && !snapshot.persistenceFailed) return;
  generation++;
  publish({ required: false, saving: false, persistenceFailed: false, generation });
}

/** A successful hub request, recovered socket or completed probe can clear the notice without a reload. */
export function noteSignInRecovered(): void {
  dismissSignInRequired();
}

function flushAll(): { work: boolean; pending: Promise<unknown>[]; writeFailed: boolean } {
  const all = [...preservers];
  let flushFailed = false;
  // Flush every owner first: one owner's synchronous write (for example the composer saving its debounced text) can
  // become another owner's stored-work signal.
  for (const preserver of all) {
    try {
      preserver.flush?.();
    } catch {
      // A broken storage path is a reason not to reload, not to lose the in-memory payload.
      flushFailed = true;
    }
  }
  let work = flushFailed;
  let writeFailed = false;
  const pending: Promise<unknown>[] = [];
  for (const preserver of all) {
    try {
      if (preserver.hasWork()) work = true;
    } catch {
      work = true;
    }
    try {
      const write = preserver.pending?.();
      if (write) pending.push(write);
    } catch {
      writeFailed = true;
    }
  }
  return { work, pending, writeFailed };
}

function pendingWriteFailed(results: PromiseSettledResult<unknown>[], writeFailed: boolean): boolean {
  if (writeFailed) return true;
  return results.some((result) => {
    if (result.status === "rejected") return true;
    if (result.value === false) return true;
    return Boolean(result.value && typeof result.value === "object" && "failed" in result.value
      && (result.value as { failed?: unknown }).failed);
  });
}

/** Flushes every owner and returns true only when an immediate document reload cannot lose local work. */
export function preserveForSignInReload(): boolean {
  const { work, pending, writeFailed } = flushAll();
  if (!work) return true;
  const epoch = ++generation;
  publish({ required: true, saving: pending.length > 0, persistenceFailed: writeFailed, generation: epoch });
  if (pending.length) {
    void Promise.allSettled(pending).then((results) => {
      if (epoch !== generation || !snapshot.required || snapshot.generation !== epoch) return;
      publish({ saving: false, persistenceFailed: pendingWriteFailed(results, writeFailed) });
    });
  }
  return false;
}

/** For the notice's explicit action: finish durable writes. False means a write failed and reload must stay blocked. */
export async function finishSignInPreservation(): Promise<boolean> {
  const epoch = generation;
  const { pending, writeFailed } = flushAll();
  const results = pending.length ? await Promise.allSettled(pending) : [];
  if (epoch !== generation || !snapshot.required) return true; // recovered or dismissed while writes were in flight
  const failed = pendingWriteFailed(results, writeFailed);
  publish({ required: true, saving: false, persistenceFailed: failed });
  return !failed;
}

/** Test isolation: remove registrations started by a module's previous test environment. */
export function resetSignInPreservationForTests(): void {
  preservers.clear();
  generation++;
  snapshot = { required: false, saving: false, persistenceFailed: false, generation: 0 };
  listeners.clear();
}
