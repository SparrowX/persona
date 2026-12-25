import { BASE } from "./base";
import type { PayloadImage } from "./payload-images";

interface ImageRecord {
  namespace: string;
  id: string;
  updatedAt: number;
  images: PayloadImage[];
}

const STORE = "images";
const DATABASE = `persona.payloadImages:${encodeURIComponent(BASE)}`;
let connection: Promise<IDBDatabase> | undefined;

function database(): Promise<IDBDatabase> {
  if (connection) return connection;
  const opening = new Promise<IDBDatabase>((resolve, reject) => {
    if (typeof indexedDB === "undefined") {
      reject(new Error("IndexedDB is unavailable"));
      return;
    }
    const request = indexedDB.open(DATABASE, 1);
    request.onupgradeneeded = () => {
      if (!request.result.objectStoreNames.contains(STORE)) request.result.createObjectStore(STORE, { keyPath: ["namespace", "id"] });
    };
    request.onerror = () => reject(request.error ?? new Error("Image payload database open failed"));
    request.onblocked = () => reject(new Error("Image payload database is blocked"));
    request.onsuccess = () => {
      const db = request.result;
      const invalidate = () => { if (connection === opening) connection = undefined; };
      // A schema change or unexpected close must not leave later writes aimed at a closed connection.
      db.onversionchange = () => { invalidate(); db.close(); };
      db.onclose = invalidate;
      resolve(db);
    };
  }).catch((error) => {
    if (connection === opening) connection = undefined;
    throw error;
  });
  connection = opening;
  return opening;
}

/** Resolve after the transaction commits, including readwrite durability. */
function transaction<T>(mode: IDBTransactionMode, work: (store: IDBObjectStore, done: (value: T) => void) => void): Promise<T> {
  return database().then((db) => new Promise<T>((resolve, reject) => {
    let value: T;
    let settled = false;
    let failed: unknown;
    const fail = (error: unknown) => {
      if (settled) return;
      settled = true;
      reject(error);
    };
    const tx = db.transaction(STORE, mode);
    tx.oncomplete = () => {
      if (settled) return;
      settled = true;
      resolve(value);
    };
    tx.onabort = () => fail(failed ?? tx.error ?? new Error("Image payload transaction aborted"));
    tx.onerror = () => fail(tx.error ?? new Error("Image payload transaction failed"));
    try {
      work(tx.objectStore(STORE), (result) => { value = result; });
    } catch (error) {
      failed = error;
      try { tx.abort(); } catch { /* already aborted */ }
      fail(error);
    }
  }));
}

export function get(namespace: string, id: string): Promise<ImageRecord | undefined> {
  return transaction("readonly", (store, done) => {
    const request = store.get([namespace, id]);
    request.onsuccess = () => done(request.result as ImageRecord | undefined);
  });
}

export function put(record: ImageRecord): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.put(record);
    request.onsuccess = () => done(undefined);
  });
}

export function remove(namespace: string, id: string): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.delete([namespace, id]);
    request.onsuccess = () => done(undefined);
  });
}

export function removeNamespace(namespace: string): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.openCursor();
    request.onsuccess = () => {
      const cursor = request.result;
      if (!cursor) { done(undefined); return; }
      if ((cursor.value as ImageRecord).namespace === namespace) cursor.delete();
      cursor.continue();
    };
  });
}

export function clear(): Promise<void> {
  return transaction("readwrite", (store, done) => {
    const request = store.clear();
    request.onsuccess = () => done(undefined);
  });
}

export async function closeForTests(): Promise<void> {
  try {
    (await connection)?.close();
  } catch { /* no open database */ }
  connection = undefined;
}
